# Symphony

**The current version of the code is intended for reviewers only.**

```
┌─────────────────────────────────────────────────────────────────────┐
│                     Configuration Shard                             │
└────────────────────────────┬────────────────────────────────────────┘
                             │
        ┌────────────────────┼────────────────────┐
        │                    │                    │
        ▼                    ▼                    ▼
┌───────────────┐    ┌───────────────┐    ┌───────────────┐
│   Shard 0     │    │   Shard 1     │    │   Shard 2     │
│  ┌─────────┐  │    │  ┌─────────┐  │    │  ┌─────────┐  │
│  │PBFT Node│  │    │  │PBFT Node│  │    │  │PBFT Node│  │
│  │┌───────┐│  │    │  │┌───────┐│  │    │  │┌───────┐│  │
│  ││EVM    ││  │    │  ││EVM    ││  │    │  ││EVM    ││  │
│  ││+State ││  │    │  ││+State ││  │    │  ││+State ││  │
│  ││+Lock  ││  │    │  ││+Lock  ││  │    │  ││+Lock  ││  │
│  │└───────┘│  │    │  │└───────┘│  │    │  │└───────┘│  │
│  │         │  │    │  │         │  │    │  │         │  │
│  │gRPC Svr │◄─┼────┼──┤         │  │    │  │         │  │
│  └─────────┘  │    │  └─────────┘  │    │  └─────────┘  │
└───────┬───────┘    └───────┬───────┘    └───────┬───────┘
        │                    │                    │
        │  gRPC              │                    │
        ▼                    ▼                    ▼
┌─────────────────────────────────────────────────────────────────────┐
│                           tee-host                                  │
│  ┌─────────────────┐        ┌──────────────────┐                    │
│  │  Chain Server    │       │ Enclave Server    │                   │
│  │  (TCP )          │       │ (vsock )          │                   │
│  │  - SendTxs       │       │ - GetState        │                   │
│  │                  │       │ - GetCode         │                   │
│  └────────┬─────────┘       │ - GetAccount      │                   │
│           │                 └────────┬──────────┘                   │
│           ▼                           ▲                             │
│  ┌─────────────────┐                  │                             │
│  │    TxPool       │                  │                             │
│  │  ┌───────────┐  │                  │                             │
│  │  │ Consumer   │──┼──── vsock ──────┘                             │
│  │  │            │──┼──── vsock ──────┐                             │
│  │  └───────────┘  │                  │                             │
│  └─────────────────┘                  │                             │
│                                       ▼                             │
│                          ┌────────────────────────┐                 │
│                          │   TEE Enclave          │                 │
│                          │  ┌──────────────────┐  │                 │
│                          │  │ Stateless EVM    │  │                 │
│                          │  │ (enclave-evm)    │  │                 │
│                          │  │  - RWSet         │  │                 │
│                          │  │                  │  │                 │
│                          │  └──────────────────┘  │                 │
│                          └────────────────────────┘                 │
└─────────────────────────────────────────────────────────────────────┘
```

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

## Quickstart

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

bash scripts/demo/run_cross_shard_demo_pool_en.sh 

```


---

## Documentation

| Document | Language | Description |
|---|---|---|
| [COMPONENTS.md](./COMPONENTS.md) | 中文 | 组件说明：各组件职责、关键文件、端到端数据流 |
| [COMPONENTS_EN.md](./COMPONENTS_EN.md) | English | Component descriptions, key files, end-to-end data flow |
| [BUILD_AND_RUN.md](./BUILD_AND_RUN.md) | 中文 | 编译与运行：各模块构建方式 + 端到端联调 |
| [BUILD_AND_RUN_EN.md](./BUILD_AND_RUN_EN.md) | English | Build & run instructions + end-to-end integration |

