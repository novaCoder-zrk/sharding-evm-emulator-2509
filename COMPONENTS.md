# 组件说明文档

> 本文档描述 `sharding-evm-emulator`（Symphony）项目的全部组件、各自职责、关键文件与代码位置，以及它们如何协同构成「跨分片合约调用 → TEE 执行 → RWSet → OCC 校验」的完整闭环。
>
> 对应的构建运行说明见 [`BUILD_AND_RUN.md`](./BUILD_AND_RUN.md)；英文版见 [`COMPONENTS_EN.md`](./COMPONENTS_EN.md)。

---

## 0. 项目定位

Symphony 
项目按职责分为四层结构：**分片链层**、**TEE 执行层**、**Enclave 池与治理层**、**GNN 分区层**。

---

## 1. 组件总览

| 组件 | 目录 |  职责 |
|---|---|---|---|
| 分片区块链仿真器 | `sharding-blockchain/` | PBFT 共识分片链 + 跨分片检测 + OCC 校验提交 + Merkle 证明 + 注册/裁决 |
| 主链 EVM 库 | `sharding-evm/` | 改造版 go-ethereum，在 CALL 操作码中检测跨分片调用 |
| TEE 通信代理 | `tee-host/`  | 分片 ↔ enclave 消息转发 + enclave pool 复执投票 + challenge 检测 |
| TEE 内执行引擎 | `tee-enclave/` | enclave 内接收交易、无状态 EVM 执行、签名、返回 RWSetTx |
| 无状态 EVM 库 | `enclave-evm/` | 改造版 go-ethereum，通过 vsock/TCP 远程拉取状态 + RWSet 记录 |
| GNN 分区 | `GNN/`  | 图神经网络账户分片，降低跨分片率 |
| 跨分片 TEE Demo | `scripts/demo/` | 一键自验证的端到端 demo（单 enclave / enclave pool 两版） |
| vsock 通信示例 | `vsock-rpc-demo/`  | vsock RPC 通信示例工程 |

> `sharding-evm` 与 `enclave-evm` 是两份独立的改造版 geth，分别作为主链和 enclave 的 EVM 库（通过各模块 `go.mod` 的 `replace` 引入），一般不单独运行为可执行程序。

---

## 2. sharding-blockchain — 分片区块链仿真器

**入口**：`sharding-blockchain/main.go`（模块名 `blockEmulator`，用 `spf13/pflag` 解析参数）

这是整个系统的主干。它实现 PBFT 共识的分片链，在本地 EVM 中执行交易并检测跨分片调用，把跨分片交易转发给 TEE，再对 TEE 返回的 RWSetTx 跑 OCC 三阶段状态机。它同时承载链侧治理：Merkle 证明、enclave 注册/质押、四种 Challenge 裁决、OCC 超时回滚。

### 2.1 build/ — 节点构建与启动

| 文件 | 功能 |
|---|---|
| `build/build.go` | 启动逻辑：`BuildSupervisor()` 启动监控节点，`BuildNewPbftNode()` 启动 PBFT 节点 |
| `build/io_file_helper.go` | IP 表读取、批处理脚本生成 |
| `build/tool.go` | 辅助工具 |

### 2.2 chain/ — 区块链核心

| 文件 | 功能 |
|---|---|
| `chain/blockchain.go` | **核心**：`BlockChain` 结构体，区块生成、交易执行、状态管理、OCC 锁、Merkle 证明生成 |
| `chain/stateproof.go` | **Merkle 证明**：`ProveState/ProveAccount/ProveCode`，采用「Commit-before-Prove」模式（先 Commit 再重开 trie 取证，详见 §2.10） |

关键函数（`blockchain.go`）：
- `GenerateBlock()` — 从 txpool 打包交易、执行、生成新区块
- `ApplyTransaction()` — 逐笔执行；当 `msgResult.Err == vm.ErrCrossShardCall` 时标记 `tx.SendTee = true` 不本地执行（**跨分片检测点**）
- `LockState()` / `UnLockState()` / `WriteState()` / `WriteAccount()` — OCC 锁与状态写入
- `Get_PartitionMap()` — 查询账户所在分片

### 2.3 core/ — 核心数据类型

| 文件 | 功能 |
|---|---|
| `core/transaction.go` | 交易定义，含跨分片/TEE/OCC 全部字段（`SendTee`、`RWSetTx`、`RelayedRW`、`Locked`、`CommitRw`、`RevertRW` 等） |
| `core/block.go` | 区块头与区块 |
| `core/account.go` | 账户与账户状态 |
| `core/txpool.go` | 交易池：普通队列 + 跨分片中继池 + OCC 状态追踪 + OCC 超时回滚原语 |
| `core/execution.go` | EVM 执行环境与结果 |

OCC 状态机字段：`RelayedRW`（是否首次中继加锁）→ `Locked`（已锁定）→ `CommitRw`/`RevertRW`（提交/回滚）。
`TryCommit()` 收集各分片锁定结果，全成功则 `"commited"`，任一失败则 `"reverted"`。

### 2.4 consensus_shard/pbft_all/ — PBFT 共识

| 文件 | 功能 |
|---|---|
| `pbft.go` | PBFT 节点主结构，三阶段共识 |
| `pbftInside_module.go` | **跨分片处理核心**：`HandleinCommit()` 含完整 OCC 状态机 + `SendTxsToTee()` + `enforceOccTimeout()` |
| `pbftOutside_module.go` | 网络消息接收分发 |
| `messageHandle.go` | TCP 消息接收循环 |

`HandleinCommit()` 把交易分为：`relay1Txs`（outgoing）、`relay2Txs`（incoming）、`interShardTxs`（片内）、`teeTxs`（需 TEE 执行）。
`enforceOccTimeout()` 每出块由主节点在当轮中继前检查超时事务（详见 §2.11）。


---

## 3. sharding-evm — 主链 EVM 库（支持跨分片检测）

基于 go-ethereum 修改，作为 `sharding-blockchain` 的 EVM 库（replace 引入），不单独运行。


> 与 `enclave-evm` 的关键区别：sharding-evm **检测**跨分片调用并拒绝；enclave-evm **不检测**（enclave 内全视本地执行）。

---

## 4. tee-host — TEE 通信代理


tee-host 是分片与 enclave 之间的桥梁，同时实现 enclave pool 复执投票和 challenge 检测。

### 4.1 模块结构

| 文件/目录 | 功能 |
|---|---|
| `main/cmd/start.go` | 启动顺序：`initPartition` → `enclave_pool.InitFromConfig+Start` → `chainServer.Start` → `enclaveServer.Start` |
| `module/server/chain_server/` | 外部 gRPC server（监听 `rpc.port`，如 17178）；`SendTxs` 调 `enclave_pool.Submit` |
| `module/server/enclave_server/` | enclave 侧 server（TCP/vsock）；`verify_merkle=true` 时同 handler 再注册 `EnclaveProofRpc` |
| `module/handler/chain_handler/` | `SendTxs()`：接收分片交易入 pool |
| `module/handler/enclave_handler/` | `GetState/GetCode/GetAccount` 转发到分片；`StartCapture/StopCapture/AttachReadContext` 供 pool 捕获/注入 ReadContext |
| `module/request/request_enclave/` | `PutTX`：向 enclave 发交易（TCP/vsock 由配置定） |
| `module/request/request_chain/` | `PutRWTx` 回推分片、`GetState/GetCode/GetAccount` 查分片 |
| `module/partition/` | 分区映射表（地址→分片） |
| `module/types/` | RWSetTx 数据结构 |
| `module/conf/` | 配置解析 |
| `module/tx_consumer/` | **遗留/未启用**：旧 consumer 循环（已被 pool 路径取代） |

### 4.2 enclave_pool/ — Enclave pool 复执投票



| 文件 | 功能 |
|---|---|
| `enclave_pool/enclave_pool.go` | 角色常量 + `BlockTask` + hash 辅助 |
| `enclave_pool/init.go` | `Runtime`/`InitFromConfig()`（读 `enclave_pools.self` 定角色） |
| `enclave_pool/clients.go` | gRPC 客户端 `replicateExec`/`vote` |
| `enclave_pool/pool_executor.go` | master 侧 `PoolExecutor`（执行+广播+收票+回推） |
| `enclave_pool/replica_server.go` | slave 侧 `ReplicaServer`（复执+投票） |

包级入口 `enclave_pool.Submit(task)` 供 chain_server 调用。

### 4.3 challenge/ — 四种 Challenge 检测

| 检测点函数 | 触发 |
|---|---|
| `OnHashMismatch` | guardian 复执 hash 与 master 不一致（Correctness） |
| `OnVoteTimeout` | δ_off 内未凑齐 c 票（Voting） |
| `WatchLiveness` | guardian 后台看门狗，τ_live 无 master 活动（Liveness） |
| `CheckStale` | guardian 复执前读取高度落后超 τ_slack（Stale） |


---

## 5. tee-enclave — TEE 内执行引擎

**入口**：`tee-enclave/main.go`（模块名 `tee-enclave`）

运行在 TEE 环境中，启动时生成 Ed25519 签名密钥对，监听 50051（TCP/vsock 由 `config.yml` 的 `mode` 定）。接收 tee-host 的 `PutTx`，内部用 `enclave-evm` 执行并返回签名后的 `RWSetTx`。

| 文件 | 功能 |
|---|---|
| `main.go` | 生成密钥对、启动 gRPC server；支持 `-listen`/`-host` flag 覆盖（多实例用） |
| `handler/handler.go` | `PutTx()`：RLP 解码 → 构建无状态 EVM → `ApplyMessage` 执行 → 生成 RWSetTx → 签名 → 返回 |
| `evm/statedb.go` | `BuilEVM()`：构建无状态 EVM（空内存 DB） |
| `signer/signer.go` | Ed25519 签名与验证 |
| `server/vsockserver.go` | gRPC server，按配置选 TCP/vsock 监听 |
| `test-client/client.go` | 测试客户端 |

执行流程：解码 → 无状态 EVM → 执行中遇缺失状态则经 `enclave-evm` 的 request 模块向 tee-host 拉取 → 从 `rwset.GlobalRWset` 构造 RWSetTx → 签名 → 返回。

---

## 6. enclave-evm — 无状态 EVM 库

基于 go-ethereum 修改，作为 `tee-enclave` 的 EVM 库，不单独运行。
---

## 7. GNN — 图神经网络分区

| 文件 | 功能 |
|---|---|
| `run_epoch_allocation.py` | epoch 管线入口：每 epoch 构图 → 带迁移损失重训 → 在下 epoch 评估（跨分片率/负载方差/迁移数），输出 `allocation_epoch*.csv`（分区图） |
| `allocation_config.yaml` | 复现基线：`seed:42`、`k:16`、`train_epochs:200`（seed 流入 torch/np/KMeans 保证确定性） |
| `baselines/unsup_cluster.py` | GNN 模型 + 损失（重构/负载平衡/熵/平滑/迁移）+ `cluster_and_report` |
| `baselines/partition_eval.py` | 评估对比策略（random/kmeans/metis/scheduler） |
| `datasets/build_address_graph.py` | 从交易构建账户交互图（带负载 `b_i` 和边计数，输出 `.pt`） |
| `docker/` | CUDA 11.6 / PyTorch 1.12.1 / PyG 2.1.0 镜像 |
| `outputs*/` | 历史分配与指标产物 |


---

## 8. scripts/demo/ — 跨分片 TEE Demo

一键自验证的端到端 demo：

- `run_cross_shard_demo_pool.sh` — enclave pool 版（每分片 1 major + 1 guardian，c=2）


---
