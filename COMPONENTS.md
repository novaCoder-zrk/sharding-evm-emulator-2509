# 组件说明文档

> 本文档描述 `sharding-evm-emulator`（Symphony）项目的全部组件、各自职责、关键文件与代码位置，以及它们如何协同构成「跨分片合约调用 → TEE 执行 → RWSet → OCC 校验」的完整闭环。
>
> 对应的构建运行说明见 [`BUILD_AND_RUN.md`](./BUILD_AND_RUN.md)；英文版见 [`COMPONENTS_EN.md`](./COMPONENTS_EN.md)。

---

## 0. 项目定位

Symphony 是一个支持 EVM 智能合约的**分片区块链仿真系统**（学术验证项目）。核心创新：当跨分片智能合约调用发生时，将交易发送到 **TEE enclave** 中用无状态 EVM 执行，enclave 从各分片按需拉取状态，执行完成后生成读写集（RWSet），由各分片通过 **OCC（乐观并发控制）** 校验并提交。

项目分论文四层结构：**分片链层（§IV-A）**、**TEE 执行层（§IV-B）**、**Enclave 池与治理层（§IV-C）**、**GNN 分区层（§IV-D）**。

---

## 1. 组件总览

| 组件 | 目录 | 语言 | 论文 | 一句话职责 |
|---|---|---|---|---|
| 分片区块链仿真器 | `sharding-blockchain/` | Go | §IV-A | PBFT 共识分片链 + 跨分片检测 + OCC 校验提交 + Merkle 证明 + 注册/裁决 |
| 主链 EVM 库 | `sharding-evm/` | Go | §IV-B | 改造版 go-ethereum，在 CALL 操作码中检测跨分片调用 |
| TEE 通信代理 | `tee-host/` | Go | §IV-B | 分片 ↔ enclave 消息转发 + enclave pool 复执投票 + challenge 检测 |
| TEE 内执行引擎 | `tee-enclave/` | Go | §IV-B | enclave 内接收交易、无状态 EVM 执行、签名、返回 RWSetTx |
| 无状态 EVM 库 | `enclave-evm/` | Go | §IV-B | 改造版 go-ethereum，通过 vsock/TCP 远程拉取状态 + RWSet 记录 |
| GNN 分区 | `GNN/`、`gnn-workload-drift/` | Python | §IV-D | 图神经网络账户分片，降低跨分片率 |
| 跨分片 TEE Demo | `scripts/demo/` | Bash/Python/Solidity | 全流程 | 一键自验证的端到端 demo（单 enclave / enclave pool 两版） |
| 交易数据集 | `Transaction data/` | Python | §IV-D | 原始链上交易数据下载与统计 |
| vsock 通信示例 | `vsock-rpc-demo/` | Go | — | vsock RPC 通信示例工程 |

> `sharding-evm` 与 `enclave-evm` 是两份独立的改造版 geth，分别作为主链和 enclave 的 EVM 库（通过各模块 `go.mod` 的 `replace` 引入），一般不单独运行为可执行程序。

---

## 2. sharding-blockchain — 分片区块链仿真器

**入口**：`sharding-blockchain/main.go`（模块名 `blockEmulator`，用 `spf13/pflag` 解析参数）
**论文**：§IV-A

这是整个系统的主干。它实现 PBFT 共识的分片链，在本地 EVM 中执行交易并检测跨分片调用，把跨分片交易转发给 TEE，再对 TEE 返回的 RWSetTx 跑 OCC 三阶段状态机。它同时承载论文 §IV-C 的链侧治理：Merkle 证明、enclave 注册/质押、四种 Challenge 裁决、OCC 超时回滚。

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
| `view_change.go` | 视图切换 |
| `messageHandle.go` | TCP 消息接收循环 |

`HandleinCommit()` 把交易分为：`relay1Txs`（outgoing）、`relay2Txs`（incoming）、`interShardTxs`（片内）、`teeTxs`（需 TEE 执行）。
`enforceOccTimeout()`（论文 §IV-B）每出块由主节点在当轮中继前检查超时事务（详见 §2.11）。

### 2.5 RPC 服务（分片对外接口）

| 目录/文件 | 功能 |
|---|---|
| `rpc_server/rpcserver.go` | gRPC 服务器，监听 TCP 12886+shardID；注册 `RpcServer` + `ChainProofRpcServer`（Merkle 证明服务） |
| `rpc_handler/handler.go` | `PutRWTx()`（接 TEE 返回的 RWSetTx 入池）、`GetState/GetCode/GetAccount`（状态查询） |
| `rpc_handler/proof_challenge_handler.go` | `ProofHandler`：实现 `ChainProofRpc`（`GetStateWithProof` 等）+ `ChallengeApi`（注册/质押/裁决） |
| `rpcmodule/rpc_request.go` | `SendTxsToTee()`：RLP 编码后 gRPC 发往 tee-host |

### 2.6 tee_registry/ — Enclave 注册、质押、Commit-Reveal、Challenge 裁决

**论文**：§IV-C1（注册质押）+ §IV-C2（四种 Challenge 链侧裁决）

| 文件 | 功能 |
|---|---|
| `tee_registry/registry.go` | 进程单例账本（JSON 持久化 `expTest/database/tee_registry.json`）。`Register/Reveal/FinalizeEpoch` + 质押罚没/奖励原语 |
| `tee_registry/challenge.go` | `Adjudicate()` 四种裁决：Correctness / Voting / Liveness / Stale |
| `tee_registry/registry_test.go` | 单测 |

注册流程：`Register(e_id, ρ占位, pk, c=SHA256(r), stake)` → `Reveal(r)`（不揭示/错揭示 → 没收质押）→ `FinalizeEpoch`：`Re=Hash(r1⊕…⊕rk)`、`S_o=Hash(Re‖pk) mod K`、分片内 score 最小者为 major。远程证明 ρ 为占位校验（真实为 Automata DCAP）。

四种 Challenge（检测点在 `tee-host/module/challenge`，裁决在此）：

| 类型 | 检测点 | 裁决 |
|---|---|---|
| Correctness | master 发现 guardian 复执 hash 不一致 | 读集重放矛盾→罚 major 一半、挑战者得一半；否则罚挑战者 |
| Voting | δ_off 内未凑齐 c 票 | 票够→驳回；否则按重放方向罚未投票/投赞成者并分配 |
| Liveness | guardian τ_live 内无 master 活动 | `height_s−height_m > τ_live` → 罚 major 一半 |
| Stale | guardian 复执前比对读取高度 vs 当前高度 | 落后超 τ_slack → 罚 major 一半 |

> 两侧开关：链侧 `paramsConfig.json` 的 `EnableChallenge` + tee-host `enclave_pools.challenge.enable`，默认关。

### 2.7 其他模块

| 目录 | 功能 |
|---|---|
| `statedb/` | `MakePreState()`/`MakeLevelDBPreState()` 从 genesis alloc 初始化 StateDB |
| `message/` | PBFT 共识消息 + 中继/Broker/CLPA 消息类型 |
| `networks/p2pNetwork.go` | P2P 网络层（TCP 连接管理、消息收发） |
| `storage/storage.go` | BoltDB 区块持久化 |
| `supervisor/` | 监督节点（交易注入、指标收集，`measure/` 含 TPS/跨分片率/确认延迟） |
| `partition/` | CLPA 图划分算法 |
| `params/` | 全局配置（`global_config.go` 含 `EnableChallenge`、`OccTimeoutEnabled/Sec` 等） |
| `demotools/tee_registry/` | CLI 驱动跑注册/质押/Commit-Reveal demo |
| `demotools/verify_assets/` | 进程内无网络验证 demo 资产（alloc/txs/meta） |
| `zPrecompileScripts/` | 跨平台交叉编译脚本（`GOOS/GOARCH` 产出原生二进制，非 EVM precompile） |
| `expTest/` | 实验产物（`database/chainDB`、`log`、`result`） |
| `figurePlot/` | 出图脚本（交易分布、tx pool 变化） |

---

## 3. sharding-evm — 主链 EVM 库（支持跨分片检测）

**论文**：§IV-B。基于 go-ethereum 修改，作为 `sharding-blockchain` 的 EVM 库（replace 引入），不单独运行。

关键改动：

| 文件 | 改动 |
|---|---|
| `core/vm/instructions.go` | **CALL 操作码中加分片检查**：`fromShard != toShard` 则返回 `ErrCrossShardCall` |
| `core/vm/evm.go` | `EVM` 加 `PartitionMap` + `ShardNum` + `CalculatePartition()` |
| `core/vm/interface.go` | StateDB 接口加锁方法 `LockState/UnlockState/ReleaseAllTxLocks` |
| `core/vm/errors.go` | `ErrCrossShardCall` 错误定义 |
| `core/state/statedb.go` | `StateLock` 结构 + `stateLockTable sync.Map` 状态级互斥锁 |

> 与 `enclave-evm` 的关键区别：sharding-evm **检测**跨分片调用并拒绝；enclave-evm **不检测**（enclave 内全视本地执行）。

---

## 4. tee-host — TEE 通信代理

**入口**：`tee-host/main/main.go`（cobra 命令 `start`）
**论文**：§IV-B（转发）+ §IV-C（pool 复执投票 + challenge 检测）

tee-host 是分片与 enclave 之间的桥梁，同时实现论文 §IV-C 的 enclave pool 复执投票和 challenge 检测。一个 tee-host 进程 = pool 内一个节点（master/slave 由配置 `enclave_pools.self` 决定）。启动时拉起两个 gRPC server：`chain_server`（TCP，接收分片 `SendTxs`）和 `enclave_server`（TCP/vsock，供 enclave 回连查状态）。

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

### 4.2 enclave_pool/ — Enclave pool 复执投票（§IV-C）

**架构**：master-slave 复执投票（非并行吞吐池）。master 执行一个区块并捕获 ReadContext（冷读），广播 `ReplicateExec` 给 slaves，slaves 从 ReadContext 复执并投票，凑齐 quorum `c` 后 master 把 RWSetTx 回推源分片。单节点回退（m=1,c=1）= 单 enclave 行为。

> 命名：major = pool 选举出的领导者（master/PoolExecutor）；guardian = 复执投票的副本（slave/ReplicaServer）。

| 文件 | 功能 |
|---|---|
| `enclave_pool/enclave_pool.go` | 角色常量 + `BlockTask` + hash 辅助 |
| `enclave_pool/init.go` | `Runtime`/`InitFromConfig()`（读 `enclave_pools.self` 定角色） |
| `enclave_pool/clients.go` | gRPC 客户端 `replicateExec`/`vote` |
| `enclave_pool/pool_executor.go` | master 侧 `PoolExecutor`（执行+广播+收票+回推） |
| `enclave_pool/replica_server.go` | slave 侧 `ReplicaServer`（复执+投票） |

包级入口 `enclave_pool.Submit(task)` 供 chain_server 调用（slave 进程返回 false）。

### 4.3 challenge/ — 四种 Challenge 检测（§IV-C2）

| 检测点函数 | 触发 |
|---|---|
| `OnHashMismatch` | guardian 复执 hash 与 master 不一致（Correctness） |
| `OnVoteTimeout` | δ_off 内未凑齐 c 票（Voting） |
| `WatchLiveness` | guardian 后台看门狗，τ_live 无 master 活动（Liveness） |
| `CheckStale` | guardian 复执前读取高度落后超 τ_slack（Stale） |

均为 fire-and-forget，提交到源分片 `ChallengeApi`。整体由 `challenge.enable` 门控（默认关）。链侧裁决见 §2.6。

### 4.4 readctx/ — ReadContext 捕获

`module/readctx/`：master 执行时捕获的冷读集（含可选 Merkle proof 的 `ProofSet`），广播给 guardian 复执验证。

### 4.5 protobuf 定义

| 包 | 协议 |
|---|---|
| `pb-pool`/`pb-pool-go` | tee-host↔tee-host pool 协议：`ReplicateExec`/`Vote` |
| `pb-challenge`/`pb-challenge-go` | 注册质押 + 四 challenge + 高度查询：`RegisterEnclave`/`RevealEnclave`/`FinalizeEpoch`/`SubmitChallenge`/`GetShardHeight` 等 |
| `pb-proof`/`pb-proof-go` | Merkle 证明：`ChainProofRpc`（分片侧）+ `EnclaveProofRpc`（tee-host 侧） |
| `pb-to-chain`/`pb-go` 等 | 与分片/enclave 通信的既有 proto |

> proto 生成注意：仓库 pin `grpc v1.40.0`，但 `protoc-gen-go-grpc` 生成 `SupportPackageIsVersion9`+`StaticMethod`（需 grpc≥1.64）。`pb-pool`/`pb-challenge`/`pb-proof` 的 `generate.sh` 跑 protoc 后 sed 回退到 `Version7` 并去掉 `StaticMethod`。

---

## 5. tee-enclave — TEE 内执行引擎

**入口**：`tee-enclave/main.go`（模块名 `tee-enclave`）
**论文**：§IV-B

运行在 TEE 环境中（目标阿里云 Nitro Enclave），启动时生成 Ed25519 签名密钥对，监听 50051（TCP/vsock 由 `config.yml` 的 `mode` 定）。接收 tee-host 的 `PutTx`，内部用 `enclave-evm` 执行并返回签名后的 `RWSetTx`。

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

**论文**：§IV-B。基于 go-ethereum 修改，作为 `tee-enclave` 的 EVM 库（replace 引入），不单独运行。与 sharding-evm 的关键区别：

| 改动点 | 说明 |
|---|---|
| 移除跨分片检测 | 无 `ErrCrossShardCall`/`CalculatePartition`——enclave 内全视本地执行 |
| 远程拉取状态 | `core/state/state_object.go` 的 `GetState/Code/CodeSize`、`statedb.go` 的 `GetAccount` 经 `core/request/` 向 tee-host 请求（TCP/vsock） |
| 新增 RWSet 模块 | `core/rwset/rwset.go`：`RWSet{ReadStore,WriteStore,AccountAddrs}`，执行中自动记录读写操作 |
| 新增 Request 模块 | `core/request/vsock_request.go`（vsock）+ `tcp_request.go`（TCP）拉取状态/代码/账户 |
| state_transition | `ApplyMessage` 返回值加 `*RWSetTx`，从 `GlobalRWset` 构造读写集 |
| Merkle 验证 | `core/request/verify.go`：`VERIFY_MERKLE=1` 时逐项 `trie.VerifyProof`（fail-closed） |
| 移除 OCC 锁 | enclave 不需要 `LockState` 等——这是分片端功能 |

---

## 7. GNN — 图神经网络分区

**论文**：§IV-D。两套独立的 Python 实现，输出账户→分片分配方案（离线研究产物，不接 demo 运行时路由）。

### 7.1 GNN/ — 无监督 GNN 账户分配

| 文件 | 功能 |
|---|---|
| `run_epoch_allocation.py` | epoch 管线入口：每 epoch 构图 → 带迁移损失重训 → 在下 epoch 评估（跨分片率/负载方差/迁移数），输出 `allocation_epoch*.csv`（分区图） |
| `allocation_config.yaml` | 复现基线：`seed:42`、`k:16`、`train_epochs:200`（seed 流入 torch/np/KMeans 保证确定性） |
| `baselines/unsup_cluster.py` | GNN 模型 + 损失（重构/负载平衡/熵/平滑/迁移）+ `cluster_and_report` |
| `baselines/partition_eval.py` | 评估对比策略（random/kmeans/metis/scheduler） |
| `datasets/build_address_graph.py` | 从交易构建账户交互图（带负载 `b_i` 和边计数，输出 `.pt`） |
| `docker/` | CUDA 11.6 / PyTorch 1.12.1 / PyG 2.1.0 镜像 |
| `outputs*/` | 历史分配与指标产物 |

模型：两阶段 `GCNConv` 编码器 → 软分配矩阵 `S=softmax(Z)`，把高频交互账户放同分片以降低跨分片率并保持负载均衡。

### 7.2 gnn-workload-drift/ — 100k 区块负载漂移实验

`GNN/` 的自包含复制版，扩展到 **100,000 区块**（24250000–24349999，~34.5M 交易），20 epoch × 5000 块。新增 `--eval_on_train`（每 epoch 在自身训练集评估，移除新账户回退效应）和 `--neg_ratio`。
"workload drift"：衡量账户分配随链上负载演化的收敛/漂移——跨分片率持平或上升=未收敛（漂移）；迁移数与账户数同比增长=恒定漂移。`EXPERIMENT_100K.md` 含 RTX-5090-32GB 可行性分析。入口 `./run_experiment_100k.sh`。

### 7.3 两套分配方案的关系

GNN 的 `allocation_epoch*.csv` 是**离线研究/基线产物**；demo 的链上路由用更简单的确定性规则 `Addr2Shard = int(addr[-8:],16) % ShardNum`（见 `gen_demo_assets.py`）。两者独立。

---

## 8. scripts/demo/ — 跨分片 TEE Demo

**论文**：全流程闭环。一键自验证的端到端 demo，两个版本：

- `run_cross_shard_demo.sh` — 单 enclave 版（每分片 1 个 enclave，m=1 回退）
- `run_cross_shard_demo_pool.sh` — enclave pool 版（论文 §IV-C：每分片 1 major + 1 guardian，c=2）

### 8.1 资产

| 文件 | 说明 |
|---|---|
| `Counter.sol` | 最小 Solidity 0.5.11 合约（slot0 `counter`、`increment()`/`add()`/`counter()`） |
| `build/Counter.{abi,bin,bin-runtime}` | solc 产物（bin=部署字节码，bin-runtime=预置字节码） |
| `gen_demo_assets.py` | 确定性生成 `gen/*`：暴力搜索 `last8hex%2` 落目标分片的地址，`create_address` 推导真实部署地址 |
| `gen/alloc.json` | genesis 预置：3 EOA + Counter_B（shard1，slot0=100）+ Counter_C（shard0，slot0=200） |
| `gen/txs.json` | 6 笔交易：部署 A + 3 笔 shard0→shard1（B: 100→122）+ 2 笔 shard1→shard0（C: 200→206） |
| `gen/meta.json` | 各地址与选择器，供脚本查最终状态 |
| `registry_operators.json` | 4 个 enclave operator 的 id+stake（注册质押 demo 输入） |

> 已知限制：部署合约代码只存在于部署分片，其他分片无法本地检测"跨分片调用已部署合约"。故 demo 用真实部署（Counter_A，验部署链路）+ alloc 预置（Counter_B/C，承两方向跨分片调用）。

### 8.2 流程

脚本自动编译三组件 → 设 `TeeRpcEndPoints` → 清端口/旧状态 → 按 `tee-enclave → tee-host → 分片 → supervisor` 顺序启动 → supervisor 读 `txs.json` 按 `Addr2Shard` 注入 → 轮询 `[Demo]` 日志标记验证闭环（单 enclave 8 步，pool 11 步）→ 查最终合约状态断言。

### 8.3 pool 版可选开关（环境变量，默认全关）

| 开关 | 论文 | 内容 |
|---|---|---|
| `VERIFY_MERKLE=1` | §IV-B2 | 跨分片读取 Merkle proof 认证：分片生成证明、tee-host 透传、major/guardian 逐项验证 |
| `REGISTRY=1` | §IV-C1 | 流程后跑 enclave 注册/质押/Commit-Reveal demo |
| `CHALLENGE=1` | §IV-C2 | 链侧 `EnableChallenge=1`（challenge 受理开关） |
| `OCC_TIMEOUT_DEMO=1` | §IV-B | `OccTimeoutSec=2` 稳定触发超时回滚（源分片强制回滚 + 目标分片强制解锁） |

示例：`VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool.sh`

---

## 9. Transaction data/ — 交易数据集

| 文件 | 功能 |
|---|---|
| `download.py` | 交互式下载器（`24250000to24499999` 区块的 Block/BlockTransaction 等 zip） |
| `stat_BlockTransaction.py` | 流式统计该 zip CSV 的总量（约 32.8 亿交易、~962 万 ETH 手续费） |

这是 GNN/drift 管线的上游数据源（`GNN/` 内的 7.5GB zip 即此）。demo 的 `gen/*` 资产独立由 `gen_demo_assets.py` 生成，与此无关。

---

## 10. vsock-rpc-demo — vsock 通信示例

模块名 `vsock-rpc`，入口 `main/main.go`（cobra `start`）。vsock RPC 通信的示例工程，用于早期验证 vsock 链路。详见 `BUILD_AND_RUN.md` §6。

---

## 附录 A：端到端数据流

```
1. 用户提交跨分片合约调用交易
2. 打包进区块，本地 EVM 执行
3. CALL 检测跨分片调用 (sharding-evm instructions.go) → ErrCrossShardCall
4. ApplyTransaction 标记 tx.SendTee=true，跳过本地执行
5. PBFT 共识达成，HandleinCommit 收集 teeTxs，调 SendTxsToTee()
   ──gRPC──▶ tee-host chain_server (17178)
6. tee-host：单 enclave 则直接 PutTx；pool 则 master 执行+捕获 ReadContext → 广播 guardian 复执 → 收 quorum 票
   ──TCP/vsock──▶ tee-enclave (50051)
7. enclave：构建无状态 EVM → ApplyMessage 执行
   需要状态时 ──GetState/GetCode/GetAccount──▶ tee-host enclave_server ──gRPC──▶ 对应分片
   （VERIFY_MERKLE=1 时分片返回 Merkle proof，enclave 逐项验证）
8. 执行完成 → 从 rwset.GlobalRWset 生成 RWSetTx → Ed25519 签名 → 返回 tee-host
9. tee-host ──PutRWTx──▶ 源分片 (12886) → 创建 Transaction{RWSetTx} 入池
10. RWSetTx 打包进新区块，HandleinCommit 跑 OCC 三阶段状态机：
    目标分片加锁(RelayedRW) → 源分片汇总(Locked) → CommitRw 写状态 / RevertRW 回滚解锁
    （OCC_TIMEOUT 开启时，卡死事务由 enforceOccTimeout 强制回滚+解锁）
```

## 附录 B：端口与角色一览

| 端口 | 协议 | 归属 | 用途 |
|---|---|---|---|
| `17178` | TCP | tee-host chain_server | 接收分片 SendTxs（pool 版 major：17178/17188，guardian：17179/17189） |
| `5005` | TCP/vsock | tee-host enclave_server | 供 enclave 回连查状态（pool 版 5005/5006/5015/5016） |
| `17100+` | TCP | tee-host pool_rpc | pool 内 master↔slave 通信 |
| `50051` | TCP/vsock | tee-enclave | 接收 PutTx（多实例 50051/50052/50061/50062） |
| `12886+` | TCP | sharding-blockchain rpc_server | 接收 PutRWTx/GetState/GetAccount/GetCode（+shardID） |
| `32217+` | TCP | PBFT 节点 | 节点间共识（demo 2 分片：32217/32227、32317/32327） |
| `38800` | TCP | supervisor | 监督节点 |

## 附录 C：Merle 证明要点（§IV-B2）

- **Commit-before-Prove**：`chain/stateproof.go` 的 `proveSnapshot()` 先 `Statedb.Commit(height,true,false)` 再重开 `state.New(root,db)` 取证（错误串 `"commit before prove: %w"`）。`IntermediateRoot` 不够——其节点留在原 trie 工作集，新 trie 解析不了。
- **证明响应携带 Account**：`GetCodeWithProof`/`GetAccountWithProof` 响应内嵌 `Account`（Nonce/Balance/StorageRoot/CodeHash）；`GetStateWithProof` 响应带 `StorageRootHex`+`StateRootHex` 锚定。enclave 用 `keccak(code)==code_hash` 验代码（代码不入 trie）。
- **开关**：默认关。tee-host 配置 `sharding.verify_merkle=true` 决定是否调用 `ChainProofRpc`；链侧一旦注册始终服务。

## 附录 D：OCC 超时回滚要点（§IV-B）

- **配置**：`paramsConfig.json` 的 `OccTimeoutEnabled`（默认 0 关）/`OccTimeoutSec`（默认 30）。
- **原语**（`core/txpool.go`）：`MarkOccPending/MarkOccLocked/ClearOcc` 记时间戳；`ExpiredPending/ExpiredLockedHeld` 返超时 txHash；`ForceRevert` 强制 `reverted`（**单调**，迟到的锁回复翻不了终态）。
- **接线**（`pbftInside_module.go` `enforceOccTimeout`）：每出块主节点在当轮中继前检查。源分片视图：`ExpiredPending` → `ForceRevert` → fan-out `reverted` → 唤醒依赖（级联）→ `ClearOcc`；目标分片视图：`ExpiredLockedHeld` → 强制 `UnLockState`（防锁泄漏毒化后续冲突）→ `ClearOcc`。
- **粒度**：块级。`OccTimeoutSec` 应 ≥ 数个出块间隔，否则误杀在途事务。

---

*文档日期：2026-08-28 · 基于 `cross-shard-tee-demo` 分支（commit f7966a1）*
