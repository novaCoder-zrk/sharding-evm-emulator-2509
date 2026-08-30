# Symphony

**The current version of the code is intended for reviewers only.**

## Sharding Blockchain

The `sharding-blockchain` directory implements a **sharded blockchain** system that extends a modified **block emulator** to support the EVM.  
The `evm` module, adapted from **go-ethereum**, is capable of recognizing **cross-shard smart contract transactions** and is located in the `sharding-evm` subdirectory.

---

## TEE & Enclave

Since the enclave can only communicate with the host through **vsock**, message forwarding via the host is required when the enclave needs to interact with blockchain shards.  
To address this, we implemented the **tee-host** program to serve as a communication proxy between the enclave and the shard network.

Inside the enclave, the **tee-enclave** program receives **CSCTxs** forwarded from the tee-host and invokes a **stateless EVM** to execute transactions.  
The stateless EVM module is implemented in the `enclave-evm` directory.

### Enclave Execution

We deploy the enclave on **Alibaba Cloud enclave-enabled instances**.  
First, we package `tee-enclave` and `enclave-evm` into a Docker image named `enclave:latest`.  
Then, we build the enclave image using **Nitro Enclave** with the following command:

```bash
sudo enclave-cli build-enclave --docker-uri enclave:latest --output-file enclave.eif

To launch the enclave, we run:

sudo enclave-cli run-enclave --cpu-count 2 --memory 1024 --eif-path enclave.eif
```

---

## Architecture

The system is a four-layer stack: **sharded blockchain**, **TEE execution**,
**enclave pool (replicated execution + voting)**, and **GNN partitioning**.
Every shard owns one enclave pool; each pool has one **master** and m−1
**guardians** (slaves) that re-execute the same block and vote on the result.
A result is pushed back to the shard only after ≥ c agreeing votes (honest
majority, default `m=3, c=2`).

```
  ① SendTxs (cross-shard CSCTxs)               ② PutRWTx (RWSetTx, ≥c 票后回推)
─────────────────────────────►              ◄─────────────────────────────
┌────────────────────────────┐              ┌──────────────────────────────────────────────────┐
│ sharding-blockchain        │              │  enclave pool for shard k   (m nodes)            │
│ (sharded PBFT chain × S)   │   ① SendTxs  │                                                  │
│                            │─────────────►│  ┌─── master tee-host ──────────────────────┐    │
│ node0 rpc: 12886+shardID   │              │  │ chain_server :17178  (收 SendTxs)         │    │
│                            │              │  │ pool_rpc     :1710k  (收 Vote)            │    │
│ • cross-shard detection    │              │  │                                            │    │
│ • OCC 3-phase state machine│  ③ GetState/ │  │ A. StartCapture (开 sniff)                 │    │
│ • Merkle proof / challenge │  GetAccount/ │  │ B. ExecBlock(txs) ─────────────────┐       │    │
│ • PartitionMap routing     │  GetCode     │  │    master tee-enclave :50051        │       │    │
│                            │◄─────────────│  │    逐笔状态请求 → host            │       │    │
│                            │ (状态查询     │  │     ├─ 转发分片拿响应             │       │    │
│                            │  仅 master)   │  │     └─ 顺手记入 ReadContext(冷读初值)│       │    │
│                            │              │  │    返回 masterRWSetTxList ◄────────┘       │    │
│                            │              │  │ C. StopCapture → ReadContext              │    │
│                            │              │  │ D. H_m = hash(masterRWSetTxList, 去签名)   │    │
│                            │              │  │ E. 广播 ReplicateExec(txs,RC,H_m) ─────────┼──┐  │
│                            │              │  │ F. 收 Vote(H_s) ◄──────────────────────────┼──┼──│
│                            │ ② PutRWTx    │  │    ≥c 票一致 → PutRWTx ────────────────────│──┘  │
│                            │◄─────────────│  └────────────────────────────────────────────┘     │
│  ⑤ OCC TryCommit:          │              │           ▲ ReplicateExec(txs,RC)   ▼ Vote(H_s)    │
│     全锁成功 → committed   │              │  ┌─── guardian tee-host 1 ────────────────────┐    │
│     任一失败 → reverted    │              │  │ replica :1710k+1 (收 ReplicateExec)         │    │
│             + 解锁         │              │  │ → AttachReadContext                          │    │
└─────────────┬──────────────┘              │  │ → ExecBlock(txs)  [host 从 RC 应答,不转发分片]│    │
              │                              │  │ → H_s = hash(slaveRWSetTxList, 去签名)       │    │
              │                              │  │ → Vote(H_s) ─────────────────────────────────┼────│
              │                              │  │        │ vsock/tcp                           │    │
              │                              │  │        ▼ guardian tee-enclave :50052         │    │
              │                              │  └─────────────────────────────────────────────┘    │
              │                              │  ┌─── guardian tee-host 2 ────────────────────┐    │
              │                              │  │  (同 guardian 1; :1710k+2 / enclave :50053) │    │
              │                              │  └─────────────────────────────────────────────┘    │
              │                              └──────────────────────────────────────────────────────┘
              │                                     (shard 1 … shard S−1 各有一个结构相同的 pool)
              │
   ┌──────────┴──────── GNN config-shard loop  (optional, EnableGnnStats=1) ──────────┐
   │  every shard ──CGnnStats(tx rows)──► shard 0 ──exec run_epoch_allocation.py──►   │
   │  ◄──CPartitionMsg(addr→shard)── shard 0   (address→shard 分配回写 PartitionMap)   │
   └─────────────────────────────────────────────────────────────────────────────────┘
```

**Message / data flow (per cross-shard block):**

| # | Direction | Message | Purpose |
|---|---|---|---|
| ① | shard → master tee-host | `SendTxs` (gRPC :17178) | forward cross-shard CSCTxs to the shard's pool |
| ② | master → shard | `PutRWTx` (RWSetTx) | push back the voted RWSet (only after ≥ c votes) |
| ③ | master tee-enclave → master tee-host | `GetState/GetAccount/GetCode` (:5005) | state lookup; host forwards to shard AND sniffs into ReadContext |
| ④ | master → guardians | `ReplicateExec(txs, ReadContext, H_m)` | broadcast the block for re-execution |
| ⑤ | guardians → master | `Vote(H_s)` | hashed result of re-execution; `H_s==H_m` counts as agreement |
| ⑥ | shard | OCC `TryCommit` | all locked states succeed → `committed`; any fail → `reverted` + unlock |

**Key invariants**

- **State fetch happens on the master only.** Guardians never query the shard;
  their enclaves run the *same* `ExecBlock` with state served from the master's
  `ReadContext` (cold-read initial values), so master and guardian follow an
  identical execution path → matching `H_s == H_m`.
- **tee-enclave / enclave-evm are zero-change.** Master and guardians run the
  *same binary*; the `ReadContext` capture (master) and serve (guardian) both
  live in `tee-host`'s `enclave_handler`. The enclave is unaware whether it is
  master or guardian.
- **Quorum gating.** `c > m/2` gives an honest majority — any single faulty
  enclave is outvoted. Default `m=3, c=2` tolerates one faulty guardian.
- **Single-node fallback.** If `enclave_pools` is absent in config, the system
  degrades to `m=1, c=1` (master only, no voting) = the original single-enclave
  behavior, so existing configs are not broken.



A one-shot end-to-end demo that launches two shards (2 PBFT nodes each) + two
enclave pools (1 major + 1 guardian per shard) + a supervisor, injects
cross-shard smart-contract calls, and verifies the full TEE execution + re-execution
voting loop. The scripts build all three components (`tee-enclave`, `tee-host`,
`sharding-blockchain`) automatically.

The cross-shard `[Demo]` log markers verified by the scripts are emitted by the Go
code and are already in English, so the Chinese and English scripts produce
**identical functional results** — the difference is only the progress/echo output.


```bash
# Recommended: enclave pool version (verifies master broadcast -> guardian re-exec -> quorum -> pushback)

bash scripts/demo/run_cross_shard_demo_pool_en.sh     # English progress output

```

---

## Documentation

| Document | Language | Description |
|---|---|---|
| [COMPONENTS.md](./COMPONENTS.md) | 中文 | 组件说明：各组件职责、关键文件、端到端数据流 |
| [COMPONENTS_EN.md](./COMPONENTS_EN.md) | English | Component descriptions, key files, end-to-end data flow |
| [BUILD_AND_RUN.md](./BUILD_AND_RUN.md) | 中文 | 编译与运行：各模块构建方式 + 端到端联调 |
| [BUILD_AND_RUN_EN.md](./BUILD_AND_RUN_EN.md) | English | Build & run instructions + end-to-end integration |

