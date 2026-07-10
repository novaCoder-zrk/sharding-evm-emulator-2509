# Enclave Pool 执行逻辑与数据流

> 本文描述**已实现**的 enclave pool（master-slave 复执 + 投票）的执行逻辑，重点说明数据流的先后顺序与依赖关系。
> 设计依据见 [`ENCLAVE_POOL_DESIGN.md`](./ENCLAVE_POOL_DESIGN.md)；配置说明见 [`CONFIGURATION.md`](./CONFIGURATION.md) §9。

---

## 1. 角色

| 角色 | 代码位置 | 职责 |
|---|---|---|
| **master** | `tee-host/module/enclave_pool/pool_executor.go`（`PoolExecutor`） | 唯一接收 shard 的 `SendTxs`；执行块；捕获 ReadContext；广播复执；收票；达 c 票后回推 |
| **slave** | `tee-host/module/enclave_pool/replica_server.go`（`ReplicaServer`） | 收 master 的 `ReplicateExec`；从 ReadContext 复执；投票 |
| **enclave_handler** | `tee-host/module/handler/enclave_handler/enclave_handler.go` | master 时 sniff 捕获、slave 时 serve 服务；三态由 `StartCapture/StopCapture/AttachReadContext/DetachReadContext` 切换 |

pool 内 master↔slave 的 RPC：`tee-host/module/pb-pool/pool.proto`
- `ReplicateExec`（master -> slave）：广播待复执的块（txs + ReadContext + H_m）
- `Vote`（slave -> master）：投票（复执结果哈希 H_s）

---

## 2. 端到端顺序（master 视角，m>1）

```
① shard ──SendTxs(shardId)──▶ chain_handler.SendTxs
②        └─▶ enclave_pool.Submit ─▶ GlobalExecutor.queue（master 串行单 worker）
③        worker 取出 task ──▶ processBlock：
```

**③ 之内严格分阶段，前序未完成不进后序：**

```
阶段A  开 sniff
   handler.StartCapture()          # activeReadCtx=新建空RC, capture=true

阶段B  master 执行（sniff 在此期间被动触发）
   ExecBlockOn(mode, self.Enclave, txs) ──▶ master tee-enclave.ExecBlock
        │  enclave 顺序执行整块，状态请求逐个回连 host:5005：
        │   GetState/GetAccount/GetCode ──▶ handler（capture=true 分支）
        │       ├─ 转发到源分片 rpc_server（12886+shardID）拿响应
        │       └─ rc.PutState/PutAccount/PutCode  ← 顺手记入 ReadContext（仅记首次冷读=初始值）
        └─ 返回 masterRWSetTxList（含 Deps/BlockID/签名）

阶段C  关 sniff，取回 ReadContext
   handler.StopCapture()           # 返回填充后的 RC，handler 恢复纯转发

阶段D  master 算哈希
   H_m = rwsetHash(masterRWSetTxList)   # 逐笔清空 Sign 后 canonical JSON -> sha256
   blockID = extractBlockID(masterRWSetTxList, blockNumber)

阶段E  注册待投票块
   pending[blockID] = {H_m, agreed=1(master 自身), voteCh}

阶段F  序列化 + 并发广播（此阶段才把数据发给 slave）
   rcBytes = readCtx.Marshal()
   并发 goroutine，每 slave 一路：
      ReplicateExec(blockID, txs, rcBytes, H_m, sourceShardID) ──▶ slave pool_rpc

阶段G  收票（与阶段F 的广播并发进行）
   collectVotes：
      select {
        voteCh ← slave Vote : hash==H_m 则 agreed++ 否则 disagreed++
        timer  : 超时 -> 中止
        stop
      }
      达成：agreed>=c -> committed=true；disagreed>=m-c+1 或超时 -> committed=false

阶段H  等所有广播 goroutine 结束
   bwg.Wait()

阶段I  按结果回推
   committed=true  -> pushback：逐笔 PutRWTx(masterRWSetTx, sourceShardID) ──▶ 源分片
   committed=false -> 不回推，记日志（块本轮不提交）
```

---

## 3. slave 侧顺序（`ReplicateExec` handler，每个 slave 独立并发）

```
① 收 ReplicateExec(blockID, txs, readContext, H_m)
② UnmarshalReadContext(readContext) ─▶ rc
③ handler.AttachReadContext(rc)        # activeReadCtx=rc, capture=false
④ ExecBlockOn(mode, self.Enclave, txs) ──▶ slave tee-enclave.ExecBlock
        │  enclave 顺序执行整块，状态请求回连 slave host:5006/5007：
        │   GetState/GetAccount/GetCode ──▶ handler（capture=false 分支）
        │       └─ 直接 rc.ServeState/ServeAccount/ServeCode 返回（不转发分片）
        │          缺失 key 返回空值（可能导致 hash 分歧 -> 不计票）
        └─ 返回 slaveRWSetTxList
⑤ handler.DetachReadContext()
⑥ H_s = rwsetHash(slaveRWSetTxList)    # 同样清空 Sign
⑦ Vote(blockID, H_s, ok=true) ──▶ master pool_rpc
⑧ return ack
```

master 的 `Vote` handler：按 `blockID` 查 `pending`，把票非阻塞推入 `voteCh`（阶段G 消费）。

---

## 4. 数据流顺序的 5 个关键约束（为什么是这个序）

1. **ReadContext 必须先于广播产生**：master 的 ExecBlock（阶段B）必须完整跑完、StopCapture（阶段C）拿到完整 RC 后，才能在阶段F 把 RC 发给 slave。否则 slave 没有初始状态可复执。

2. **slave 执行必须晚于 master 执行**：slave 的 ExecBlock（slave④）依赖 master 广播来的 ReadContext，所以 master 先算、slave 后算，二者天然错开一个完整块的时差。

3. **投票必须晚于 slave 执行**：slave 先 ExecBlock 产出 `slaveRWSetTxList`（slave④），才能算 H_s（slave⑥）并投票（slave⑦）。投的是"结果哈希"，不是预先同意。

4. **回推必须晚于达 c 票**：`PutRWTx`（阶段I）只在 `committed=true`（阶段G 达 c 票）后执行；回推的是 **master 自己签名的** `masterRWSetTxList`，slave 的 RWSetTx 仅用于算 H_s 比对、不回推。

5. **master 串行执行块**：单 worker 一次只处理一个块（阶段A~C 之间不重叠），保证 sniff 的 ReadContext 不会把两个块的状态冷读串到一起。并行度靠 m 个副本，不靠 master 并发。

---

## 5. 并发 vs 串行一览

| 环节 | 并发/串行 |
|---|---|
| master 处理多个块 | **串行**（单 worker，保 sniff 不串块） |
| master 广播给 m−1 slave | **并发**（每 slave 一 goroutine） |
| 各 slave 复执 | **并发**（独立进程/goroutine） |
| master 收票 | 与广播**并发**（select voteCh） |
| PutRWTx 逐笔回推 | 串行（committed 后顺序推） |

---

## 6. 数据载体与流向

| 数据 | 产生于 | 流向 | 用途 |
|---|---|---|---|
| `txs`（RLP） | shard | chain→master handler→master enclave（阶段B）；master→slave（阶段F ReplicateExec）→slave enclave（slave④） | 两端执行相同输入 |
| `ReadContext` | master 阶段B sniff 捕获 | master 内存→阶段F 序列化随 ReplicateExec→slave② 反序列化→slave③ 挂载 | slave 复执的初始状态源 |
| `H_m` | master 阶段D | master 内存（比对基准）；随 ReplicateExec 发给 slave（仅日志/自检） | 法定人数比对 |
| `H_s` | slave⑥ | slave→master（Vote） | 与 H_m 比对，一致则计票 |
| `masterRWSetTxList` | master 阶段B | 仅 master 持有；committed 后逐笔 PutRWTx 回源分片 | 回推分片的载荷 |
| `slaveRWSetTxList` | slave④ | 仅 slave 持有，算完 H_s 即弃 | 仅用于算 H_s，不回推 |

---

## 7. 单节点回退（m=1）

`processBlock` 开头判断 `m<=1 || slaves==0` -> 跳过 A~G，直接 `execAndPushback`：

```
ExecBlockOn（不 sniff、不捕获）──▶ 逐笔 PutRWTx
```

等价原单 enclave 行为。配置中删除 `enclave_pools` 段即触发此模式。

---

## 8. 失败/超时处理（学术验证范围）

- slave 复执失败（dial enclave 失败、ExecBlock 出错、hash 算失败）-> `Vote(blockID, "", ok=false)`（abstain），不计入 c，也不计入分歧。
- slave 缺失 key（ReadContext 未覆盖）-> 返回空值 -> 大概率 hash 分歧 -> `ok=true` 但 `H_s != H_m` -> 计入分歧。
- master 超时未收齐 c 票 -> `committed=false` -> 不回推（块本轮不提交，由分片侧 txpool 超时/人工排查）。
- 分歧票 ≥ `m−c+1`（不可能达 c）-> 提前中止。
- 无重试 / 无死信 / 无动态选主（超出学术验证范围）。
