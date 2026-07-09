# Symphony — Sharding Blockchain with TEE-Based Cross-Shard Execution

> **定位**：学术验证项目。目标为验证论文设计的核心工作流（跨分片检测 → TEE 执行 → RWSet → OCC 校验），不追求生产级安全。
> **排除**：Challenge-Response 欺诈证明、质押机制、Merkle 证明、远程认证、签名验证

## 项目概述

Symphony 是一个支持 EVM 智能合约的**分片区块链仿真系统**。其核心创新在于：当跨分片智能合约调用发生时，将交易发送到 **TEE  enclave** 中执行（使用无状态 EVM），enclave 从各分片按需请求状态，执行完成后生成读写集（RWSet），由各分片通过 **OCC（乐观并发控制）** 进行校验和提交。

项目按论文设计分为五个核心模块：
- **sharding-blockchain**：分片区块链仿真器（PBFT 共识）
- **sharding-evm**：修改版 go-ethereum，可检测跨分片合约调用
- **tee-host**：TEE 宿主机代理，负责分片与 enclave 之间的消息转发
- **tee-enclave**：TEE 飞地内运行的程序，接收交易并用无状态 EVM 执行
- **enclave-evm**：修改版 go-ethereum，无状态 EVM，通过 vsock 向宿主机请求状态

---

## 一、模块架构与功能说明

### 1.1 sharding-blockchain — 分片区块链仿真器

**入口**: `sharding-blockchain/main.go`

主要配置参数（`sharding-blockchain/params/global_config.go`）：
- `ShardNum`: 分片数量（默认 4）
- `NodesInShard`: 每个分片的节点数（默认 4）
- `ConsensusMethod`: 共识方法（Relay / Broker / CLPA / CLPA_Broker）
- `Block_Interval`: 出块间隔

#### 1.1.1 build/ — 节点构建与启动

| 文件 | 功能 |
|------|------|
| `build/build.go` | 核心启动逻辑：`BuildSupervisor()` 启动监控节点，`BuildNewPbftNode()` 启动普通 PBFT 节点 |
| `build/io_file_helper.go` | IP 表读取、批处理脚本生成 |
| `build/tool.go` | 辅助工具函数 |

#### 1.1.2 chain/ — 区块链核心数据结构

| 文件 | 功能 |
|------|------|
| `chain/blockchain.go` | **核心文件**：定义 `BlockChain` 结构体，包含区块生成、交易执行、状态管理、OCC 锁机制 |

关键函数：
- `GenerateBlock()` (line 93)：从 txpool 打包交易，执行交易，生成新区块
- `ApplyTransaction()` (line 291)：逐笔执行交易。对于普通转账直接修改余额；对于合约调用，使用 EVM 执行。**此处是跨分片检测的关键位置**——当 `msgResult.Err == vm.ErrCrossShardCall` 时，标记 `tx.SendTee = true`，不本地执行
- `LockState()` (line 441)：OCC 乐观锁——检查当前状态值是否与预期一致，一致则加锁
- `UnLockState()` (line 459)：释放状态锁
- `WriteState()` (line 466)：写入新状态值
- `WriteAccount()` (line 474)：更新账户 nonce 和余额
- `NewBlockChain()` (line 178)：初始化区块链，构建 StateDB 和 EVM 实例
- `Get_PartitionMap()` (line 78)：查询账户所在分片

```go
// 跨分片检测的核心流程 (blockchain.go ApplyTransaction)
if msgResult.Err == vm.ErrCrossShardCall || err != nil {
    if msgResult.Err == vm.ErrCrossShardCall {
        // 标记为需要发送到 TEE 执行
        t.SendTee = true
    }
    bc.Statedb.RevertToSnapshot(snapshot) // 回滚本地状态
    continue  // 跳过本地执行
}
```

#### 1.1.3 core/ — 核心数据类型

| 文件 | 功能 |
|------|------|
| `core/transaction.go` | **交易定义**：包含跨分片、TEE、OCC 所需的所有字段 |
| `core/block.go` | 区块头和区块定义 |
| `core/account.go` | 账户和账户状态定义 |
| `core/txpool.go` | 交易池，支持普通交易队列和跨分片中继池，含 OCC 状态追踪 |
| `core/execution.go` | EVM 执行环境和执行结果定义 |

Transaction 结构体关键字段：
```go
type Transaction struct {
    // ... 基础字段 ...
    SendTee      bool              // 是否需要发送到 TEE 执行
    RWSetTx      *tee_types.RWSetTx // TEE 执行返回的读写集
    // OCC 状态机字段：
    RelayedRW    bool   // 是否首次中继到目标分片（用于加锁）
    Locked       bool   // 状态是否已锁定
    CommitRw     bool   // 是否可以提交
    RevertRW     bool   // 是否需要回滚
    LockResult   string // 锁定结果 "locked" | "failed"
    RWSendShard  uint64 // RWSetTx 发送方分片
    RWRecvShard  uint64 // RWSetTx 接收方分片
}
```

交易池 OCC 状态管理：
```go
type TxPool struct {
    TxQueue     []*Transaction              // 普通交易队列
    RelayPool   map[uint64][]*Transaction   // 跨分片中继池
    Locked      map[string]map[uint64]bool  // Locked[txhash][shardid] = true/false
    CrossStatus map[string]string           // "waiting" | "commited" | "reverted"
}
```

- `TryCommit()` (line 181)：收集各分片的锁定结果，全部成功则返回 "commited"，任一失败则返回 "reverted"

#### 1.1.4 consensus_shard/pbft_all/ — PBFT 共识模块

| 文件 | 功能 |
|------|------|
| `pbft.go` | PBFT 共识节点主结构，包含三阶段共识流程 |
| `pbftInside_module.go` | **跨分片交易处理的核心文件**：`RawRelayPbftExtraHandleMod.HandleinCommit()` |

`HandleinCommit()` (line 59-307) 是共识提交阶段的核心逻辑，包含完整的 OCC 状态机：

**中继分类** (lines 77-107)：
- `relay1Txs`：从本分片发送到其他分片的交易（outgoing）
- `relay2Txs`：从其他分片接收到本分片的交易（incoming）
- `interShardTxs`：本分片内部交易
- `teeTxs`：需要发送到 TEE 执行的跨分片合约调用

**OCC 状态机** (lines 109-242) — 针对 `tx.RWSetTx != nil` 的交易：

```
                    ┌─────────────┐
                    │   default   │  (新收到的 RWSetTx)
                    │ RelayedRW=T │
                    └──────┬──────┘
                           │ 发送到各目标分片加锁
                           ▼
                    ┌─────────────┐
                    │  RelayedRW  │  (目标分片加锁)
                    │  Locked=T   │
                    └──────┬──────┘
                           │ 锁定结果发回源分片
                           ▼
                    ┌─────────────┐
                    │   Locked    │  (源分片汇总结果)
                    │ CommitRw=T  │  或 RevertRW=T
                    └──────┬──────┘
                           │
              ┌────────────┼────────────┐
              ▼            ▼            ▼
       ┌──────────┐ ┌──────────┐ ┌──────────┐
       │ CommitRw │ │ RevertRW │ │ (继续等) │
       │ 写入状态 │ │ 回滚解锁 │ │  waiting │
       └──────────┘ └──────────┘ └──────────┘
```

- `SendTxsToTee(teeTxs)` (line 251)：将标记的跨分片合约交易发送到 tee-host

其他文件：
| 文件 | 功能 |
|------|------|
| `pbftOutside_module.go` | PBFT 网络消息接收与分发 |
| `pbftInside_moduleCLPA.go` / `pbftInside_modCLPABroker.go` | CLPA 重分片共识 |
| `pbftMod_interface.go` | 共识模块接口定义 |
| `messageHandle.go` | TCP 消息接收循环 |
| `accountTransfermod_Broker.go` | Broker 方法的账户迁移（大部分已注释） |
| `view_change.go` | PBFT 视图切换 |
| `toolFuncs.go` | 辅助函数 |

#### 1.1.5 rpc_handler/ — 分片对外 RPC 服务

| 文件 | 功能 |
|------|------|
| `rpc_handler/handler.go` | 处理来自 tee-host 的 gRPC 请求 |

- `PutRWTx()` (line 75)：接收 TEE 执行完成的 RWSetTx，封装为 `core.Transaction` 并加入交易池
- `GetState()` (line 109)：返回指定地址和 key 的状态值
- `GetCode()` (line 123)：返回合约代码
- `GetAccount()` (line 135)：返回账户信息（balance, nonce, codeHash）

#### 1.1.6 rpcmodule/ — 向 TEE 发送请求的客户端

| 文件 | 功能 |
|------|------|
| `rpcmodule/rpc_request.go` | `SendTxsToTee()`: 将交易 RLP 编码后通过 gRPC 发送到 tee-host |

#### 1.1.7 rpc_server/ — 分片 gRPC 服务器

| 文件 | 功能 |
|------|------|
| `rpc_server/rpcserver.go` | 监听 TCP 12886 端口，提供状态查询和 RWSetTx 接收服务 |

#### 1.1.8 statedb/ — 状态数据库初始化

| 文件 | 功能 |
|------|------|
| `statedb/statedatabase.go` | `MakePreState()`: 从 genesis alloc 初始化 StateDB |
| `statedb/statedatabase.go` | `MakeLevelDBPreState()`: 使用 LevelDB 持久化存储 |

#### 1.1.9 message/ — 消息类型定义

| 文件 | 功能 |
|------|------|
| `message/message.go` | PBFT 共识消息类型（PrePrepare, Prepare, Commit）和中继消息类型 |
| `message/message_relay.go` | 跨分片交易中继消息 |
| `message/message_broker.go` | Broker 方法的跨分片消息 |
| `message/message_CLPA.go` | CLPA 重分片消息 |

#### 1.1.10 其他模块

| 文件/目录 | 功能 |
|------|------|
| `networks/p2pNetwork.go` | P2P 网络层，TCP 连接管理、消息收发 |
| `storage/storage.go` | BoltDB 区块持久化存储 |
| `supervisor/supervisor.go` | 监控节点，负责交易注入和指标收集 |
| `supervisor/measure/` | 指标测量（TPS、跨分片交易率、确认延迟等） |
| `supervisor/committee/` | 委员会重配置 |
| `shard/nodes.go` | 节点身份定义 |
| `shard/vrf/` | VRF 随机分片分配 |
| `partition/` | CLPA 图划分算法 |
| `params/` | 全局配置管理 |
| `utils/` | 地址转换等工具函数 |

---

### 1.2 sharding-evm — 支持分片的 EVM

基于 go-ethereum 修改，关键改动：

#### 1.2.1 跨分片合约调用检测

**文件**: `sharding-evm/core/vm/instructions.go` (line 767-775)

在 EVM 的 CALL 操作码中，增加了分片检查：
```go
fromShard := interpreter.evm.CalculatePartition(scope.Contract.Caller())
toShard := interpreter.evm.CalculatePartition(toAddr)
if fromShard != toShard {
    return nil, ErrCrossShardCall  // 拒绝跨分片合约调用
}
```

**文件**: `sharding-evm/core/vm/evm.go` (lines 130-177)

EVM 结构体增加了分区映射和分片数量：
```go
type EVM struct {
    // ...
    PartitionMap map[string]uint64  // 地址 -> 分片ID
    ShardNum     int                // 分片总数
}

func (evm *EVM) CalculatePartition(key string) uint64 {
    // 先查 PartitionMap，没有则用地址哈希计算
}
```

#### 1.2.2 状态锁定支持

**文件**: `sharding-evm/core/vm/interface.go` (lines 104-109)

StateDB 接口增加了锁相关方法：
```go
ReleaseAllTxLocks(txHash common.Hash)
UnlockState(addr common.Address, key common.Hash, txHash common.Hash)
LockState(addr common.Address, key common.Hash, txHash common.Hash) bool
```

**文件**: `sharding-evm/core/state/statedb.go`

增加了 `StateLock` 结构和 `stateLockTable sync.Map`，实现了状态级的互斥锁。

#### 1.2.3 跨分片错误定义

**文件**: `sharding-evm/core/vm/errors.go` (line 46)
```go
ErrCrossShardCall = errors.New("cross shard call")
```

---

### 1.3 tee-host — TEE 宿主机代理

**入口**: `tee-host/main/main.go`

tee-host 同时运行两个 gRPC 服务器：
1. **Chain Server** (TCP 17178)：接收分片发来的待执行交易
2. **Enclave Server** (vsock CID 4, port 5005 或 TCP port 50051)：接收 enclave 的状态请求，转发到对应分片。**当前仅支持 vsock，需增加 TCP 模式支持（通过配置文件切换）**

#### 1.3.1 模块结构

| 文件 | 功能 |
|------|------|
| `main/cmd/start.go` | 启动两个 gRPC 服务器 |
| `module/server/chain_server/` | Chain Server：监听 TCP，接收分片交易 |
| `module/server/enclave_server/` | Enclave Server：监听 vsock（或 TCP），接收 enclave 状态请求。**当前仅实现 vsock 模式，需增加 TCP 模式支持** |
| `module/handler/chain_handler/chain_handler.go` | `SendTxs()`: 接收分片发来的交易，加入 txpool |
| `module/handler/enclave_handler/enclave_handler.go` | `GetState()`, `GetCode()`, `GetAccount()`: 接收 enclave 状态请求，转发到对应分片 |
| `module/tx_consumer/consumer.go` | **消费交易**：从 txpool 取交易 → 通过 vsock 发到 enclave 执行 → 将 RWSetTx 发回分片 |
| `module/request/request_enclave/request_enclave.go` | `PutTXVsock()`: 通过 vsock 将交易 RLP 发送到 enclave。**需增加 TCP 模式（PutTXTcp）** |
| `module/request/request_chain/request_chain.go` | `PutRWTx()`: 将 RWSetTx 发回分片；`GetState()`, `GetCode()`, `GetAccount()`: 向分片查询状态 |
| `module/partition/partition.go` | 分区映射表（地址→分片IP），**目前未填充数据** |
| `module/types/types.go` | RWSetTx 数据结构定义 |
| `module/conf/conf.go` | 配置文件解析 |
| `module/pb-go/` | 与分片通信的 protobuf 定义 |
| `module/pb-to-enclave-go/` | 与 enclave 通信的 protobuf 定义 |
| `module/pb-enclave-host-go/` | enclave 与 host 通信的 protobuf 定义 |
| `module/pb-to-chain-go/` | host 与分片通信的 protobuf 定义 |
| `txpool/tx_pool.go` | 简单的 channel 交易池 |

#### 1.3.2 核心数据流

```
分片 ──[gRPC: SendTxs]──▶ Chain Server ──▶ TxPool ──▶ Consumer
                                                          │
                    ┌─────────────────────────────────────┘
                    │ vsock/TCP PutTX()
                    ▼
              TEE Enclave (执行交易)
                    │
                    │ vsock/TCP 返回 RWSetTx
                    ▼
              Consumer ──[gRPC: PutRWTx]──▶ 分片

Enclave ──[vsock/TCP: GetState]──▶ Enclave Server ──▶ request_chain.GetState() ──▶ 对应分片
```

---

### 1.4 tee-enclave — TEE 飞地程序

**入口**: `tee-enclave/main.go`

运行在 TEE 环境中（目标为阿里云 Nitro Enclave），启动时生成签名密钥对，监听 vsock 端口 50051。

| 文件 | 功能 |
|------|------|
| `main.go` | 生成签名密钥对，启动 gRPC 服务器 |
| `handler/handler.go` | `PutTx()`: 接收交易 → 构建无状态 EVM → 执行交易 → 生成 RWSetTx → 签名 → 返回 |
| `evm/statedb.go` | `BuilEVM()`: 构建无状态 EVM（使用空的内存数据库） |
| `signer/signer.go` | Ed25519 签名和验证 |
| `server/vsockserver.go` | gRPC 服务器。**当前仅支持 vsock，需增加 TCP 模式支持（通过配置文件切换）** |
| `listener/common.go` | TCP 监听器的消息处理（JSON-line 协议，非 gRPC，未集成到主服务） |
| `listener/tcp_listener.go` | TCP 监听器启动逻辑（预留，未集成） |
| `txpool/tx_pool.go` | 交易池（预留，未实际使用） |
| `test-client/client.go` | 测试客户端 |

执行流程 (`handler.go:PutTx()`):
1. RLP 解码交易
2. 构建无状态 EVM（空 StateDB）
3. 调用 `core.ApplyMessage(evm, msg, gaspool)` 执行交易
4. EVM 执行过程中，enclave-evm 通过 vsock 向 tee-host 请求缺失的状态
5. 执行完成后，从 `rwset.GlobalRWset` 生成 `RWSetTx`
6. 使用 enclave 私钥对 RWSetTx 签名
7. 返回签名的 RWSetTx

---

### 1.5 enclave-evm — 无状态 EVM（enclave 内运行）

基于 go-ethereum 修改，与 sharding-evm 的关键区别：

#### 1.5.1 移除了跨分片检测
enclave-evm **没有** `ErrCrossShardCall` 和 `CalculatePartition`——enclave 内所有合约调用都视为本地执行。

#### 1.5.2 通过 vsock 远程获取状态

| 文件 | 改动 |
|------|------|
| `core/state/state_object.go` | `GetState()`: 通过 `request.GetStateVsock()` 获取状态（而非本地 DB） |
| `core/state/state_object.go` | `Code()`: 通过 `request.GetCodeVsock()` 获取合约代码 |
| `core/state/state_object.go` | `CodeSize()`: 通过 `request.GetCodeVsock()` 获取代码大小 |
| `core/state/statedb.go` | `GetAccount()` → `request.GetStateAccountVsock()` |
| `core/state/statedb.go` | `SetState()` 时同步记录到 `rwset.GlobalRWset.AddWriteState()` |

#### 1.5.3 新增 RWSet 模块

**文件**: `core/rwset/rwset.go`
```go
type RWSet struct {
    ReadStore    map[string]State    // 读集
    WriteStore   map[string]State    // 写集
    AccountAddrs []string           // 涉及的账户地址
}
```

在 EVM 执行过程中自动记录所有读写操作。读操作通过 `AddReadState()` 记录，写操作通过 `AddWriteState()` 记录。WriteStore 的优化：如果新值与读集中的旧值相同，则不需要写回。

#### 1.5.4 新增 Request 模块

| 文件 | 功能 |
|------|------|
| `core/request/vsock_request.go` | `GetStateAccountVsock()`: 通过 vsock 获取账户信息（CID 4, port 5005） |
| | `GetStateVsock()`: 通过 vsock 获取状态值（CID 4, port 5005） |
| | `GetCodeVsock()`: 通过 vsock 获取合约代码（CID 4, port 5005） |
| `core/request/tcp_request.go` | TCP 方式的状态请求。**仅实现了 `GetStateAccountTcp()`，缺少 `GetStateTcp()` 和 `GetCodeTcp()`，且缺少统一的模式切换机制** |

#### 1.5.5 state_transition.go 的改动

`ApplyMessage()` 和 `stateTransition.execute()` 的返回值增加了 `*tee_type.RWSetTx`。执行完成后，从 `rwset.GlobalRWset` 构造读写集：

```go
rwTx := &tee_type.RWSetTx{
    ReadSet: make([]tee_type.State, 0),
    WriteSet: make([]tee_type.State, 0),
    Accounts: make([]tee_type.Account, 0),
}
// 填充 ReadSet, WriteSet, Accounts...
```

#### 1.5.6 移除了 OCC 锁机制
enclave-evm 不需要 `LockState`/`UnlockState`/`ReleaseAllTxLocks`——这些是分片端的功能。

---

### 1.6 GNN — 图神经网络分区

| 文件 | 功能 |
|------|------|
| `datasets/build_address_graph.py` | 从交易数据构建地址交互图 |
| `baseline/unsup_cluster.py` | 无监督聚类进行账户分区 |

---

## 二、关键代码位置速查

### 跨分片检测
- `sharding-evm/core/vm/instructions.go:767-775` — CALL 操作码中检测跨分片调用
- `sharding-evm/core/vm/evm.go:161-169` — `CalculatePartition()` 分片计算
- `sharding-evm/core/vm/errors.go:46` — `ErrCrossShardCall` 错误定义
- `sharding-blockchain/chain/blockchain.go:360-364` — 检测到跨分片调用后标记 `SendTee=true`

### TEE 交易发送
- `sharding-blockchain/consensus_shard/pbft_all/pbftInside_module.go:105-107` — 收集 `SendTee=true` 的交易
- `sharding-blockchain/consensus_shard/pbft_all/pbftInside_module.go:251` — 调用 `SendTxsToTee()`
- `sharding-blockchain/rpcmodule/rpc_request.go:40-75` — gRPC 发送交易到 tee-host

### TEE 执行与状态请求
- `tee-host/module/handler/chain_handler/chain_handler.go:69-92` — 接收分片发来的交易
- `tee-host/module/tx_consumer/consumer.go:49-62` — 消费交易：发到 enclave → 收回 RWSetTx → 发回分片
- `tee-host/module/request/request_enclave/request_enclave.go:22-53` — vsock 发送交易到 enclave
- `tee-enclave/handler/handler.go:48-102` — enclave 接收交易、执行、签名、返回
- `enclave-evm/core/request/vsock_request.go` — enclave 通过 vsock 请求状态
- `tee-host/module/handler/enclave_handler/enclave_handler.go` — host 接收 enclave 状态请求
- `tee-host/module/request/request_chain/request_chain.go` — host 向分片查询状态

### RWSetTx 回传与 OCC
- `tee-host/module/request/request_chain/request_chain.go:21-41` — `PutRWTx()` 发回分片
- `sharding-blockchain/rpc_handler/handler.go:75-105` — 分片接收 RWSetTx，创建交易加入 txpool
- `sharding-blockchain/consensus_shard/pbft_all/pbftInside_module.go:109-242` — **OCC 状态机完整实现**
- `sharding-blockchain/chain/blockchain.go:441-457` — `LockState()` 状态锁定
- `sharding-blockchain/chain/blockchain.go:459-464` — `UnLockState()` 状态解锁
- `sharding-blockchain/chain/blockchain.go:466-471` — `WriteState()` 状态写入
- `sharding-blockchain/core/txpool.go:181-209` — `TryCommit()` 提交判定

### 状态锁底层实现
- `sharding-evm/core/state/statedb.go` — `LockState()`, `UnlockState()`, `ReleaseAllTxLocks()`

### RWSet 记录
- `enclave-evm/core/rwset/rwset.go` — 读写集记录
- `enclave-evm/core/state/statedb.go:471` — `SetState()` 时记录写集
- `enclave-evm/core/request/vsock_request.go:65,101` — 获取状态时记录读集和账户

### 分片 RPC 服务
- `sharding-blockchain/rpc_server/rpcserver.go` — TCP 12886 gRPC 服务器
- `sharding-blockchain/rpc_handler/handler.go` — GetState, GetCode, GetAccount, PutRWTx

---

## 三、已完成功能

1. ✅ 基本分片区块链：PBFT 共识、区块生成、交易中继
2. ✅ EVM 跨分片检测：CALL 操作码中检测跨分片合约调用
3. ✅ TEE 通信链路：分片 → tee-host (gRPC) → tee-enclave (vsock)
4. ✅ 无状态 EVM：enclave 内运行，通过 vsock 向 host 请求状态
5. ✅ 读写集记录：enclave-evm 自动记录 ReadSet 和 WriteSet
6. ✅ RWSetTx 签名：enclave 使用 Ed25519 私钥签名
7. ✅ RWSetTx 分片中继：RWSetTx 可在分片间中继
8. ✅ OCC 状态机：lock → commit/revert 完整流程
9. ✅ 状态级锁机制：StateDB 级别的互斥锁
10. ✅ 分片 RPC 服务：状态查询接口
11. ✅ 监控与指标：TPS、跨分片交易率、确认延迟

---

## 四、未完成功能与待解决问题

### 4.1 🔴 严重问题

#### 4.1.1 PartitionMap 未同步到 tee-host
- **位置**: `tee-host/module/partition/partition.go`
- **问题**: `GlobalMap.Address2Sahrd` 在 `main.go` 中初始化但从未填充数据。enclave 通过 host 查询状态时，`request_chain.GetState()` 会调用 `partition.GlobalMap.Address2Sahrd[addr]` 查找目标分片地址，但 map 为空，导致查询失败（返回空字符串）。
- **影响**: enclave 无法从正确分片获取状态，整个 TEE 执行流程不可用。
- **待实现**: 需要从分片同步账户分区信息到 tee-host，或在 tee-host 启动时加载分区配置。

#### 4.1.2 RWSetTx 的 Accounts 未填充
- **位置**: `enclave-evm/core/state_transition.go:465-493`
- **问题**: 遍历 `rwset.GlobalRWset.AccountAddrs` 的 for 循环中，获取了 balance 和 nonce 但**未执行 `append(rwTx.Accounts, account)`**。
- **影响**: 返回的 RWSetTx 中 Accounts 始终为空，分片端 `WriteAccount()` 不会被调用。
- **修复**: 在 for 循环末尾添加 `rwTx.Accounts = append(rwTx.Accounts, account)`

#### 4.1.3 PutRWTx 硬编码地址
- **位置**: `tee-host/module/request/request_chain/request_chain.go:23`
- **问题**: `PutRWTx()` 硬编码 `address := "localhost:12886"`，始终发回同一个地址。
- **影响**: RWSetTx 只发回一个分片，无法发送到正确的目标分片。
- **待实现**: 需要根据 RWSetTx 涉及的账户确定目标分片，发送到对应分片。

#### 4.1.4 Enclave-Host 通信仅支持 vsock，缺少 TCP 模式
- **位置**: 涉及 6 个文件（见下方详细说明）
- **问题**: 当前 enclave 与 host 之间的所有通信（交易发送、状态请求、RWSetTx 返回）均硬编码为 vsock。在无 TEE 环境（如本地开发、CI 测试）中无法使用。需要同时保留 vsock 和 TCP socket 两种模式，并通过配置文件切换。
- **影响**: 
  - 无 Nitro Enclave 环境时整个 TEE 流程无法调试和测试
  - 开发者无法在本地运行完整的端到端流程
- **涉及文件与待修改内容**:

| 文件 | 当前状态 | 待修改 |
|------|---------|--------|
| `tee-enclave/server/vsockserver.go` | 硬编码 `vsock.Listen(port, nil)` (line 91) | 根据配置选择 `vsock.Listen` 或 `net.Listen("tcp", ...)` |
| `tee-enclave/listener/tcp_listener.go` | TCP 监听器使用 JSON-line 协议，非 gRPC，未集成到主服务 | 废弃或改造为 gRPC over TCP，与 vsockserver 统一 |
| `tee-host/module/server/enclave_server/vsockserver.go` | 硬编码 `vsock.Listen(port, nil)` (line 96) | 根据配置选择 vsock 或 TCP 监听 |
| `tee-host/module/request/request_enclave/request_enclave.go` | 硬编码 vsock dial (`vsock.Dial(cid, port, nil)` line 29-31) | 根据配置选择 vsock 或 TCP gRPC 连接 |
| `enclave-evm/core/request/vsock_request.go` | 所有三个函数（GetStateAccount, GetState, GetCode）硬编码 vsock dial | 增加模式切换，TCP 模式下调用对应的 TCP 函数 |
| `enclave-evm/core/request/tcp_request.go` | **仅实现了 `GetStateAccountTcp()`**，缺少 `GetStateTcp()` 和 `GetCodeTcp()` | 补全缺失的两个 TCP 函数 |

- **配置方案**: 在各模块配置文件中增加 `transport` 字段：
  ```yaml
  enclave_transport:
    mode: "tcp"        # "vsock" 或 "tcp"
    vsock_cid: 4       # vsock 模式下的 CID
    tcp_host: "127.0.0.1"  # TCP 模式下的地址
    tcp_port: 50051    # TCP 模式下的端口
  ```
- **预计工时**: 8h

### 4.2 🟡 中等问题

#### 4.2.1 多分片状态请求不支持
- **位置**: `tee-host/module/handler/enclave_handler/enclave_handler.go`
- **问题**: `GetState()` 等函数只查询单个分片（通过 partition map 查找一个地址）。但跨分片交易可能涉及多个分片的多个账户，需要批量查询多个分片。
- **待实现**: 批量状态查询接口，或由 enclave 逐个地址发起请求。
- **学术验证**: 逐个查询可接受，此问题不影响工作流正确性。

#### 4.2.2 ~~状态无 Merkle 证明~~ （学术验证排除）
- 排除原因：学术验证中分片返回的状态值可直接信任，无需 Merkle 证明。

#### 4.2.3 ~~Enclave 远程认证未实现~~ （学术验证排除）
- 排除原因：无 TEE 硬件环境，且学术验证不要求远程认证。

#### 4.2.4 ~~重分片功能代码被注释~~ （学术验证排除）
- 排除原因：超出当前学术验证范围。

#### 4.2.5 Consumer 错误处理不完善
- **位置**: `tee-host/module/tx_consumer/consumer.go:49-62`
- **问题**: `processTx()` 中 enclave 执行失败或 chain 返回错误时，交易被静默丢弃，无重试机制。
- **学术验证**: 测试阶段手动排查即可，暂不实现重试。

### 4.3 🟢 轻微问题

#### 4.3.1 分片 PartitionMap 与 tee-host PartitionMap 不同步
- tee-host 的 `PartitionMap` 仅在启动时初始化，分片端的 `PartitionMap` 变化（如重分片）不会同步到 tee-host。
- **学术验证**: 静态分区即可，暂不处理。

#### 4.3.2 ~~Enclave 签名密钥管理~~ （学术验证排除）
- 排除原因：学术验证不需要签名验证环节。

#### 4.3.3 交易池的 TryCommit 判断逻辑
- **位置**: `sharding-blockchain/core/txpool.go:181-209`
- 仅检查 `Locked[txHash]` 是否所有分片都返回了结果，未处理单个分片的超时情况。
- **学术验证**: 测试环境中分片不会故障，暂不处理。

#### 4.3.4 Enclave 端口和 CID 硬编码
- vsock CID=4, port=50051（enclave端）和 CID=4, port=5005（host端）硬编码在多处。
- **待实现**: 参见 4.1.4（vsock/TCP 双模式支持），统一通过配置文件管理。

---

## 五、完整数据流（端到端）

```
1. 用户提交跨分片合约调用交易
        │
2. 交易被打包进区块，在本地 EVM 执行
        │
3. 执行 CALL 时检测跨分片调用 (instructions.go:767)
   ┌── ErrCrossShardCall
   │
4. ApplyTransaction 标记 tx.SendTee = true, 跳过本地执行 (blockchain.go:363)
        │
5. PBFT 共识达成，HandleinCommit 被调用 (pbftInside_module.go:59)
        │
6. 收集 SendTee=true 的交易，调用 SendTxsToTee() (pbftInside_module.go:251)
        │ ─── gRPC ───▶ tee-host Chain Server (chain_handler.go:69)
        │                     │
        │               TxPool ──▶ Consumer (consumer.go:49)
        │                     │
        │               vsock PutTXVsock() (request_enclave.go:22)
        │                     │
        │               ┌─────┘
        │               ▼
        │         TEE Enclave (handler.go:48)
        │               │
        │         构建无状态 EVM (evm/statedb.go)
        │               │
        │         core.ApplyMessage() 执行交易
        │               │
        │         ┌─────┼─────┐
        │         │     │     │ 需要状态时
        │         │     │     │
        │         │     ▼     │
        │         │  vsock GetState/GetCode/GetAccount
        │         │  (enclave-evm/core/request/vsock_request.go)
        │         │     │
        │         │     ▼
        │         │  tee-host Enclave Server (enclave_handler.go)
        │         │     │
        │         │     ▼
        │         │  request_chain.GetState() ──gRPC──▶ 对应分片
        │         │  (request_chain.go:43)
        │         │     │
        │         │     ▼
        │         │  分片返回状态值 (rpc_handler/handler.go:109)
        │         │     │
        │         │     └──── 状态返回 enclave ────┘
        │         │
        │         ▼
        │  执行完成，从 rwset.GlobalRWset 生成 RWSetTx
        │  (state_transition.go:465-493)
        │         │
        │  使用 enclave 私钥签名 RWSetTx (handler.go:84)
        │         │
        │         └──── vsock 返回 RWSetTx ────▶ Consumer
        │                     │
        │               request_chain.PutRWTx() (consumer.go:58)
        │                     │
        │               ─── gRPC ───▶ 分片 (rpc_handler/handler.go:75)
        │                     │
        │               创建 Transaction{RWSetTx=rwTx} 加入 txpool
        │                     │
7.  RWSetTx 被打包进新区块
        │
8.  HandleinCommit 中 OCC 状态机 (pbftInside_module.go:109-242)
        │
    ┌───┴─── 三阶段 OCC ───┐
    │                       │
    ▼                       ▼
9a. 目标分片加锁         9b. 锁定结果汇总
    (RelayedRW)             (Locked)
    │                       │
    └──── 成功 ────▶ TryCommit() ─── "commited"
    │                       │
    └──── 失败 ────▶ TryCommit() ─── "reverted"
                            │
              ┌─────────────┼──────────────┐
              ▼             ▼              ▼
         CommitRw       RevertRW       (waiting...)
         写入状态        回滚解锁
         解锁状态
```

---

## 六、开发计划

按优先级排列：

### 阶段一：关键修复（打通端到端流程）

1. **修复 RWSetTx Accounts 未填充** — `enclave-evm/core/state_transition.go`
2. **实现 PartitionMap 同步** — 将分片的账户分区信息同步到 tee-host
3. **修复 PutRWTx 硬编码地址** — 根据交易涉及账户确定目标分片
4. **Enclave 签名密钥注册** — 将 enclave 公钥注册到分片，实现签名验证

### 阶段二：安全增强

5. **状态 Merkle 证明** — 分片返回状态时附带 Merkle 证明，enclave 验证
6. **远程认证 (Remote Attestation)** — 集成 Nitro Enclave attestation
7. **多分片批量状态请求** — 支持一次请求多个分片的多个状态

### 阶段三：功能完善

8. **重分片逻辑** — 取消注释并完善 `accountTransfermod_Broker.go` 中的账户迁移
9. **Consumer 错误处理与重试** — 添加重试、死信队列
10. **PartitionMap 动态同步** — 分片重配置时同步更新 tee-host 的分区映射
11. **OCC 超时处理** — 为 TryCommit 添加超时机制

### 阶段四：测试与优化

12. **端到端集成测试** — 多分片多节点环境中的完整流程测试
13. **性能基准测试** — TPS、跨分片延迟、OCC 冲突率
14. **配置管理统一** — 将硬编码的端口/CID 统一为配置

### 不纳入当前开发计划（论文中提及但暂不实现）

- Challenge-Response 欺诈证明机制
- 质押/罚没机制
- 跨分片合约调用 Gas 计量优化

---

## 七、技术架构图

```
┌─────────────────────────────────────────────────────────────────────┐
│                          Supervisor Node                             │
│                    (交易注入、指标收集、监控)                           │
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
│  │:12886   │  │    │  │         │  │    │  │         │  │
│  └─────────┘  │    │  └─────────┘  │    │  └─────────┘  │
└───────┬───────┘    └───────┬───────┘    └───────┬───────┘
        │                    │                    │
        │  gRPC              │                    │
        ▼                    ▼                    ▼
┌─────────────────────────────────────────────────────────────────────┐
│                           tee-host                                    │
│  ┌─────────────────┐        ┌──────────────────┐                    │
│  │  Chain Server    │        │ Enclave Server    │                   │
│  │  (TCP :17178)    │        │ (vsock CID4:5005) │                   │
│  │  - SendTxs       │        │ - GetState        │                   │
│  │                  │        │ - GetCode         │                   │
│  └────────┬─────────┘        │ - GetAccount      │                   │
│           │                  └────────┬──────────┘                   │
│           ▼                           ▲                             │
│  ┌─────────────────┐                  │                             │
│  │    TxPool        │                  │                             │
│  │  ┌───────────┐   │                  │                             │
│  │  │ Consumer   │───┼──── vsock ──────┘                             │
│  │  │            │───┼──── vsock ──────┐                             │
│  │  └───────────┘   │                  │                             │
│  └─────────────────┘                  │                             │
│                                       ▼                             │
│                          ┌────────────────────────┐                 │
│                          │   TEE Enclave (Nitro)  │                 │
│                          │  ┌──────────────────┐  │                 │
│                          │  │ Stateless EVM    │  │                 │
│                          │  │ (enclave-evm)    │  │                 │
│                          │  │  - RWSet 记录     │  │                 │
│                          │  │  - vsock 状态请求 │  │                 │
│                          │  │  - Ed25519 签名   │  │                 │
│                          │  └──────────────────┘  │                 │
│                          └────────────────────────┘                 │
└─────────────────────────────────────────────────────────────────────┘
```

---

## 八、配置文件说明

### sharding-blockchain
- `paramsConfig.json`: 共识参数、区块大小、注入速度等
- `env.json`: 环境变量
- `alloc.json`: 初始账户分配（Genesis）
- `ipTable.json`: 各分片节点 IP 表

### tee-host
- `config/config.yml`: tee-host 配置

### GNN
- `Experiment_config.yaml`: GNN 实验参数

---

*文档生成日期: 2026-07-07*
*基于代码版本: master branch (commit 41dac62)*
