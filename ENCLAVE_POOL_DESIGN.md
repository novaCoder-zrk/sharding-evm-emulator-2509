# Enclave Pool 设计：每分片复制执行 + 投票（master-slave，m 节点 / c 票提交）

> **状态**：设计稿（未实现）
> **日期**：2026-07-09
> **定位**：学术验证项目。目标为验证论文"每分片 enclave pool 内多节点复制执行 + 投票"的工作流，不追求生产级 BFT 安全。

---

## 0. 最小改动方案（推荐）

> 本节为推荐实现路径，**取代** §5.1/§5.2 中对 enclave-evm 的改动、§3.3/§8.2 的 tee-enclave 改动、§6.2 的 enclave proto 改动。凡后文出现 `RWSetBackend` / `ReplicaExec` / "扩展 RWSet" / "扩展 ExecBlockResponse" 字样，均为早期较重方案，**保留作对比，不采纳**。

**核心洞察**：enclave 与分片之间**所有状态流量**都已经过 tee-host 的 `enclave_handler`（`GetState/GetAccount/GetCode` -> `request_chain` -> 分片）。这是天然单点接缝。把 ReadContext 的**捕获**（master）与**服务**（slave）都做在这一层，即可让 **enclave-evm 与 tee-enclave 零改动**。

| 组件 | 改动量 | 说明 |
|------|--------|------|
| **enclave-evm** | **0** | 不动。`request`/`rwset`/`state_transition` 原样 |
| **tee-enclave** | **0** | 不动。master 与 slave 跑**同一个二进制、同一个既有 `ExecBlock`**，仅 `config.yml` 端口不同；`pb-to-enclave` proto 不变 |
| **tee-host** | 小（集中） | `enclave_handler` 加 sniff/serve 分支；新增 `ReadContext`/`PoolExecutor`/`ReplicaServer`/`request_pool`/`pb-pool`；`conf`/`chain_handler`/`main` 接线；删 `block_pool` |

- **master（捕获）**：`PoolExecutor` 调 `ExecBlock` 前"开 sniff"；`enclave_handler` 在把状态请求转发分片、拿到响应后，顺手把响应记入 `ReadContext`；`ExecBlock` 返回后"关 sniff"，即得该块 ReadContext。
- **slave（服务）**：`ReplicaServer` 收 `ReplicateExec(txs, ReadContext)`，把 ReadContext 挂到 `enclave_handler`，调本节点 enclave **既有 `ExecBlock(txs)`**；enclave 执行中的状态请求由 host 直接从 ReadContext 应答（**不转发分片**）；返回后算 hash、`Vote` 回 master。
- **为何正确**：enclave 对每个 (addr,key)/账户/代码**每块只冷读一次**（之后走内存 dirty），故 host 只看到那一次冷读 = **初始值**，恰是复执所需（避开 `RWSetTx.Accounts` 是终值的问题）。slave 跑与 master 完全相同的 `ExecBlock`、状态来自相同 ReadContext -> 同路径同结果 -> hash 一致。
- **代价**：master 须**串行** `ExecBlock`（否则 sniff 的 ReadContext 会串块）-> 并行度靠 m 节点副本而非 master 并发；投票 hash 须在 host 侧去掉 `Sign` 再算（各 enclave 私钥不同）。

---

## 1. 背景与目标

### 1.1 论文设计

每个 shard 对应一个 **enclave pool**，pool 内有 **m 个节点**（每节点 = 一个 tee-host + 一个 tee-enclave）。其中：

- **1 个 master tee-host**：首先执行跨分片交易，得到 RWSet。
- **m−1 个 slave tee-host**：复执同一批交易，对结果投票。
- master 收集到 **c 票**（法定人数）后，按既有流程把执行结果（RWSetTx）回推分片。

### 1.2 与上一版设计的区别

| 维度 | 上一版（并行 pool） | 本版（复制 + 投票） |
|------|---------------------|----------------------|
| 目的 | **吞吐**：多 enclave 并行执行不同块（负载均衡） | **完整性**：多 enclave 复执同一块，投票校验 RWSet 正确性 |
| 节点关系 | 对等，各执不同块 | master-slave，全执同一块 |
| m 的含义 | pool 内 enclave 数 = 并行度 | pool 内副本数 = 容错/校验副本数 |
| 数据来源 | 各 enclave 各自从分片取状态 | master 从分片取状态生成 RWSet；slave **从 master 的 RWSet 取状态**复执 |
| 提交 | 任一 enclave 出结果即回推 | master 收 c 票后才回推 |

> 结论：本版不是上一版的替代，而是**不同目标**的设计。若同时要吞吐与完整性，可后续叠加（pool 内分多组副本组并行）。

### 1.3 核心价值

防单个 enclave 产出错误 RWSet（bug 或被攻陷）：m 个独立 enclave 复执同一交易，仅当 ≥c 个结果一致才提交。c > m/2 即可保证"诚实多数"——任一错误 enclave 会被多数票否决。

---

## 2. 总体架构

```
                            ┌─────────────── shard k ───────────────┐
                            │  PBFT commit → SendBlockTxsToTee(ShardId=k) │
                            └───────────────────┬───────────────────┘
                                                │ gRPC SendTxs(ShardId=k)
                                                ▼
   ┌──────────────────────────────────────────────────────────────────────┐
   │                  shard k 的 enclave pool（m 节点）                    │
   │                                                                      │
   │   ┌────────────── master tee-host ──────────────┐                    │
   │   │  ChainServer(:17178) 收 SendTxs              │                    │
   │   │  → ExecBlock(txs) [enclave 从分片取状态]     │                    │
   │   │  → 得 masterRWSetTxList + ReadContext        │                    │
   │   │  → 广播 ReplicateExec(txs, ReadContext) ─────┼──────┐            │
   │   │  ← 收集 Vote(slaveHash) ◄────────────────────┼──────┼──┐         │
   │   │  ≥ c 票一致 → PutRWTx(masterRWSetTxList, k)  │      │  │         │
   │   └───────────────┬──────────────────────────────┘      │  │         │
   │                   │ vsock/tcp                            │  │         │
   │                   ▼                                      │  │         │
   │            master tee-enclave                            │  │         │
   │   (既有 ExecBlock；host 转发状态时 sniff 出 ReadContext)   │  │         │
   │                                                          │  │         │
   │   ┌────────────── slave tee-host 1 ──────────┐  ◄────────┘  │         │
   │   │  收 ReplicateExec → 既有 ExecBlock(txs)  │             │         │
   │   │  [host 从 ReadContext 应答，enclave 不感知]│             │         │
   │   │  → 得 slaveRWSetTxList → 算 hash          │ ──Vote────► │         │
   │   └───────────────┬──────────────────────────┘             │         │
   │                   │ vsock/tcp                                │         │
   │                   ▼                                          │         │
   │            slave tee-enclave 1 (既有 ExecBlock)               │         │
   │                                                              │         │
   │   ┌────────────── slave tee-host 2 ──────────┐  ◄───────────┘         │
   │   │  ... 同上 ...                              │ ──Vote──────────────► │
   │   └───────────────────────────────────────────┘                       │
   └──────────────────────────────────────────────────────────────────────┘
                                                │
                                                ▼  PutRWTx（既有流程不变）
                                         shard k OCC 状态机
```

**关键不变量**：状态请求路径（enclave → host enclave_server :5005 → 按 partition map 路由分片）**仅在 master 发生**；slave 的 enclave 不访问分片，其所需状态全部来自 master 广播的 ReadContext。

---

## 3. 角色与职责

### 3.1 master tee-host（每 pool 1 个）
1. ChainServer（:17178）收 shard 的 `SendTxs(ShardId)`（既有，不改）。
2. 调用自己的 tee-enclave `ExecBlock(txs)`（既有 RPC，**不改**）；ReadContext 由 tee-host 在转发状态请求时 sniff 得到。
3. 广播 `ReplicateExec(blockID, txs, ReadContext)` 给 m−1 个 slave tee-host（**新 RPC**）。
4. 收集 slave 的 `Vote(blockID, slaveHash)`（**新 RPC**）；与自身 hash 比对，计一致票数。
5. 一致票数（含 master 自身 =1）≥ c → `PutRWTx(masterRWSetTxList, ShardId)` 回推分片（既有，不改）。
6. 超时或分歧过多 → 中止（记日志，不回推；学术验证范围不重试）。

### 3.2 slave tee-host（每 pool m−1 个）
1. 监听 master 的 `ReplicateExec`（**新 gRPC 服务**）。
2. 把 ReadContext 挂到本节点 `enclave_handler`，调 tee-enclave **既有 `ExecBlock(txs)`**（不改）。
3. enclave 执行中的状态请求由 host 直接从 ReadContext 应答（不转发分片），产出 slaveRWSetTxList。
4. 算 slaveRWSetTxList 的 hash，`Vote(blockID, hash)` 回 master（**新 RPC**）。

### 3.3 tee-enclave -- 零改动（见 §0）
- master 与 slave 都跑**既有 `ExecBlock`**，是同一个二进制（仅 `config.yml` 监听端口/host 不同）。无 `ReplicaExec`、无 `RWSetBackend`、无 proto 改动。
- ReadContext 的产出（master）与消费（slave）都在 tee-host 的 `enclave_handler` 层完成，enclave 完全不感知自己是 master 还是 slave。
- 每个 enclave 仍是独立进程，独立 `GlobalRWset`/`GlobalKeyPair`（既有，不改）。

---

## 4. 端到端数据流

```
1. shard k PBFT commit，收集 CSCTxs → SendBlockTxsToTee(ShardId=k)（既有）
        │
2. master ChainServer.SendTxs → 提交任务到 master 的 PoolExecutor（既有提交点，内部改为同步执行+投票）
        │
3. master → master_enclave.ExecBlock(txs)
        │   enclave 顺序执行整块（持久 StateDB，块内依赖 Deps 已有）
        │   执行中：GetState/GetStateAccount/GetCode 走 VsockBackend→host→分片（既有）
        │   ★ tee-host 在转发这些请求时顺手 sniff 响应，记入 ReadContext（host 侧，enclave 无感）
        │   产出：masterRWSetTxList（含 Deps/BlockID/签名）+ ReadContext
        │
4. master 算 H_m = hash(canonicalJSON(masterRWSetTxList))
        │
5. master 并发广播 ReplicateExec(blockID, txs, ReadContext) → m−1 slaves
        │
6. 每个 slave tee-host：
        │   → 把 ReadContext 挂到本节点 enclave_handler
        │   → 调 slave_enclave 既有 ExecBlock(txs)（enclave 无感，正常发状态请求）
        │     · host 直接从 ReadContext 应答（不转发分片）；缺失键 = 分歧（返回空值）
        │     · 复用 ExecBlock 顺序执行（持久 StateDB，块内依赖同 master）
        │     · 产出 slaveRWSetTxList
        │   → H_s = hash(canonicalJSON(slaveRWSetTxList)，去掉 Sign)
        │   → Vote(blockID, H_s) → master

7. master 收 Vote：H_s == H_m 计为一致票（master 自身 1 票）
        │
8. 一致票数 ≥ c → PutRWTx(masterRWSetTxList, k)（既有回推，分片 OCC 不变）
        │
9. 否则超时/分歧 → 中止，记日志
```

---

## 5. 关键设计点

### 5.1 slave"从 RWSet 执行"：把 ReadContext 捕获/服务放在 tee-host 层（最小改动）

关键洞察：enclave 与分片之间**所有状态流量**都已经过 tee-host 的 `enclave_handler`（`GetState/GetAccount/GetCode` → `request_chain` → 分片）。这是天然单点接缝。把 ReadContext 的**捕获**（master）与**服务**（slave）都做在这一层，即可让 **enclave-evm 与 tee-enclave 零改动**（见 §0）。

- **master（捕获）**：`enclave_handler` 在把状态请求转发给分片、拿到响应后，顺手把响应记入 block 级 `ReadContext`。`PoolExecutor` 在调 `ExecBlock` 前"开 sniff"、返回后"关 sniff"，即得该块 ReadContext。
- **slave（服务）**：`enclave_handler` 收到状态请求时**不转发分片**，直接从收到的 `ReadContext` 取值返回。`ReplicaServer` 在调 `ExecBlock` 前"挂上 ReadContext"、返回后"摘下"。
- **slave enclave**：跑**既有 `ExecBlock`**，毫无感知——状态请求照常发往 host，只是 host 从 ReadContext 而非分片应答。master 与 slave 跑**同一个 tee-enclave 二进制**，仅配置不同。

### 5.2 为什么 host 侧 sniff 能拿到正确的"初始值"（无需扩展 RWSet）

复执要求 slave 看到与 master 相同的**初始冷读值**。经核实（`enclave-evm/core/state_transition.go:481-490`、`core/request/request.go`）：

| 数据 | enclave 内是否记录 | host sniff 能否拿到初始值 |
|------|---------------------|---------------------------|
| 状态读 (addr,key)→value | `ReadStore`（冷读初始值） | 是：host 代理 `GetState` 时拿到响应 = 初始冷读值 |
| 账户 (nonce/balance/codeHash) | `RWSetTx.Accounts` 是**终值**（dirty） | 是：host 代理 `GetAccount` 拿到的是**首次冷读响应 = 初始值**（后续访问命中 enclave 内 StateDB，不再过 host） |
| 合约代码 | 不记录 | 是：host 代理 `GetCode` 时拿到响应 |

要点：enclave 对每个 (addr,key)/账户/代码**每块只冷读一次**，之后走内存 dirty。因此 host 只看到那一次冷读 = **初始值**。**sniff 天然捕获初始值**，避开了 `RWSetTx.Accounts` 是终值的问题——无需改 enclave-evm 去额外捕获。

`ReadContext` 定义（tee-host 侧，block 级）：
```go
type ReadContext struct {
    StateReads   map[string]string      // "addr:key" -> valueHex（冷读初始值）
    AccountReads map[string]AccountData // addr -> {Nonce,Balance,CodeHash,Root}（冷读初始值）
    CodeReads    map[string][]byte      // addr -> code（冷读）
}
```

正确性：slave 跑与 master 完全相同的 `ExecBlock`（同 txs、同序、同 EVM 配置），状态来自 ReadContext = master 的初始冷读值 → 执行路径一致 → 产出相同的 ReadSet/WriteSet/Accounts/Deps/BlockID → hash 一致。块内 dirty 传播由各自 enclave 的持久 StateDB 同样完成（既有机制，不改）。

### 5.3 块内依赖（Deps）的复执一致性

master 的 `ExecBlock` 用持久 StateDB，tx2 可见 tx1 的 dirty 写（`RecordReadDep` 记 Deps）。slave 复执同样用持久 StateDB + 相同顺序，冷读从 ReadContext 取、dirty 读从自身 StateDB 取 → dirty 传播路径与 master 完全一致 → Deps 一致 → WriteSet 一致。**这是复执可比性的基础**，既有块内依赖机制无需改动。

### 5.4 投票语义与法定人数 c

- **投票内容**：slave 发 `H_s = hash(canonicalJSON(slaveRWSetTxList))`；master 与自身 `H_m` 比对，`H_s == H_m` 计一致。master 不轻信 slave 的"agree"标签，**以 hash 自校验**。
- **计数**：一致票数 = master 自身（1）+ 一致的 slave 数。达 **c** 票即提交。
- **法定人数 c**：可配置。默认 `m=3, c=2`（诚实多数，否决任一错误 enclave）。更强 BFT 可取 `c = floor(2m/3)+1`（容忍 `f=m-c < m/3` 拜占错误）。文档给出两种语义，默认前者。
- **hash 规范**：canonical JSON（key 排序）后 sha256，覆盖 `ReadSet/WriteSet/Accounts/Deps/BlockID/TxIdx/TxHash`（不含 `Sign`，因各 enclave 私钥不同）。

### 5.5 master 选择

- **静态配置**（默认）：每 pool 配置中显式指定 master 节点 ID/endpoint，其余为 slave。学术验证足够。
- 动态选举（Raft/view-change）：超出范围，列为未来工作。

### 5.6 确定性保证

EVM 执行须跨 enclave 确定一致：
- 相同 txs、相同顺序、相同初始状态（ReadContext）、相同 EVM 配置（gaspool=10M、price=1、NoBaseFee 等，`handler.go:74-76`）→ slave 必须复用完全一致的 `BuilEVM` 参数。
- **非确定性源**（`BLOCKHASH`/`RANDOM`/外部 oracle）：若 CSCTx 触达，slave 与 master 可能读不同值 → hash 不一致 → 投票分歧。文档标注此为已知限制；学术验证用例避开或由 master 把这些值一并纳入 ReadContext（未来增强）。
- `GetStateNoRecord`（`request.go:85`，dirty origin 用）：slave 的 host 对 `GetStateNoRecord`（同一 backend→host 路径）同样从 ReadContext 应答；origin 值已在 ReadContext（master 冷读过），缺失返回 `Hash{}` 可能导致分歧——列为边界情形。

### 5.7 失败 / 超时处理

- slave 复执失败（dial 自身 enclave 失败、缺失 key、EVM revert）→ 不投票或投"abstain"。
- master 超时未收齐 c 票 → **中止**：记日志、不回推分片（该块 CSCTx 本轮不提交，由分片侧 txpool 超时/人工排查处理）。
- 分歧票 ≥ `m−c+1`（不可能达 c）→ 提前中止。
- 重试 / 死信：学术验证排除，列为未来。

---

## 6. 协议与 RPC 新增

### 6.1 tee-host ↔ tee-host（pool 内 master↔slave，新 gRPC 服务）

新 proto 包 `pb-pool-go`（或复用 pb-go 扩展）：

```proto
service PoolRpc {
  // master → slave：广播待复执的块
  rpc ReplicateExec(ReplicateExecRequest) returns (ReplicateExecAck);
  // slave → master：投票
  rpc Vote(VoteRequest) returns (VoteAck);
}

message ReplicateExecRequest {
  string block_id      = 1;   // = masterRWSetTxList 的 BlockID
  repeated bytes txs_rlp = 2;
  bytes read_context   = 3;   // 序列化的 ReadContext（state+account+code 冷读）
  string master_hash   = 4;   // H_m，供 slave 自检/日志（权威比对仍在 master）
  int64  source_shard_id = 5; // 透传，仅日志用
}
message ReplicateExecAck { bool accepted = 1; }

message VoteRequest {
  string block_id   = 1;
  string slave_hash = 2;   // H_s
  bool   ok         = 3;   // 复执是否成功（false=abstain）
}
message VoteAck { bool received = 1; }
```

### 6.2 tee-host → tee-enclave -- 无需新增（见 §0）

**不改 enclave proto，不新增 enclave RPC。** master 与 slave 都调既有 `ExecBlock`：
- master：`ExecBlock(txs)` → `RWSetTxList`（既有）；ReadContext 由 host 侧 sniff 得到，不经 enclave 返回。
- slave：`ExecBlock(txs)` → `RWSetTxList`（既有）；状态由 host 从 ReadContext 应答。

`pb-to-enclave`（`ExecBlockRequest/ExecBlockResponse`）保持原样。

### 6.3 序列化

`ReadContext` 用 JSON（与现有 RWSetTx 一致；`AccountData`/`State` 复用 `tee-host/module/types`）。code 为 `[]byte`，JSON 中 base64。消息体可能较大（含全块冷读 + 代码），gRPC 已设 100MB 上限（`tee-enclave/server/vsockserver.go:69`），tee-host 侧 `max_recv_msg_size` 需同步调大。

---

## 7. 配置结构

`tee-host/config/config.yml` 新增 `enclave_pools`（每分片一个 pool，列出 m 个节点，标 master，给 c）：

```yaml
enclave_pools:
  mode: tcp                # pool 内 host 间通信：tcp | vsock
  quorum: 2                # c：法定人数（含 master）
  timeout_sec: 5           # master 等票超时
  pools:                   # index = shardID
    -                      # shard 0 pool（m=3）
      - role: master
        pool_rpc: "127.0.0.1:17100"   # 本节点收 ReplicateExec/Vote 的 gRPC 端口
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50051" }  # 本节点 enclave
      - role: slave
        pool_rpc: "127.0.0.1:17101"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50052" }
      - role: slave
        pool_rpc: "127.0.0.1:17102"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50053" }
    -                      # shard 1 pool ...
      - { role: master, pool_rpc: "127.0.0.1:17110", enclave: { tcp_host: 127.0.0.1, tcp_port: "50061" } }
      - { role: slave,  pool_rpc: "127.0.0.1:17111", enclave: { tcp_host: 127.0.0.1, tcp_port: "50062" } }
```

- 旧 `enclave:` 块保留：`server_*` 仍供 host enclave_server（master 侧状态请求服务）监听。
- **单节点回退**：若 `enclave_pools` 缺失，退化为 m=1,c=1（仅 master，无 slave、不投票）= 当前单 enclave 行为，不破坏存量配置。

slave tee-host 需独立进程/配置：监听自身 `pool_rpc` 与自身 enclave 端口（参考既有 tee-enclave `-listen`/`-host` flag 思路，每 slave 一份配置）。

---

## 8. 文件改动清单

### 8.1 enclave-evm -- 零改动（见 §0）

无需改动。ReadContext 的捕获与服务全部上移到 tee-host 的 `enclave_handler` 层，enclave-evm 的 `request`/`rwset`/`state_transition` 保持原样。（早期方案曾在 `rwset.go`/`request.go` 加 ReadContext 捕获 + 新增 `RWSetBackend`，**不采纳**。）

### 8.2 tee-enclave -- 零改动（见 §0）

无需改动。master 与 slave 都跑既有 `ExecBlock`，是同一个二进制（仅 `config.yml` 监听端口/host 不同）。`pb-to-enclave` proto 保持不变。slave 不感知自己是副本：它的状态请求照常发往 host，由 host 从 ReadContext 应答。（早期方案曾加 `ReplicaExec` handler 与 `ExecBlockResponse.read_context`，**不采纳**。）

### 8.3 tee-host（全部改动集中于此）

| 文件 | 改动 |
|------|------|
| `module/handler/enclave_handler/enclave_handler.go` | **核心、改动最小处**：加一个 `ReadContext` 字段（master=捕获、slave=服务）。master 模式：`GetState/GetAccount/GetCode` 转发分片后顺手把响应记入 ReadContext；slave 模式：直接从 ReadContext 取值返回（不转发分片）。每方法一个 if 分支 |
| `module/readctx/readctx.go`（新） | `ReadContext` 结构（StateReads/AccountReads/CodeReads）+ JSON 序列化 + Get/Serve 辅助方法 |
| `module/enclave_pool/pool_executor.go`（新） | master 侧 `PoolExecutor`：开 sniff → 调本节点 enclave 既有 `ExecBlock(txs)` → 关 sniff 得 ReadContext → 广播 ReplicateExec → 收 Vote → 比对 hash → 达 c 票 `PutRWTx`；超时/分歧中止 |
| `module/enclave_pool/replica_server.go`（新） | slave 侧 gRPC 服务：收 `ReplicateExec` → 挂 ReadContext 到 `enclave_handler` → 调本节点 enclave 既有 `ExecBlock(txs)` → 摘 ReadContext → 算 hash → `Vote` 回 master |
| `module/request/request_pool/`（新） | master→slave `ReplicateExec`、slave→master `Vote` 的 gRPC 客户端 |
| `module/conf/conf.go` | 新增 `EnclavePoolsConfig`（mode/quorum/timeout/pools[][]PoolNode{Role,PoolRpc,Enclave}）+ 默认值 + 单节点回退 |
| `config/config.yml` | 新增 `enclave_pools` 段（示例） |
| `module/handler/chain_handler/chain_handler.go` | `SendTxs` 不再提交到全局 BlockPool，改为提交到 `enclave_pool.GetExecutor(ShardId).Submit(task)` |
| `main/main.go` / `main/cmd/start.go` | 移除全局 `BlockPool`；按本节点角色（master/slave）启 `PoolExecutor` 或 `ReplicaServer`；shutdown 时停止 |
| `module/block_pool/block_pool.go` | 删除（被 enclave_pool 取代） |
| proto（新 `pb-pool`） | host<->host 的 `ReplicateExec`/`Vote` 消息与服务；重新生成 `pb-pool-go`。**enclave 侧 proto 不动** |

> 注：master 与 slave 调本节点 enclave 都用**既有 `request_enclave.ExecBlock`**，无需新增 `ExecBlockWithCtx`/`ReplicaExec` 客户端函数。

### 8.4 文档

| 文件 | 改动 |
|------|------|
| `CONFIGURATION.md` | `enclave_pools` 配置说明 + 多节点部署（tcp 多端口 / vsock 多 CID）+ m/c 语义 |
| `PROJECT_DOCUMENTATION.md` | 架构图/数据流更新为"每分片 master-slave 复执 + 投票" |

---

## 9. 不改（明确排除）

- **状态请求路径**：`enclave_handler` / `request_chain.GetState/GetCode/GetAccount` / `partition.GlobalMap` / host `enclave_server:5005` —— 仅 master 用，既有逻辑不动。
- **shard 侧**：OCC 状态机 / `pbftInside_module` / `SendBlockTxsToTee` / `TxsRequest.ShardId` —— 既有，不改。回推仍走 `PutRWTx`。
- **RWSetTx 结构与签名**：master 的签名 RWSetTx 仍是回推分片的载荷；slave 的 RWSetTx 仅用于算 hash 比对，不回推、不需分片验签。
- **块内依赖 Deps / BlockID 机制**：既有，复执复用。
- **`tx_consumer`**：遗留未启用路径，不动。
- 重试/死信/动态选主/远程认证：学术验证排除。

---

## 10. 边界与安全

- `ShardId` 越界 → 回退 pool 0（warn）。
- pool 配置 0 节点 → 启动报错。
- slave 缺失 key（ReadContext 未覆盖）→ 返回空值，可能导致 hash 分歧 → 该 slave 投 abstain/分歧，不计入 c。
- master 收到 slave hash 与自身不符 → 不计票；分歧数达 `m−c+1` 提前中止。
- 超时 → 中止，不回推（块本轮不提交）。
- 消息体大（ReadContext 含代码）→ gRPC msg size 上限调大；可后续按需分片传输。
- 投票防女巫：slave 身份不强制认证（学术验证）；未来可加 enclave 远程认证 + 签名投票。

---

## 11. 验证计划

1. `cd enclave-evm && go build ./...` / `tee-enclave` / `tee-host` 编译通过。
2. **单节点回退**：删 `enclave_pools`，仅 master，行为等价当前单 enclave。
3. **m=3,c=2 端到端**（tcp）：1 分片 + 1 master + 2 slave（3 个 tee-enclave 进程，端口 50051-50053）+ 注入跨分片合约调用 → 验证 master 收 2 票一致后回推、状态正确。
4. **分歧检测**：人为让某 slave enclave 读到错误状态（篡改 ReadContext 或注入故障）→ 验证其 hash 与 master 不符、不计票；剩余 2 票一致仍可提交（c=2 容错 1）。
5. **超时中止**：杀掉 ≥2 个 slave → master 超时不回推。
6. **复执确定性**：多轮正常交易，slave hash 应稳定等于 master hash。

---

## 12. 工时估算（最小改动方案）

| 部分 | 估算 |
|------|------|
| enclave-evm | **0**（零改动） |
| tee-enclave | **0**（零改动；master/slave 同二进制） |
| tee-host：`enclave_handler` sniff/serve 分支 + `ReadContext` | 1.5-2h |
| tee-host：`PoolExecutor` + `ReplicaServer` + `request_pool` + `pb-pool` | 3-4h |
| tee-host：`conf` + `chain_handler` + `main/start` 接线 + 删 `block_pool` | 1-1.5h |
| proto 生成（仅 `pb-pool`）+ 消息 size 调整 | 0.5-1h |
| 文档 + 编译 + 端到端验证（m=3,c=2） | 2-3h |
| **合计** | **8-12h** |

---

## 13. 待确认 / 可配置项

| 项 | 默认 | 说明 |
|----|------|------|
| m（pool 节点数） | 3 | 每分片副本数 |
| c（法定人数） | 2 | 含 master；c>m/2 诚实多数；强 BFT 取 ⌈2m/3⌉+1 |
| master 选择 | 静态配置 | 动态选举为未来工作 |
| 投票载荷 | RWSetTxList canonical-hash | 亦可发全量 RWSet 供 slave 本地比对（更费带宽） |
| 缺失 key 行为 | 返回空值（→ 分歧） | 或 slave 回退查分片（破坏"纯从 RWSet"语义，不推荐） |
| 超时 | 5s | 可配置 |
| 非确定性源（BLOCKHASH/RANDOM） | 未处理 | 避开用例，或未来纳入 ReadContext |
