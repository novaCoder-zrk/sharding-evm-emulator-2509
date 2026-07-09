# 区块内状态传播 + 交易依赖追踪（Phase 1：enclave 侧）

## 背景 / 已确认现状

当前每笔 tx 在 enclave 内**孤立执行**：
- `tee-enclave/handler.PutTx` 每次调用 `evm.BuilEVM()` -> `MakePreState(rawdb.NewMemoryDatabase())`，**每 tx 一个全新内存 StateDB**。
- `request.GetState`/`GetStateAccount` **总是走 remote**（tee-host -> 分片）。
- `rwset.GlobalRWset` 每 tx 重置。
- 后果：tx1 对 S 的写在 PutTx 返回后丢弃；tx2 重读 S 拿到 remote 旧值，**看不到 tx1 的修改**；且无交易依赖记录、无级联回滚。

**关键发现**：geth StateDB 本身已是「local-first」：
- `statedb.go:591 getStateObject` 先查 `s.stateObjects[addr]`（L593），miss 才 `request.GetStateAccount`。
- `state_object.go:156 GetState` 先查 `dirtyStorage`（L165）/`originStorage`（L179），miss 才 `request.GetState`（L191）。
- → 只要**整块共用一个持久 StateDB**，tx2 读 tx1 写过的 key 会命中 `dirtyStorage`，自动看到 tx1 的写；账户同理命中 `stateObjects`。**读路径无需改**，传播靠 geth 缓存。

链侧 lock/commit 协议（`pbftInside_module.go` HandleinCommit）：`RelayedRW`(锁读集)→`Locked`(TryCommit)→`CommitRw`(写) / `RevertRW`(解锁回滚)。`LockState(txHash,addr,key,value)` 即读集校验（值不匹配则失败→回滚）。当前**每笔 RWSetTx 独立校验**，无依赖、无级联。

## 用户选定方案
- 执行模型：**区块级 RPC `ExecBlock`**（整块 txs 一次发 enclave，一个持久 StateDB 顺序执行，返回所有 RWSetTx + 依赖）。
- 节奏：**分阶段**。本计划 = Phase 1（enclave 侧传播+依赖图+区块级结果回传，tee-host 透传）。Phase 2（链上级联回滚）后续单独做。

## Phase 1 目标
1. 整块共用一个 StateDB 顺序执行 → tx2 看到 tx1 的 storage/account 修改。
2. 每笔 tx 产出独立 RWSetTx（read/write set）；**修复 Accounts 漏 append 的 bug**。
3. 记录**交易依赖**：tx_j 读到 tx_i 写过的 key（dirtyStorage 命中）→ 依赖 tx_j→tx_i；以 `RWSetTx.Deps`（tx hash 列表）随每笔 RWSetTx 回传。
4. tee-host `block_pool` 改调 `ExecBlock`，逐笔 `PutRWTx` 回推（Deps 内嵌，**不改 PutRWTx 流程**）。
5. 链侧：`core.Transaction.RWSetTx` 自动带上 Deps（JSON 反序列化），Phase 1 仅存储、不消费。

---

## 改动清单（Phase 1）

### A. proto：新增 `ExecBlock`（`tee-host/module/pb-to-enclave/`）
- `api/to_enclave.proto` service 增 `rpc ExecBlock(common.ExecBlockRequest) returns (common.ExecBlockResponse);`
- `common/rpc_node.proto` 增：
  ```proto
  message ExecBlockRequest  { repeated bytes txs_rlp = 1; }
  message ExecBlockResponse { repeated bytes rw_tx_bytes = 1; } // 每项 = JSON(RWSetTx)，含 Deps
  ```
- 重新生成：`cd tee-host/module/pb-to-enclave && PATH=$PATH:/home/rkzhang/go-workspace/bin make`（gogofaster；保留 PutTx 不删，避免破坏其它引用）。

### B. `RWSetTx` 类型（`tee-host/module/types/types.go`）
- 增字段 `Deps [][]byte json:"deps"`（本 tx 依赖的 tx hash 列表）。
- `Account` 已有 Addr/Balance/Nonce/CodeHash（保留）。

### C. rwset 包改为 block 感知（`enclave-evm/core/rwset/rwset.go`）
新增 block 级累加器（替代单纯全局 `GlobalRWset` 的 per-tx 用法）：
```go
type BlockRWSet struct {
    curIdx      int                       // 当前 tx 在块内的序号
    perTx       []*RWSet                  // 每 tx 的 ReadStore/WriteStore/AccountAddrs
    lastWriter  map[string]int            // addr:key -> 最后写入它的 tx 序号
    txHashes    [][]byte                  // perTx[i] 对应的 tx hash（EndTx 时填）
}
var GlobalBlock *BlockRWSet   // ExecBlock 期间使用
```
方法：
- `BeginBlock()`：新建 `BlockRWSet`。
- `BeginTx(i)`：`curIdx=i`，`perTx[i]=NewRWSet()`；`GlobalRWset=perTx[i]`（保持现有 `request`/`statedb` 代码读 `GlobalRWset` 不变）。
- `AddWriteState(addr,key,val)`：写入 `perTx[curIdx].WriteStore`，并 `lastWriter[addr:key]=curIdx`。
- `AddReadState(addr,key,val)`：写入 `perTx[curIdx].ReadStore`（remote 读，供链校验）。
- `RecordReadDep(addr,key)`：若 `lastWriter[addr:key]=i` 且 `i<curIdx` → 记依赖 `curIdx→i`（去重）。
- `EndTx(i, txHash)`：存 `txHashes[i]=txHash`。
- `EndBlock() map[int][][]byte`：返回 `{txIdx -> 依赖的 txIdx 列表}`，供组装 Deps（再映射成 tx hash）。
- 保留 `GlobalRWset *RWSet` 指向当前 tx 的 `perTx[curIdx]`，使 `enclave-evm/core/request`、`statedb.go:471` 现有调用零改动。

### D. 读取钩子：记录依赖（`enclave-evm/core/state/state_object.go`）
`stateObject.GetState`（L156）现有流程：dirtyStorage 命中 → originStorage 命中 → `request.GetState`。改造：**在命中 dirtyStorage 时**（即读到本块先前 tx 的写）调 `rwset.GlobalBlock.RecordReadDep(addr,key)`。
- 不改 originStorage 命中/remote miss 的现有记录逻辑（remote 读仍由 `request.GetState → AddReadState` 记入 ReadSet）。
- 账户级依赖（balance/nonce 经由 `stateObjects` 命中）Phase 1 暂不追踪（注释标 Phase 2），但账户**状态传播**已由持久 StateDB 自动保证。

### E. 写入钩子（`enclave-evm/core/state/statedb.go`）
- `SetState`（L470）现有 `AddWriteState` 保留（现经 `GlobalRWset`→`GlobalBlock.perTx[curIdx]`，并更新 `lastWriter`）。
- **补账户写钩子**：`AddBalance/SubBalance/SetBalance/SetNonce/SetCode` 增加账户写记录（写 addr 进 `perTx[curIdx].AccountAddrs` 或新增 `AccountWrites`），供组装 Accounts。修复 `state_transition.go:481-487` 漏 `append` 的 bug：`rwTx.Accounts = append(rwTx.Accounts, account)`，并补 `CodeHash`。

### F. 组装 RWSetTx（`enclave-evm/core/state_transition.go:466-501`）
- `ReadSet`/`WriteSet` 从 `GlobalRWset`（=当前 tx 的 perTx）转来（同现状）。
- `Accounts`：遍历本 tx 的账户写 addr，从 `st.state`（持久 StateDB）取执行后 balance/nonce/codeHash，**正确 append**。
- `Deps`：由 `GlobalBlock.EndBlock()` 给出，映射成 tx hash 列表填入。注意：state_transition 在每 tx 末尾组装 rwTx，但 Deps 需要块内全部 tx 跑完才能定（lastWriter 在后续 tx 才可能更新）。→ **方案**：state_transition 先组装不含 Deps 的 rwTx 返回；`ExecBlock` 在全部 tx 执行完后，统一调 `GlobalBlock.EndBlock()` 计算依赖，再回填各 `rwTx.Deps`，最后签名。即 Deps 在 handler 层回填，非 state_transition 内。

### G. enclave handler `ExecBlock`（`tee-enclave/handler/handler.go`）
```go
func (h *Handler) ExecBlock(ctx, req) (*common.ExecBlockResponse, error) {
    evm_engine, _ := evm.BuilEVM()          // 整块一个 StateDB
    rwset.BeginBlock()
    rwTxs := []*tee_type.RWSetTx{}
    for i, txRlp := range req.TxsRlp {
        var tx types.Transaction; tx.UnmarshalBinary(txRlp)
        rwset.BeginTx(i)
        _, rwTx, err := core.ApplyMessage(evm_engine, msg, gaspool) // 复用同一 evm/StateDB
        rwTx.TxHash = tx.Hash().Bytes()
        rwset.EndTx(i, rwTx.TxHash)
        rwTxs = append(rwTxs, rwTx)
    }
    deps := rwset.EndBlock()                // {txIdx -> []depTxIdx}
    for i, rw := range rwTxs {
        for _, di := range deps[i] { rw.Deps = append(rw.Deps, rwTxs[di].TxHash) }
        rw.Sign = tee_signer.SignData(sk, jsonMarshal(rw))   // 逐笔签名（同现状）
    }
    // marshal each rwTx -> rw_tx_bytes
    return &common.ExecBlockResponse{RwTxBytes: ...}, nil
}
```
- 关键：`evm_engine` 只建一次；`ApplyMessage` 间不 `Commit`/`Finalize`，dirty state 留在 StateDB 供下一 tx 命中。**已确认**：`state_transition.go` 的 `ApplyMessage` 路径只有 SubBalance/AddBalance/SetNonce/SetState/SetCode 等写操作，无 `Finalize`/`IntermediateRoot`/`Commit`/`RevertToSnapshot` 调用 -> dirtyStorage/stateObjects 跨 tx 持久，传播成立。

### H. tee-host `block_pool`（`tee-host/module/block_pool/block_pool.go`）
- `processBlock`：删去「逐 tx `PutTX`」循环，改为一次 `request_enclave.ExecBlock(task.TxsRlp)` 拿回 `[]rwTxBytes`。
- 阶段二不变：逐笔 `request_chain.PutRWTx(rwBytes, task.SourceShardID)`（Deps 已内嵌，PutRWTx 流程不动）。
- `request_enclave`（`request_enclave.go`）新增 `ExecBlock(txsRlp [][]byte) ([][]byte, error)`，按 mode(tcp/vsock) 调 `api.NewRpcClient(conn).ExecBlock`。

### I. 链侧（Phase 1 仅存储）
- `core.Transaction.RWSetTx` 类型 = `tee_type.RWSetTx`，已含 `Deps`。`PutRWTx` 经 `json.Unmarshal` 进 `core_tx.RWSetTx`，Deps 自动反序列化。
- Phase 1 **不改** `pbftInside_module.go`。Deps 暂存于 `core_tx.RWSetTx.Deps`，Phase 2 消费。

## 验证（Phase 1）
1. `cd tee-host && go build ./...`；`cd sharding-blockchain && go build ./...`；enclave/evm 构建。
2. 构造块内两笔 tx：tx1 写 storage K=v1，tx2 读 K。断言 tx2 的 RWSetTx **不含** K 的 remote 读（命中 dirtyStorage），且 `tx2.Deps == [tx1.TxHash]`；tx1 写集含 K=v1。
3. 构造 tx1 转账给账户 A、tx2 读 A 余额：断言 tx2 看到tx1 后余额（持久 StateDB 传播），Accounts 正确记录（非空）。
4. `grep` 确认 `PutTx` 仍可编译（保留）；`block_pool` 不再逐 tx PutTX。
5. 端到端：起链 + tee-host + enclave，提交含依赖 tx 的区块，RWSetTx 回推到源分片，`core_tx.RWSetTx.Deps` 非空（日志打印确认）。

## 已知限制 / Phase 2（后续）
- **账户级依赖**未追踪（Phase 1 仅 storage 依赖；账户状态传播已生效）。Phase 2 可在 `getStateObject` 命中 `stateObjects` 时记账户依赖。
- **级联回滚**（Phase 2，链侧）：`pbftInside_module.go` lock/commit 协议消费 `RWSetTx.Deps`：若某依赖 tx `RevertRW`，则本 tx 也 `RevertRW`；并强制顺序（本 tx 的 lock/commit 在其依赖 tx 决议之后）。同时可修链侧预存 bug（`RelayedRW`/`RevertRW` 分支把 `WriteSet` 误写成 `ReadSet` 的重复循环，L124/L207）。
- **并发**：`GlobalBlock` 为全局态，ExecBlock 串行执行块内 tx 即可；跨块并发需加锁或改 per-block 实例传递。
- 依赖判定基于「读命中先前 tx 的写」(RAW)；WAR/WAW 冲突在顺序执行块内天然有序，无需额外边。
