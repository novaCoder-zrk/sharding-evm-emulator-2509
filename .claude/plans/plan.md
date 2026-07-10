# Enclave Pool：每分片多 enclave 池

## 目标

论文设计：**每个 shard 对应一个 enclave pool，pool 内有多个 enclave**。当前实现是所有 shard 共享**单个全局 enclave**（`SendTxs` 携带的 `ShardId` 仅用于把 RWSetTx 回推源分片，从不参与 enclave 选择）。

本方案把单 enclave 替换为**每分片 enclave pool**：tee-host 按 `TxsRequest.ShardId` 把区块路由到该分片的 pool，pool 内负载均衡到多个 enclave 进程并行执行。

## 关键现状（已核实）

- 活跃路径：`shard SendBlockTxsToTee(ShardId)` -> `chain_handler.SendTxs` -> `block_pool.GlobalBlockPool.Submit` -> worker 调 `request_enclave.ExecBlock` -> dial **单 enclave** -> `PutRWTx` 回源分片。`tx_consumer` 为遗留未启用路径。
- `rwset.GlobalRWset` / `GlobalBlock` 是**包级全局**（`enclave-evm/core/rwset/rwset.go:20,103`）-> 单 enclave 进程并发执行两个 `ExecBlock` 会竞态。**这正是 pool 的价值**：N 个独立 enclave 进程 = N 倍真并行，每个进程各自独立全局态。
- **块级并行安全**：每个 `ExecBlock` 新建无状态 EVM（`evm.BuilEVM()`），enclave 不跨块持久化状态（分片是唯一真相源，OCC 负责跨块顺序）；块内顺序由"整块送同一 enclave 一次 ExecBlock"保证。不同块分到不同 enclave 并行执行是正确的。
- **状态请求与 pool 无关**：enclave 的 `GetState/GetCode/GetAccount` 经 host `enclave_server`（:5005）按 `partition.GlobalMap` 路由到对应分片，与 enclave 属于哪个 pool 无关。**此路径不改**。
- shard 侧 `TxsRequest.ShardId`（proto field 5）已携带源分片 ID，**shard 侧无需改动**。
- `ExecBlock` gRPC 客户端方法已存在（`pb-to-enclave-go/api`）。

## 设计决策（已与用户确认）

- **拓扑：每分片一个 pool**（匹配论文），非全局 pool。
- **并发模型：每 enclave = 1 个 worker goroutine**（结构上保证单 enclave 同时只跑 1 个块，无需改 enclave-evm 全局态、无需加锁）。
- pool 内 N 个 enclave -> N 倍并行；块多时排队形成背压。

## 架构变更

```
shard k ──SendTxs(ShardId=k)──▶ chain_handler ──Submit──▶ enclave_pool.GlobalPools[k]
                                                                  │
                       ┌──────────────────────────────────────────┤  (queue + 每 enclave 1 worker)
                       ▼              ▼              ▼
                   enclave_k_1     enclave_k_2  ...  (各自独立进程/端口/CID)
                       │              │
                       └──ExecBlock──►│  (负载均衡 = 共享队列，每 worker 取一个块)
                                       │
                                   PutRWTx -> 源分片 k
```

替换原来的全局 `BlockPool`：每分片 pool 自带队列 + 每 enclave 一个 worker，消除跨分片队头阻塞，且结构上保证 1-enclave-1-block。

## 文件改动

### tee-host

1. **`module/conf/conf.go`** - 新增配置结构 + 默认值 + 旧配置兼容
   - 新增 `EnclaveEndpoint`（含 `tcp_host/tcp_port/vsock_cid/vsock_port`，`mode` 复用 `EnclavePoolsConfig.Mode`）。
   - 新增 `EnclavePoolsConfig{ Mode string; Pools [][]EnclaveEndpoint; QueueSize int }`，加入 `GlobalConfig.EnclavePoolsConfig`（`mapstructure:"enclave_pools"`）。
   - `applyEnclaveDefaults`：`mode` 默认 `"tcp"`；`QueueSize` 默认 64。
   - **旧配置兼容**：若 `enclave_pools` 缺失，从旧 `enclave` 块合成 1 个 pool（所有 shard 共享该单 enclave），等价当前行为 -> 不破坏存量配置。
   - 保留旧 `enclave` 块（`server_*` 仍供 `enclave_server` 监听使用，**不改**）。

2. **`config/config.yml`** - 新增 `enclave_pools:` 段（示例 4 分片，每分片 1-2 个 enclave endpoint）。
   ```yaml
   enclave_pools:
     mode: tcp
     queue_size: 64
     pools:                          # index = shardID
       - [ {tcp_host: 127.0.0.1, tcp_port: "50051"}, {tcp_host: 127.0.0.1, tcp_port: "50052"} ]  # shard 0
       - [ {tcp_host: 127.0.0.1, tcp_port: "50053"}, {tcp_host: 127.0.0.1, tcp_port: "50054"} ]  # shard 1
       - [ {tcp_host: 127.0.0.1, tcp_port: "50055"} ]  # shard 2
       - [ {tcp_host: 127.0.0.1, tcp_port: "50056"} ]  # shard 3
       # vsock 模式则每 endpoint 填 vsock_cid + vsock_port
   ```

3. **新文件 `module/enclave_pool/enclave_pool.go`** - pool 核心实现
   - `type BlockTask struct{ BlockNumber, CsctxRoot, TxsRlp, SourceShardID }`（从 block_pool 迁来）。
   - `type EnclaveEndpoint struct{ Mode, TcpHost, TcpPort string; VsockCID, VsockPort uint32 }`。
   - `type EnclavePool struct{ shardID int; queue chan *BlockTask; stop chan struct{}; wg sync.WaitGroup }`。
   - `NewEnclavePool(shardID, endpoints []*EnclaveEndpoint, queueSize) *EnclavePool`：**每个 endpoint 启一个 worker goroutine**。
   - `Submit(task *BlockTask)`：入队（队列满则阻塞 = 背压）。
   - `worker(ep)`：`for { select{ <-stop: return; task := <-queue: process(ep, task) } }`。
   - `process(ep, task)`：`requst_enclave.ExecBlockOn(ep, task.TxsRlp)` -> 逐笔 `request_chain.PutRWTx(rwBytes, task.SourceShardID)`（沿用现 block_pool.processBlock 的回推+日志逻辑）。
   - `Stop()`：close stop、wg.Wait（worker 完成当前块后退出）。
   - `var GlobalPools []*EnclavePool`（index = shardID）。
   - `InitFromConfig(cfg *conf.EnclavePoolsConfig, shardNum int, legacyEP *conf.EnclaveConfig)`：为 shard 0..shardNum-1 建 pool；某 shard 无显式 endpoint 则复用 shard 0 的 pool（共享 enclaves，等价"只有 1 个 enclave 时全 shard 共享"）；`enclave_pools` 缺失时用 legacyEP 合成单 endpoint pool[0]。
   - `GetPool(shardID int) *EnclavePool`：越界/未初始化 -> 返回 `GlobalPools[0]`（nil 时返回 nil，Submit 记日志丢弃，不 panic）。
   - `StopAll()`：遍历 GlobalPools 调 Stop。

4. **`module/request/request_enclave/request_enclave.go`** - 暴露按 endpoint 执行入口
   - 新增 `func ExecBlockOn(ep *EnclaveEndpoint, txsRlp [][]byte) ([][]byte, error)`，或传原始参数 `(mode, host, port, cid, vport, txsRlp)`：按 mode 分发到已有的 `execBlockTcp`/`execBlockVsock`（二者已存在且接收显式参数，直接复用）。为避免 import 耦合，传原始参数。
   - 保留现有 `ExecBlock(txsRlp)`（读全局单 enclave 配置）供遗留/测试路径，不改其行为。

5. **`module/handler/chain_handler/chain_handler.go`** - 改提交目标
   - `SendTxs`：`task := &enclave_pool.BlockTask{...}`；`enclave_pool.GetPool(int(req.ShardId)).Submit(task)`（替换 `block_pool.GlobalBlockPool.Submit`）。
   - import 由 `block_pool` 换为 `enclave_pool`。
   - `GetPool` 返回 nil（未初始化）时记错误并返回 `Success:false`，避免 panic。

6. **`main/main.go`** - 移除全局 BlockPool 创建
   - 删 `block_pool.GlobalBlockPool = block_pool.NewBlockPool(2, 64)` 及其 import（enclave pool 在 start.go 初始化）。

7. **`main/cmd/start.go`** - 启动/停止 enclave pool
   - `mainStart()` 中 `initPartition()` 之后、servers Start 之前调 `initEnclavePools()`。
   - `initEnclavePools()`：`enclave_pool.InitFromConfig(conf.Config.EnclavePoolsConfig, shardNum, conf.Config.EnclaveConfig)`；shardNum 取 `conf.Config.ShardingConfig.ShardNum`；打印每分片 pool size。
   - 退出路径：`enclave_pool.StopAll()`，与 `chainServer.Stop()/enclaveServer.Stop()` 并列。

8. **删除 `module/block_pool/block_pool.go`**（被 enclave_pool 完全取代；无测试文件，仅 chain_handler/main.go 引用，均已改）。`request_chain.go:22` 注释与 `consumer.go:60` 注释中的"block_pool"字样一并更新为 enclave_pool。

### tee-enclave（无需改 pool 逻辑，仅便于拉起多实例）

9. **`main.go`** - 增加可选 flag 覆盖，便于一条命令起一个 pool 成员
   - 新增 `-listen <addr>`（覆盖 `tcp_listen`）、`-host <addr>`（覆盖 `host_tcp`）flag；未传则仍走 `-c` 配置文件。
   - 其余不动：每个实例仍是独立进程，独立 `GlobalRWset`/`GlobalKeyPair`，自带上文"1-enclave-1-block"语义。

10. **样例配置 + 启动脚本（新文件）**
    - `tee-enclave/config/config-50051.yml`、`config-50052.yml` …（或文档化用 `-listen` 覆盖）。
    - `scripts/start_enclave_pool.sh`：按 `enclave_pools` 配置起多个 tee-enclave 进程（tcp 模式各占一端口；vsock 模式各占一 CID）。

### 文档

11. **`CONFIGURATION.md`** - 新增 `enclave_pools` 段说明（per-shard endpoint 列表、mode、queue_size、旧 `enclave` 块兼容回退、多实例部署：tcp 多端口 / vsock 多 CID）。
12. **`PROJECT_DOCUMENTATION.md`** - 架构图与数据流更新为"每分片 enclave pool"，标注 1-enclave-1-block 并行模型与状态请求路径不变。

## 不改（明确排除）

- 状态请求路径：`enclave_handler` / `request_chain.GetState/GetCode/GetAccount` / `partition.GlobalMap` / host `enclave_server`（:5005）- 一个 host 状态服务供所有 enclave 共用，按 addr 路由分片，与 pool 无关。
- shard 侧 OCC / `pbftInside_module` / `SendBlockTxsToTee` - `ShardId` 已在 proto 中，无需改。
- `enclave-evm` 内部（rwset 全局态）- 不改；靠"每 enclave 1 worker"结构保证不竞态。
- 签名/密钥管理 - 每个 enclave 仍自生成 Ed25519 密钥；学术验证不验签，多 enclave 多密钥不影响。
- `tx_consumer`（遗留未启用路径）- 不动。

## 边界与安全

- `ShardId` 越界 -> `GetPool` 回退 pool 0（记一次 warn），不 panic。
- pool 配置 0 endpoint -> `InitFromConfig` 报错并使该 shard 回退 pool 0。
- enclave dial 失败 / ExecBlock 出错 -> 记日志、该块不回推（沿用现 consumer/block_pool 的"无重试"策略，符合学术验证范围）。
- 队列满 -> `Submit` 阻塞 -> 背压传到 shard 的 gRPC 调用方（可接受；`queue_size` 默认 64 可调）。
- 优雅退出：`Stop` 让 worker 跑完当前块再退。

## 验证

- `cd tee-host && go build ./...` 编译通过。
- `cd tee-enclave && go build ./...` 编译通过。
- 单机 tcp 端到端：起 2 分片 + tee-host（`enclave_pools` 配 2 shard × 2 enclave = 4 个 tee-enclave 进程，端口 50051-50054）+ 注入一笔跨分片合约调用 -> 验证 RWSetTx 正确回推、状态正确（沿用 DEVELOPMENT_PLAN Task 2.1 场景）。
- 并行性验证：向同一 shard 连续注入多块，观察该 pool 的多个 enclave worker 并发处理（日志 `[pool k worker @ep]`）。
- 回退验证：仅保留旧 `enclave:` 块、删 `enclave_pools` -> 行为等价当前单 enclave。

## 工时估算

约 6-8h：conf+config 1h、enclave_pool 核心 2h、chain_handler/main/start 接线 1h、tee-enclave flag+脚本 1h、文档 1h、编译+端到端验证 1-2h。
