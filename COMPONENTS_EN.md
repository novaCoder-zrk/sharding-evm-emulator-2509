# Component Documentation

> This document describes every component of the `sharding-evm-emulator` (Symphony) project — its responsibilities, key files and code locations, and how they work together to form the full closed loop of "cross-shard contract call → TEE execution → RWSet → OCC validation."
>
> The companion build & run instructions are in [`BUILD_AND_RUN_EN.md`](./BUILD_AND_RUN_EN.md); the Chinese version of this document is [`COMPONENTS.md`](./COMPONENTS.md).

---

## 0. Project Positioning

Symphony is a **sharded blockchain emulation system** supporting EVM smart contracts (an academic-validation project). Core innovation: when a cross-shard smart-contract call occurs, the transaction is sent to a **TEE enclave** for execution by a stateless EVM; the enclave pulls state from shards on demand, then produces a read-write set (RWSet) that each shard validates and commits via **OCC (Optimistic Concurrency Control)**.

The project maps to four paper layers: **Shard-chain layer (§IV-A)**, **TEE execution layer (§IV-B)**, **Enclave pool & governance layer (§IV-C)**, **GNN partitioning layer (§IV-D)**.

---

## 1. Component Overview

| Component | Directory | Language | Paper | One-line responsibility |
|---|---|---|---|---|
| Sharded blockchain emulator | `sharding-blockchain/` | Go | §IV-A | PBFT-consensus shard chain + cross-shard detection + OCC validation/commit + Merkle proof + registry/adjudication |
| Main-chain EVM library | `sharding-evm/` | Go | §IV-B | Modified go-ethereum; detects cross-shard calls in the CALL opcode |
| TEE communication proxy | `tee-host/` | Go | §IV-B | Shard ↔ enclave message forwarding + enclave pool re-execution voting + challenge detection |
| In-enclave execution engine | `tee-enclave/` | Go | §IV-B | Receives txs in the enclave, runs stateless EVM, signs, returns RWSetTx |
| Stateless EVM library | `enclave-evm/` | Go | §IV-B | Modified go-ethereum; pulls state remotely via vsock/TCP + records RWSet |
| GNN partitioning | `GNN/`, `gnn-workload-drift/` | Python | §IV-D | Graph neural network account partitioning to lower cross-shard ratio |
| Cross-shard TEE demo | `scripts/demo/` | Bash/Python/Solidity | Full flow | One-shot self-verifying end-to-end demo (single-enclave / enclave-pool variants) |
| Transaction dataset | `Transaction data/` | Python | §IV-D | Raw on-chain transaction download & statistics |
| vsock RPC example | `vsock-rpc-demo/` | Go | — | vsock RPC example project |

> `sharding-evm` and `enclave-evm` are two independent modified copies of go-ethereum, used as EVM libraries for the main chain and the enclave respectively (imported via each module's `go.mod` `replace`); they are generally not run as standalone executables.

---

## 2. sharding-blockchain — Sharded Blockchain Emulator

**Entry**: `sharding-blockchain/main.go` (module name `blockEmulator`, parses args via `spf13/pflag`)
**Paper**: §IV-A

This is the system backbone. It implements the PBFT-consensus shard chain, executes transactions in a local EVM and detects cross-shard calls, forwards cross-shard transactions to the TEE, then runs the OCC three-phase state machine over the RWSetTx the TEE returns. It also hosts the chain-side governance of §IV-C: Merkle proofs, enclave registration/staking, the four Challenge adjudications, and OCC timeout rollback.

### 2.1 build/ — Node build & startup

| File | Function |
|---|---|
| `build/build.go` | Startup logic: `BuildSupervisor()` starts the monitor node, `BuildNewPbftNode()` starts a PBFT node |
| `build/io_file_helper.go` | IP table reading, batch-script generation |
| `build/tool.go` | Helper utilities |

### 2.2 chain/ — Blockchain core

| File | Function |
|---|---|
| `chain/blockchain.go` | **Core**: `BlockChain` struct — block generation, tx execution, state management, OCC locks, Merkle proof generation |
| `chain/stateproof.go` | **Merkle proofs**: `ProveState/ProveAccount/ProveCode`; uses a "Commit-before-Prove" pattern (Commit then reopen the trie to prove — see §2.10) |

Key functions (`blockchain.go`):
- `GenerateBlock()` — packs txs from txpool, executes, produces a new block
- `ApplyTransaction()` — executes each tx; when `msgResult.Err == vm.ErrCrossShardCall` it sets `tx.SendTee = true` and skips local execution (**cross-shard detection point**)
- `LockState()` / `UnLockState()` / `WriteState()` / `WriteAccount()` — OCC locking and state writes
- `Get_PartitionMap()` — look up an account's shard

### 2.3 core/ — Core data types

| File | Function |
|---|---|
| `core/transaction.go` | Transaction definition with all cross-shard/TEE/OCC fields (`SendTee`, `RWSetTx`, `RelayedRW`, `Locked`, `CommitRw`, `RevertRW`, …) |
| `core/block.go` | Block header & block |
| `core/account.go` | Account & account state |
| `core/txpool.go` | Tx pool: normal queue + cross-shard relay pool + OCC state tracking + OCC timeout-rollback primitives |
| `core/execution.go` | EVM execution environment & result |

OCC state-machine fields: `RelayedRW` (first relay to lock) → `Locked` (locked) → `CommitRw`/`RevertRW` (commit/revert).
`TryCommit()` collects per-shard lock results — all succeed → `"commited"`; any fail → `"reverted"`.

### 2.4 consensus_shard/pbft_all/ — PBFT consensus

| File | Function |
|---|---|
| `pbft.go` | PBFT node struct, three-phase consensus |
| `pbftInside_module.go` | **Cross-shard core**: `HandleinCommit()` (full OCC state machine) + `SendTxsToTee()` + `enforceOccTimeout()` |
| `pbftOutside_module.go` | Network message receive/dispatch |
| `view_change.go` | View change |
| `messageHandle.go` | TCP message receive loop |

`HandleinCommit()` classifies txs into `relay1Txs` (outgoing), `relay2Txs` (incoming), `interShardTxs` (intra-shard), `teeTxs` (TEE-bound).
`enforceOccTimeout()` (§IV-B) is invoked by the primary each block, before this round's relay (see §2.11).

### 2.5 RPC services (shard-facing)

| Directory/File | Function |
|---|---|
| `rpc_server/rpcserver.go` | gRPC server on TCP 12886+shardID; registers `RpcServer` + `ChainProofRpcServer` (Merkle proof service) |
| `rpc_handler/handler.go` | `PutRWTx()` (accept TEE's RWSetTx into pool), `GetState/GetCode/GetAccount` (state queries) |
| `rpc_handler/proof_challenge_handler.go` | `ProofHandler`: implements `ChainProofRpc` (`GetStateWithProof` etc.) + `ChallengeApi` (register/stake/adjudicate) |
| `rpcmodule/rpc_request.go` | `SendTxsToTee()`: RLP-encode then gRPC-send to tee-host |

### 2.6 tee_registry/ — Enclave registration, staking, Commit-Reveal, Challenge adjudication

**Paper**: §IV-C1 (registration/staking) + §IV-C2 (chain-side adjudication of the four Challenges)

| File | Function |
|---|---|
| `tee_registry/registry.go` | Process-singleton ledger (JSON-persisted at `expTest/database/tee_registry.json`). `Register/Reveal/FinalizeEpoch` + stake slash/reward primitives |
| `tee_registry/challenge.go` | `Adjudicate()` for the four challenges: Correctness / Voting / Liveness / Stale |
| `tee_registry/registry_test.go` | Unit tests |

Registration flow: `Register(e_id, ρ-placeholder, pk, c=SHA256(r), stake)` → `Reveal(r)` (non/wrong reveal → stake forfeited) → `FinalizeEpoch`: `Re=Hash(r1⊕…⊕rk)`, `S_o=Hash(Re‖pk) mod K`, per-shard lowest score = major. The attestation ρ is placeholder-checked (real scenario: Automata DCAP).

The four Challenges (detected in `tee-host/module/challenge`, adjudicated here):

| Type | Detection point | Adjudication |
|---|---|---|
| Correctness | master finds guardian re-exec hash mismatch | read-set replay contradiction → slash major half, reward challenger half; else slash challenger |
| Voting | c votes not collected within δ_off | enough votes → reject; else slash non-voters/pro-voters by replay direction and redistribute |
| Liveness | guardian sees no master activity for τ_live | `height_s−height_m > τ_live` → slash major half |
| Stale | guardian compares read height vs current before re-exec | lag > τ_slack → slash major half |

> Two-sided switch: chain-side `EnableChallenge` in `paramsConfig.json` + tee-host `enclave_pools.challenge.enable`, both off by default.

### 2.7 Other modules

| Directory | Function |
|---|---|
| `statedb/` | `MakePreState()`/`MakeLevelDBPreState()` init StateDB from genesis alloc |
| `message/` | PBFT consensus + relay/Broker/CLPA message types |
| `networks/p2pNetwork.go` | P2P layer (TCP connection mgmt, message send/recv) |
| `storage/storage.go` | BoltDB block persistence |
| `supervisor/` | Monitor node (tx injection, metrics; `measure/` has TPS/cross-shard rate/latency) |
| `partition/` | CLPA graph-partitioning algorithm |
| `params/` | Global config (`global_config.go`: `EnableChallenge`, `OccTimeoutEnabled/Sec`, …) |
| `demotools/tee_registry/` | CLI driver for the register/stake/Commit-Reveal demo |
| `demotools/verify_assets/` | In-process, network-free verification of demo assets (alloc/txs/meta) |
| `zPrecompileScripts/` | Cross-platform cross-compile scripts (`GOOS/GOARCH` produce native binaries; not EVM precompiles) |
| `expTest/` | Experiment artifacts (`database/chainDB`, `log`, `result`) |
| `figurePlot/` | Plotting scripts (tx distribution, tx-pool variation) |

---

## 3. sharding-evm — Main-chain EVM library (cross-shard detection)

**Paper**: §IV-B. Modified go-ethereum, imported as the EVM library of `sharding-blockchain` (via `replace`); not run standalone.

Key changes:

| File | Change |
|---|---|
| `core/vm/instructions.go` | **Added shard check in the CALL opcode**: `fromShard != toShard` → return `ErrCrossShardCall` |
| `core/vm/evm.go` | `EVM` gains `PartitionMap` + `ShardNum` + `CalculatePartition()` |
| `core/vm/interface.go` | StateDB interface gains `LockState/UnlockState/ReleaseAllTxLocks` |
| `core/vm/errors.go` | `ErrCrossShardCall` error definition |
| `core/state/statedb.go` | `StateLock` struct + `stateLockTable sync.Map` for state-level mutex |

> Key difference from `enclave-evm`: sharding-evm **detects** cross-shard calls and rejects them; enclave-evm **does not detect** (everything in the enclave is treated as local execution).

---

## 4. tee-host — TEE Communication Proxy

**Entry**: `tee-host/main/main.go` (cobra `start`)
**Paper**: §IV-B (forwarding) + §IV-C (pool re-execution voting + challenge detection)

tee-host bridges shards and the enclave, and implements the §IV-C enclave-pool re-execution voting and challenge detection. One tee-host process = one pool node (master/slave role set by config `enclave_pools.self`). On startup it brings up two gRPC servers: `chain_server` (TCP, receives shard `SendTxs`) and `enclave_server` (TCP/vsock, lets the enclave call back for state).

### 4.1 Module structure

| File/Directory | Function |
|---|---|
| `main/cmd/start.go` | Startup order: `initPartition` → `enclave_pool.InitFromConfig+Start` → `chainServer.Start` → `enclaveServer.Start` |
| `module/server/chain_server/` | External gRPC server (listens on `rpc.port`, e.g. 17178); `SendTxs` calls `enclave_pool.Submit` |
| `module/server/enclave_server/` | Enclave-facing server (TCP/vsock); when `verify_merkle=true` also registers `EnclaveProofRpc` on the same handler |
| `module/handler/chain_handler/` | `SendTxs()`: accept shard txs into the pool |
| `module/handler/enclave_handler/` | `GetState/GetCode/GetAccount` forward to shards; `StartCapture/StopCapture/AttachReadContext` let the pool capture/inject ReadContext |
| `module/request/request_enclave/` | `PutTX`: send txs to the enclave (TCP/vsock per config) |
| `module/request/request_chain/` | `PutRWTx` push back to shard; `GetState/GetCode/GetAccount` query shards |
| `module/partition/` | Partition map (address → shard) |
| `module/types/` | RWSetTx data structure |
| `module/conf/` | Config parsing |
| `module/tx_consumer/` | **Legacy/disabled**: old consumer loop (superseded by the pool path) |

### 4.2 enclave_pool/ — Enclave pool re-execution voting (§IV-C)

**Architecture**: master-slave re-execution voting (not a parallel-throughput pool). The master executes a block and captures its ReadContext (cold reads), broadcasts `ReplicateExec` to slaves, slaves re-execute from the ReadContext and vote, and once quorum `c` is reached the master pushes the RWSetTx back to the source shard. Single-node fallback (m=1, c=1) = single-enclave behavior.

> Naming: major = the pool's elected leader (master/`PoolExecutor`); guardian = the replicas that re-execute and vote (slave/`ReplicaServer`).

| File | Function |
|---|---|
| `enclave_pool/enclave_pool.go` | Role constants + `BlockTask` + hash helpers |
| `enclave_pool/init.go` | `Runtime`/`InitFromConfig()` (reads `enclave_pools.self`, picks role) |
| `enclave_pool/clients.go` | gRPC clients `replicateExec`/`vote` |
| `enclave_pool/pool_executor.go` | Master-side `PoolExecutor` (execute+broadcast+collect votes+pushback) |
| `enclave_pool/replica_server.go` | Slave-side `ReplicaServer` (re-execute+vote) |

Package-level entry `enclave_pool.Submit(task)` is called by chain_server (returns false on a slave process).

### 4.3 challenge/ — Four Challenge detection points (§IV-C2)

| Detection function | Trigger |
|---|---|
| `OnHashMismatch` | guardian re-exec hash disagrees with master (Correctness) |
| `OnVoteTimeout` | c votes not collected within δ_off (Voting) |
| `WatchLiveness` | guardian background watchdog, no master activity for τ_live (Liveness) |
| `CheckStale` | read height lags current by > τ_slack before guardian re-exec (Stale) |

All fire-and-forget, submitted to the source shard's `ChallengeApi`. Gated by `challenge.enable` (off by default). Chain-side adjudication is in §2.6.

### 4.4 readctx/ — ReadContext capture

`module/readctx/`: the cold-read set the master captures during execution (with optional Merkle-proof `ProofSet`), broadcast to guardians for re-execution verification.

### 4.5 Protobuf definitions

| Package | Protocol |
|---|---|
| `pb-pool`/`pb-pool-go` | tee-host↔tee-host pool protocol: `ReplicateExec`/`Vote` |
| `pb-challenge`/`pb-challenge-go` | Registration/staking + four challenges + height query: `RegisterEnclave`/`RevealEnclave`/`FinalizeEpoch`/`SubmitChallenge`/`GetShardHeight` |
| `pb-proof`/`pb-proof-go` | Merkle proofs: `ChainProofRpc` (shard-side) + `EnclaveProofRpc` (tee-host-side) |
| `pb-to-chain`/`pb-go`, etc. | Existing protos for shard/enclave communication |

> Proto-generation caveat: the repo pins `grpc v1.40.0`, but `protoc-gen-go-grpc` emits `SupportPackageIsVersion9`+`StaticMethod` (needs grpc≥1.64). The `generate.sh` of `pb-pool`/`pb-challenge`/`pb-proof` runs protoc then sed-patches back to `Version7` and strips `StaticMethod`.

---

## 5. tee-enclave — In-Enclave Execution Engine

**Entry**: `tee-enclave/main.go` (module name `tee-enclave`)
**Paper**: §IV-B

Runs in the TEE (target: Alibaba Cloud Nitro Enclave). On startup it generates an Ed25519 keypair and listens on 50051 (TCP/vsock per `config.yml` `mode`). It receives `PutTx` from tee-host, executes with `enclave-evm`, and returns a signed `RWSetTx`.

| File | Function |
|---|---|
| `main.go` | Generate keypair, start gRPC server; supports `-listen`/`-host` flag overrides (for multi-instance) |
| `handler/handler.go` | `PutTx()`: RLP decode → build stateless EVM → `ApplyMessage` → produce RWSetTx → sign → return |
| `evm/statedb.go` | `BuilEVM()`: build stateless EVM (empty in-memory DB) |
| `signer/signer.go` | Ed25519 sign & verify |
| `server/vsockserver.go` | gRPC server, TCP/vsock per config |
| `test-client/client.go` | Test client |

Execution flow: decode → stateless EVM → on a missing state, `enclave-evm`'s request module pulls it from tee-host → construct RWSetTx from `rwset.GlobalRWset` → sign → return.

---

## 6. enclave-evm — Stateless EVM library

**Paper**: §IV-B. Modified go-ethereum, imported as the EVM library of `tee-enclave` (via `replace`); not run standalone. Key differences from sharding-evm:

| Change | Description |
|---|---|
| No cross-shard detection | No `ErrCrossShardCall`/`CalculatePartition` — everything in the enclave is local |
| Remote state fetch | `core/state/state_object.go` `GetState/Code/CodeSize`, `statedb.go` `GetAccount` go through `core/request/` to tee-host (TCP/vsock) |
| New RWSet module | `core/rwset/rwset.go`: `RWSet{ReadStore,WriteStore,AccountAddrs}`; records reads/writes during execution |
| New Request module | `core/request/vsock_request.go` (vsock) + `tcp_request.go` (TCP) fetch state/code/account |
| state_transition | `ApplyMessage` return adds `*RWSetTx`, constructed from `GlobalRWset` |
| Merkle verification | `core/request/verify.go`: when `VERIFY_MERKLE=1`, verifies each item via `trie.VerifyProof` (fail-closed) |
| No OCC locks | enclave doesn't need `LockState` etc. — that's shard-side |

---

## 7. GNN — Graph Neural Network Partitioning

**Paper**: §IV-D. Two independent Python implementations that output account→shard allocations (offline research artifacts, not wired into the demo's runtime routing).

### 7.1 GNN/ — Unsupervised GNN account allocation

| File | Function |
|---|---|
| `run_epoch_allocation.py` | Epoch pipeline entry: each epoch build graph → retrain with migration loss → evaluate next epoch (cross-shard ratio/load variance/migration count); outputs `allocation_epoch*.csv` (partition map) |
| `allocation_config.yaml` | Reproducibility baseline: `seed:42`, `k:16`, `train_epochs:200` (seed flows into torch/np/KMeans for determinism) |
| `baselines/unsup_cluster.py` | GNN model + losses (reconstruction/balance/entropy/smoothness/migration) + `cluster_and_report` |
| `baselines/partition_eval.py` | Evaluate comparison strategies (random/kmeans/metis/scheduler) |
| `datasets/build_address_graph.py` | Build account interaction graph from txs (with workload `b_i` and edge counts, outputs `.pt`) |
| `docker/` | CUDA 11.6 / PyTorch 1.12.1 / PyG 2.1.0 image |
| `outputs*/` | Historical allocation & metric artifacts |

Model: a two-stage `GCNConv` encoder → soft allocation matrix `S=softmax(Z)`, placing frequently-interacting accounts on the same shard to lower the cross-shard ratio while balancing load.

### 7.2 gnn-workload-drift/ — 100k-block workload-drift experiment

A self-contained replica of `GNN/`, scaled to **100,000 blocks** (24250000–24349999, ~34.5M txs), 20 epochs × 5000 blocks. Adds `--eval_on_train` (evaluate each epoch on its own training set, removing the new-account fallback effect) and `--neg_ratio`.
"Workload drift": measures whether the allocation converges or drifts as on-chain load evolves — a flat/rising cross-shard ratio = non-convergence (drift); migration count growing proportionally with account count = constant-rate drift. `EXPERIMENT_100K.md` has an RTX-5090-32GB feasibility analysis. Entry `./run_experiment_100k.sh`.

### 7.3 Relationship of the two allocation schemes

The GNN `allocation_epoch*.csv` is an **offline research/baseline artifact**; the demo's on-chain routing uses the simpler deterministic rule `Addr2Shard = int(addr[-8:],16) % ShardNum` (see `gen_demo_assets.py`). They are independent.

---

## 8. scripts/demo/ — Cross-Shard TEE Demo

**Paper**: full closed loop. A one-shot, self-verifying end-to-end demo in two variants:

- `run_cross_shard_demo.sh` — single-enclave variant (1 enclave per shard, m=1 fallback)
- `run_cross_shard_demo_pool.sh` — enclave-pool variant (§IV-C: 1 major + 1 guardian per shard, c=2)

### 8.1 Assets

| File | Description |
|---|---|
| `Counter.sol` | Minimal Solidity 0.5.11 contract (slot0 `counter`, `increment()`/`add()`/`counter()`) |
| `build/Counter.{abi,bin,bin-runtime}` | solc artifacts (bin=creation bytecode, bin-runtime=preseed bytecode) |
| `gen_demo_assets.py` | Deterministically generates `gen/*`: brute-force-searches addresses whose `last8hex%2` lands on the target shard, derives real deploy addresses via `create_address` |
| `gen/alloc.json` | Genesis preseed: 3 EOAs + Counter_B (shard1, slot0=100) + Counter_C (shard0, slot0=200) |
| `gen/txs.json` | 6 txs: deploy A + 3 shard0→shard1 (B: 100→122) + 2 shard1→shard0 (C: 200→206) |
| `gen/meta.json` | Addresses & selectors, read by the script for final-state queries |
| `registry_operators.json` | 4 enclave operators' id+stake (input to the registration/staking demo) |

> Known limitation: deployed contract code exists only on the deploying shard, so other shards can't locally detect a cross-shard call to a deployed contract. The demo therefore uses a real deploy (Counter_A, validates the deploy path) + alloc preseed (Counter_B/C, carry both cross-shard directions).

### 8.2 Flow

The script auto-builds the three components → sets `TeeRpcEndPoints` → cleans ports/old state → starts `tee-enclave → tee-host → shards → supervisor` in order → the supervisor reads `txs.json`, routes by `Addr2Shard`, injects → the script polls `[Demo]` log markers to verify the closed loop (8 steps single-enclave, 11 steps pool) → queries final contract state and asserts.

### 8.3 Pool-variant optional switches (env vars, all default off)

| Switch | Paper | What it does |
|---|---|---|
| `VERIFY_MERKLE=1` | §IV-B2 | Merkle-proof-authenticated cross-shard reads: shard generates proofs, tee-host carries them, major/guardian verify each item |
| `REGISTRY=1` | §IV-C1 | Run the enclave registration/staking/Commit-Reveal demo afterward |
| `CHALLENGE=1` | §IV-C2 | Set chain-side `EnableChallenge=1` (challenge acceptance switch) |
| `OCC_TIMEOUT_DEMO=1` | §IV-B | `OccTimeoutSec=2` to reliably trigger timeout rollback (source-shard force-revert + target-shard force-unlock) |

Example: `VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool.sh`

---

## 9. Transaction data/ — Transaction Dataset

| File | Function |
|---|---|
| `download.py` | Interactive downloader (Block/BlockTransaction zips for blocks `24250000to24499999`) |
| `stat_BlockTransaction.py` | Stream-stats the zip CSV totals (~3.28B txs, ~9.62M ETH fees) |

This is the upstream data source for the GNN/drift pipelines (the 7.5GB zip in `GNN/` is this). The demo's `gen/*` assets are independently generated by `gen_demo_assets.py` and are unrelated.

---

## 10. vsock-rpc-demo — vsock RPC example

Module name `vsock-rpc`, entry `main/main.go` (cobra `start`). A vsock-RPC example project for early vsock-link validation. See `BUILD_AND_RUN_EN.md` §6.

---

## Appendix A: End-to-end data flow

```
1. User submits a cross-shard contract-call tx
2. Packed into a block, executed in local EVM
3. CALL detects cross-shard (sharding-evm instructions.go) → ErrCrossShardCall
4. ApplyTransaction sets tx.SendTee=true, skips local execution
5. PBFT consensus reaches, HandleinCommit collects teeTxs, calls SendTxsToTee()
   ──gRPC──▶ tee-host chain_server (17178)
6. tee-host: single enclave → PutTx directly; pool → master executes+captures ReadContext → broadcasts to guardian → collects quorum votes
   ──TCP/vsock──▶ tee-enclave (50051)
7. enclave: build stateless EVM → ApplyMessage
   on missing state ──GetState/GetCode/GetAccount──▶ tee-host enclave_server ──gRPC──▶ owning shard
   (with VERIFY_MERKLE=1 the shard returns a Merkle proof, enclave verifies each item)
8. execution done → build RWSetTx from rwset.GlobalRWset → Ed25519 sign → return to tee-host
9. tee-host ──PutRWTx──▶ source shard (12886) → create Transaction{RWSetTx}, add to pool
10. RWSetTx packed into new block, HandleinCommit runs OCC three-phase state machine:
    target shard lock (RelayedRW) → source shard tally (Locked) → CommitRw write / RevertRW revert+unlock
    (with OCC_TIMEOUT on, stuck txs are force-reverted + force-unlocked by enforceOccTimeout)
```

## Appendix B: Ports & roles

| Port | Protocol | Owner | Purpose |
|---|---|---|---|
| `17178` | TCP | tee-host chain_server | Receives shard SendTxs (pool major: 17178/17188, guardian: 17179/17189) |
| `5005` | TCP/vsock | tee-host enclave_server | Enclave calls back for state (pool: 5005/5006/5015/5016) |
| `17100+` | TCP | tee-host pool_rpc | Intra-pool master↔slave |
| `50051` | TCP/vsock | tee-enclave | Receives PutTx (multi-instance: 50051/50052/50061/50062) |
| `12886+` | TCP | sharding-blockchain rpc_server | PutRWTx/GetState/GetAccount/GetCode (+shardID) |
| `32217+` | TCP | PBFT nodes | Inter-node consensus (demo 2 shards: 32217/32227, 32317/32327) |
| `38800` | TCP | supervisor | Monitor node |

## Appendix C: Merkle proof essentials (§IV-B2)

- **Commit-before-Prove**: `chain/stateproof.go` `proveSnapshot()` calls `Statedb.Commit(height,true,false)` then reopens `state.New(root,db)` before opening any trie to prove (error string `"commit before prove: %w"`). `IntermediateRoot` alone is insufficient — its nodes stay in the original trie's working set, unresolvable by a fresh trie.
- **Proof responses carry the Account**: `GetCodeWithProof`/`GetAccountWithProof` responses embed `Account` (Nonce/Balance/StorageRoot/CodeHash); `GetStateWithProof` carries `StorageRootHex`+`StateRootHex` as anchor. The enclave verifies code via `keccak(code)==code_hash` (code isn't stored in the trie).
- **Switch**: default off. tee-host config `sharding.verify_merkle=true` gates whether `ChainProofRpc` is called; once registered the chain always serves it.

## Appendix D: OCC timeout-rollback essentials (§IV-B)

- **Config**: `OccTimeoutEnabled` (default 0, off) / `OccTimeoutSec` (default 30) in `paramsConfig.json`.
- **Primitives** (`core/txpool.go`): `MarkOccPending/MarkOccLocked/ClearOcc` record timestamps; `ExpiredPending/ExpiredLockedHeld` return over-time txHashes; `ForceRevert` forces `reverted` (**monotone** — a late lock reply can't flip a terminal state).
- **Wiring** (`pbftInside_module.go` `enforceOccTimeout`): the primary checks each block before this round's relay. Source-shard view: `ExpiredPending` → `ForceRevert` → fan-out `reverted` → wake dependents (cascade) → `ClearOcc`; target-shard view: `ExpiredLockedHeld` → force `UnLockState` (prevent lock-leak poisoning) → `ClearOcc`.
- **Granularity**: block-level. `OccTimeoutSec` should be ≥ several block intervals, else in-flight txs get falsely reverted.

---

*Document date: 2026-08-28 · Based on `cross-shard-tee-demo` branch (commit f7966a1)*
