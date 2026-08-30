# Component Documentation

> This document describes every component of the `sharding-evm-emulator` (Symphony) project — its responsibilities, key files and code locations, and how they work together to form the full closed loop of "cross-shard contract call → TEE execution → RWSet → OCC validation."
>
> The companion build & run instructions are in [`BUILD_AND_RUN_EN.md`](./BUILD_AND_RUN_EN.md); the Chinese version of this document is [`COMPONENTS.md`](./COMPONENTS.md).

---

## 0. Project Positioning

Symphony is a **sharded blockchain system** supporting EVM smart contracts. Core innovation: when a cross-shard smart-contract call occurs, the transaction is sent to a **TEE enclave** for execution by a stateless EVM; the enclave pulls state from shards on demand, then produces a read-write set (RWSet) that each shard validates and commits via **OCC (Optimistic Concurrency Control)**.

The project is organized into four responsibility layers: **Shard-chain layer**, **TEE execution layer**, **Enclave pool & governance layer**, **GNN partitioning layer**.

---

## 1. Component Overview

| Component | Directory | responsibility |
|---|---|---|---|
| Sharded blockchain emulator | `sharding-blockchain/` | PBFT-consensus shard chain + cross-shard detection + OCC validation/commit + Merkle proof + registry/adjudication |
| Main-chain EVM library | `sharding-evm/` |  Modified go-ethereum; detects cross-shard calls in the CALL opcode |
| TEE communication proxy | `tee-host/` |  Shard ↔ enclave message forwarding + enclave pool re-execution voting + challenge detection |
| In-enclave execution engine | `tee-enclave/` |  Receives txs in the enclave, runs stateless EVM, signs, returns RWSetTx |
| Stateless EVM library | `enclave-evm/` |  Modified go-ethereum; pulls state remotely via vsock/TCP + records RWSet |
| GNN partitioning | `GNN/` |  Graph neural network account partitioning to lower cross-shard ratio |
| Cross-shard TEE demo | `scripts/demo/` | One-shot self-verifying end-to-end demo (single-enclave / enclave-pool variants) |
| vsock RPC example | `vsock-rpc-demo/` |  vsock RPC example project |

> `sharding-evm` and `enclave-evm` are two independent modified copies of go-ethereum, used as EVM libraries for the main chain and the enclave respectively (imported via each module's `go.mod` `replace`); they are generally not run as standalone executables.

---

## 2. sharding-blockchain — Sharded Blockchain Emulator

**Entry**: `sharding-blockchain/main.go` (module name `blockEmulator`, parses args via `spf13/pflag`)

This is the system backbone. It implements the PBFT-consensus shard chain, executes transactions in a local EVM and detects cross-shard calls, forwards cross-shard transactions to the TEE, then runs the OCC three-phase state machine over the RWSetTx the TEE returns. It also hosts the chain-side governance: Merkle proofs, enclave registration/staking, the four Challenge adjudications, and OCC timeout rollback.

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
| `messageHandle.go` | TCP message receive loop |

`HandleinCommit()` classifies txs into `relay1Txs` (outgoing), `relay2Txs` (incoming), `interShardTxs` (intra-shard), `teeTxs` (TEE-bound).
`enforceOccTimeout()` is invoked by the primary each block, before this round's relay (see §2.11).


---

## 3. sharding-evm — Main-chain EVM library (cross-shard detection)

Modified go-ethereum, imported as the EVM library of `sharding-blockchain` (via `replace`); not run standalone.


> Key difference from `enclave-evm`: sharding-evm **detects** cross-shard calls and rejects them; enclave-evm **does not detect** (everything in the enclave is treated as local execution).

---

## 4. tee-host — TEE Communication Proxy


tee-host bridges shards and the enclave, and implements the enclave-pool re-execution voting and challenge detection. 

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

### 4.2 enclave_pool/ — Enclave pool re-execution voting


| File | Function |
|---|---|
| `enclave_pool/enclave_pool.go` | Role constants + `BlockTask` + hash helpers |
| `enclave_pool/init.go` | `Runtime`/`InitFromConfig()` (reads `enclave_pools.self`, picks role) |
| `enclave_pool/clients.go` | gRPC clients `replicateExec`/`vote` |
| `enclave_pool/pool_executor.go` | Master-side `PoolExecutor` (execute+broadcast+collect votes+pushback) |
| `enclave_pool/replica_server.go` | Slave-side `ReplicaServer` (re-execute+vote) |

Package-level entry `enclave_pool.Submit(task)` is called by chain_server.

### 4.3 challenge/ — Four Challenge detection points

| Detection function | Trigger |
|---|---|
| `OnHashMismatch` | guardian re-exec hash disagrees with master (Correctness) |
| `OnVoteTimeout` | c votes not collected within δ_off (Voting) |
| `WatchLiveness` | guardian background watchdog, no master activity for τ_live (Liveness) |
| `CheckStale` | read height lags current by > τ_slack before guardian re-exec (Stale) |


---

## 5. tee-enclave — In-Enclave Execution Engine

**Entry**: `tee-enclave/main.go` (module name `tee-enclave`)

Runs in the TEE. On startup it generates an Ed25519 keypair and listens on 50051 (TCP/vsock per `config.yml` `mode`). It receives `PutTx` from tee-host, executes with `enclave-evm`, and returns a signed `RWSetTx`.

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

Modified go-ethereum, imported as the EVM library of `tee-enclave` 

---

## 7. GNN — Graph Neural Network Partitioning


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

---

## 8. scripts/demo/ — Cross-Shard TEE Demo

A one-shot, self-verifying end-to-end demo:

- `run_cross_shard_demo_pool.sh` — enclave-pool variant (1 major + 1 guardian per shard, c=2)

---
