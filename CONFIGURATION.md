# 配置说明文档（CONFIGURATION）

本文件**汇总** `sharding-evm-emulator` 项目中所有需要手工配置的位置，给出每个配置文件的路径、加载点（代码 `file:line`）、字段含义、默认值，以及**跨系统对齐约束**（最易踩坑的部分）。

> 运行/编译步骤见 [`BUILD_AND_RUN.md`](./BUILD_AND_RUN.md)，架构见 [`PROJECT_DOCUMENTATION.md`](./PROJECT_DOCUMENTATION.md)。本文只聚焦“配置什么、在哪配、改了会影响谁”。

---

## 1. 全景图

系统由 **3 个运行进程**组成，各自有独立配置文件，通过端口/CID 互联：

```
             ① SendTxs 交易注入                         ② PutTx 执行请求 
          ───────────────────────►                  ───────────────────────►
┌─────────────────────┐          ┌─────────────────────┐          ┌─────────────────┐
│ sharding-blockchain │          │      tee-host       │          │    tee-enclave   │
│  (分片链节点 x N)     │          │   (宿主 / 路由)      │          │  (enclave 内 EVM)│
│ node0: 12886+shardID│          │ enclave_server: 5005 │          │  listen: 50051   │
└─────────────────────┘          └─────────────────────┘          └─────────────────┘
          ◄───────────────────────                  ◄───────────────────────
       ④ 状态查询转发 / ⑤ RWSetTx 回推                  ③ 状态查询 (enclave -> tee-host)
```

- **上排 `►` = 左 -> 右**：① chain→tee-host、② tee-host→enclave
- **下排 `◄` = 右 -> 左**：④⑤ tee-host→chain、③ enclave→tee-host
- 每条链路都是**双向**，上下各画一条。③ 是 enclave 发起的状态查询，经 tee-host 转发到 shard（即 ④ 的方向），响应沿原路返回。

**数据流（5 条，端口均来自上述配置 / 硬编码）：**

| # | 流向 | 方法 | 端口 | 代码依据 |
|---|---|---|---|---|
| ① | chain -> tee-host | `SendTxs`（交易注入，`TxsRequest`） | tee-host `rpc.port`（17178） | 链侧 `rpcmodule.SendBlockTxsToTee`（`rpc_request.go:44`）-> `params.RpcEndPoint`；tee-host `chain_handler.SendTxs`（`chain_handler.go:57`） |
| ② | tee-host -> tee-enclave | `PutTx`（执行请求） | `enclave.tcp_port`（50051） | tee-host `request_enclave.PutTX`（`request_enclave.go:19`）；enclave `handler.PutTx`（`tee-enclave/handler/handler.go:50`） |
| ③ | **tee-enclave -> tee-host -> shard** | `GetState`/`GetAccount`/`GetCode`（状态查询） | 上行 `host_tcp`（5005）-> 转发 `12886+shardID` | enclave `request` backend（`tee-enclave/main.go:29`）-> tee-host `enclave_handler`（`enclave_handler.go:44/65/79`）-> `request_chain.GetState`（`request_chain.go:49`）-> shard `rpc_handler.GetState`（`handler.go:114`） |
| ④ | tee-host -> shard | 状态查询转发（③ 的后半段） | `12886+shardID` | `request_chain.GetState` -> `partition.GetShardEndpoint(addr)`（`partition.go:56`） |
| ⑤ | tee-host -> shard | `PutRWTx`（RWSetTx 回推到源分片） | `12886+shardID` | tee-host `request_chain.PutRWTx`（`request_chain.go:23`）-> `GetShardEndpointByShardID(shardID)`；shard `rpc_handler.PutRWTx`（`handler.go:75`） |

> ⚠️ **关键：状态查询由 tee-enclave 发起，tee-host 只做转发。** enclave 在 EVM 执行中需读状态时，把请求发给 tee-host 的 `enclave_server`（端口 5005），tee-host 再按 addr 路由转发到对应 shard 的查询 rpc（`12886+shardID`）。tee-host 自身不产生状态查询。

| 进程 | 配置文件 | 加载方式 | 是否必需 |
|---|---|---|---|
| sharding-blockchain | `sharding-blockchain/paramsConfig.json` | `params.ReadConfigFile()`（JSON） | ✅ 必需，缺失 `log.Fatal` |
| sharding-blockchain | `sharding-blockchain/ipTable.json` | `build.readIpTable()`（JSON） | ✅ 必需 |
| sharding-blockchain | `env.json` / `alloc.json` / `DatasetFile` | `core.PreDataLoader()`，路径由 paramsConfig 指定 | ✅ 必需（路径可改） |
| tee-host | `tee-host/config/config.yml` | viper（YAML），`-c` 可覆盖路径 | ✅ 必需 |
| tee-enclave | `tee-enclave/config/config.yml` | viper（YAML），`-c` 可覆盖路径 | ✅ 必需 |
| tee-host | `tee-host/config/partition_example.json` | `partition.LoadFromFile()`，可选 | ⚪ 可选 |

> `vsock-rpc-demo/`、`GNN/` 为独立 demo / 实验，**不在主链路**，本文不展开。

---

## 2. sharding-blockchain（链侧分片节点）

### 2.1 `paramsConfig.json`

- **路径**：`sharding-blockchain/paramsConfig.json`（相对模块根目录运行）
- **加载点**：`sharding-blockchain/params/global_config.go:95` `ReadConfigFile()`，由 `main.go:29` 启动时调用
- **结构定义**：`global_config.go:63-93` `globalConfig`

| 字段 | 默认值（代码） | 含义 |
|---|---|---|
| `ConsensusMethod` | `0` | 共识算法选择 `[0,4)`：CLPA_Broker / CLPA / Broker / Relay。仓库默认 `3`（Relay） |
| `PbftViewChangeTimeOut` | `10000` | PBFT view change 超时（ms） |
| `Block_Interval` | `5000` | 出块间隔（ms） |
| `BlockSize` | - | 每块最大交易数（mapstructure 映射到 `MaxBlockSize_global`） |
| `BlocksizeInBytes` | `20000` | 块体最大字节数 |
| `UseBlocksizeInBytes` | `0` | `1` 则按字节数衡量块大小 |
| `InjectSpeed` | `2000` | 交易注入速度（tx/s） |
| `TotalDataSize` | `160000` | 注入交易总数 |
| `TxBatchSize` | `16000` | supervisor 每批读取交易数 |
| `BrokerNum` | `10` | Broker 账户数（Broker/CLPA_Broker 用） |
| `DatasetFile` | `./selectedTxs_300K.csv` | 原始交易数据集路径。仓库默认 `./watermelon/txs.json` |
| `EnvFilePath` | `./env.json` | EVM 环境文件路径。仓库默认 `./watermelon/env.json` |
| `AllocFilePath` | `./alloc.json` | 预分配账户文件路径。仓库默认 `./watermelon/alloc.json` |
| `RpcEndPoint` | `localhost:17178` | **tee-host 的 RPC 地址**（链侧出站目标）。仓库默认 `121.89.95.133:17178`（远端），**本地联调须改 `127.0.0.1:17178`** |
| `Delay` / `JitterRange` / `Bandwidth` | `-1` / `-1` / - | 网络层延迟/抖动/带宽限制（`-1` 表示不限） |
| `ExpDataRootDir` | `expTest` | 实验数据输出根目录 |
| `EnableChallenge` | `0` | `1` = 链侧受理 challenge 检测提交（另需 tee-host `enclave_pools.challenge.enable: true`）；`0` = 关闭。与 `OccTimeoutEnabled` 同为 0/1 开关 |
| `OccTimeoutEnabled` | `0` | `1` = 启用 OCC 超时回滚（卡死 RWSetTx 强制 `reverted` + 强制解锁）；`0` = 关闭 |
| `OccTimeoutSec` | `30` | OCC 超时阈值（秒），应 ≥ 数个出块间隔，否则误杀在途事务 |
| `EnableGnnStats` | `0` | **GNN 配置分片开关**。`1` = 分片 0 收集每分片交易流 → 拉起 GNN（`run_epoch_allocation.py`）重算账户→分片分配 → 写回链路由；`0` = 保持 `Addr2Shard` 路由，零回归 |
| `GnnEpochLen` | `10000` | 触发一次 GNN 重新分配的区块间隔（每过 `GnnEpochLen` 个块重算一次） |
| `GnnScriptDir` | `../gnn-workload-drift` | `run_epoch_allocation.py` 所在目录 |
| `GnnPython` | `python3` | 拉起 GNN 脚本的解释器 |
| `GnnOutDir` | `../gnn-workload-drift/outputs` | GNN 输入/输出 CSV 的读写目录（分配方案读回链路由） |

> 注意：`paramsConfig.json` 里**没有**“链侧自身监听 tee-host 请求的端口”字段。`RpcEndPoint` 是出站目标（指向 tee-host），不是链侧监听口。链侧监听口见 §3.1 末尾的硬编码提示与 §8。
>
> GNN 开关说明：`EnableGnnStats` 与 `EnableChallenge`/`OccTimeoutEnabled` 一样是 0/1 开关，默认关（`0`）。关闭时链路由保持确定性 `Addr2Shard`（地址末 8 hex mod shard_num），不引入 GNN；开启后由分片 0 在每 `GnnEpochLen` 个块触发一次离线 GNN 重算，把新的账户→分片映射写回链路由以降低跨分片率。`GnnScriptDir`/`GnnPython`/`GnnOutDir` 仅在 `EnableGnnStats=1` 时生效。

### 2.2 `ipTable.json`

- **路径**：`sharding-blockchain/ipTable.json`
- **加载点**：`sharding-blockchain/build/build.go:15` `readIpTable("./ipTable.json")`，写入 `params.IPmap_nodeTable`
- **结构**：`shardID -> nodeID -> "ip:port"`（**PBFT 节点间 P2P 通信地址**），特殊键 `2147483647` 为 supervisor

```json
{
  "0": { "0": "127.0.0.1:32217", "1": "127.0.0.1:32227", "2": "127.0.0.1:32237", "3": "127.0.0.1:32247" },
  "1": { "0": "127.0.0.1:32317", ... },
  ...
  "2147483647": { "0": "127.0.0.1:38800" }
}
```

- 启动时校验：`shardNum ≤ len(ipMap)-1`、每分片 `nodeNum ≤ len(ipMap[shardID])`，不符则 `log.Panicf`（`build.go:20-27`）
- `supervisor` 地址取自 `ipMap[SupervisorShard][0]`（`build.go:17`）
- ⚠️ `ipTable.json` 里的端口（`322xx`/`38800`）**只是节点间 P2P 端口**，**不含** tee-host 用的查询 rpc 端口（`1288x`）。后者见 §3.1 末尾与 §8。

### 2.3 `env.json` / `alloc.json` / 数据集

- **加载点**：`sharding-blockchain/chain/blockchain.go:210` `core.PreDataLoader(params.AllocFilePath)`（同时加载 env 与 alloc）
- **路径不是固定的**：由 `paramsConfig.json` 的 `EnvFilePath` / `AllocFilePath` / `DatasetFile` 决定
- `env.json`：EVM 运行环境（coinbase / gasLimit / number / timestamp / baseFee …）
- `alloc.json`：创世预分配账户（地址 -> balance/code/nonce，含部署的合约字节码）
- 仓库默认三者都指向 `./watermelon/` 目录

---

## 3. tee-host（TEE 宿主 / 路由）

### 3.1 `tee-host/config/config.yml`

- **路径**：`tee-host/config/config.yml`（默认 `./config/config.yml`，`-c`/`--config` 可覆盖，见 `tee-host/main/cmd/start.go:106`）
- **加载点**：`tee-host/module/conf/conf.go:106` `initLocal()` -> viper 反序列化到 `GlobalConfig`，缺失项由 `applyEnclaveDefaults`（`conf.go:159`）/ `applyShardingDefaults`（`conf.go:143`）补默认值

#### `rpc` 段 -- tee-host 对外 RPC（收链侧 ① SendTxs）

| 字段 | 默认 | 含义 / 加载点 |
|---|---|---|
| `rpc.port` | `17178` | chain_server 监听端口，绑定于 `module/server/chain_server/rpcserver.go:197` `0.0.0.0:<port>`。须与 `paramsConfig.json: RpcEndPoint` 一致 |
| `rpc.max_send_msg_size` | `10`（M） | gRPC 最大发送 |
| `rpc.max_recv_msg_size` | `10`（M） | gRPC 最大接收 |
| `rpc.restful.max_resp_body_size` | `10`（M） | RESTful 响应体上限 |

#### `enclave` 段 -- tee-host ↔ tee-enclave 通信（② PutTx 下行 / ③ 状态查询上行）

| 字段 | 默认 | 含义 |
|---|---|---|
| `enclave.mode` | `tcp` | 传输方式 `tcp`（普通环境）/ `vsock`（Nitro Enclave），两端须一致 |
| `enclave.tcp_host` / `tcp_port` | `127.0.0.1` / `50051` | host->enclave（② PutTx）：TCP 模式下 enclave 地址/端口，等于 tee-enclave `tcp_listen` |
| `enclave.vsock_cid` / `vsock_port` | `4` / `50051` | host->enclave：vsock 模式下 enclave 的 CID/端口 |
| `enclave.server_tcp_host` / `server_tcp_port` | `0.0.0.0` / `5005` | enclave_server：TCP 模式监听地址，**收 enclave ③ 上行的状态查询**，等于 tee-enclave `host_tcp` |
| `enclave.server_vsock_port` | `5005` | enclave_server：vsock 模式监听端口 |

#### `sharding` 段 -- 分片路由（③ 转发 / ⑤ RWSetTx 回推 到 shard）

tee-host 把 enclave ③ 上行的状态查询按 addr 路由到对应分片，把 ⑤ RWSetTx 按源 shardID 回推到源分片，二者都打到 shard 的查询 rpc（`12886+shardID`）。

| 字段 | 默认 | 含义 / 加载点 |
|---|---|---|
| `sharding.shard_num` | `1`（缺省兜底） | 分片总数。**应与链侧 `ipTable.json` 分片数一致** |
| `sharding.shard_endpoints` | `["127.0.0.1:12886"]`（缺省兜底） | `shardID -> "ip:port"`，指向各分片查询 rpc_server。加载于 `start.go:127` `partition.GlobalMap.SetShards()` |
| `sharding.partition_file` | `""` | 可选：显式 `addr->shardID` 的 JSON 路径，覆盖默认 Addr2Shard 划分。加载于 `start.go:131` `LoadFromFile()` |

> 默认路由算法 `Addr2Shard`：地址末 8 个 hex 字符 `mod shard_num`，与链侧 `utils.Addr2Shard` 一致（`tee-host/module/partition/partition.go:39`）。

> ⚠️ **链侧监听端口是硬编码，无配置项。** `shard_endpoints` 指向的 `12886+shardID` 在链侧**不是从任何配置文件读的**，而是写死在 `sharding-blockchain/build/build.go:69` `rpc_server.NewRpcServer(12886 + int(sid))`（每分片 node0 启动）。`ipTable.json` 与 `paramsConfig.json` 都不含此端口。因此：
> - 想改链侧查询 rpc 端口 -> **只能改 `build.go:69` 代码**，并同步改本段 `shard_endpoints`；
> - `shard_endpoints[i]` 必须等于 `12886 + i`，否则 ③/⑤ 连不上对应分片（详见 §7、§8）。

---

## 4. tee-enclave（enclave 内 EVM 执行）

### 4.1 `tee-enclave/config/config.yml`

- **路径**：`tee-enclave/config/config.yml`（默认 `./config/config.yml`，`-c` 可覆盖，见 `tee-enclave/main.go:18`）
- **加载点**：`tee-enclave/conf/conf.go` `Load()`，viper 反序列化到 `EnclaveServerConfig`，缺省补默认值
- **结构定义**：`tee-enclave/conf/conf.go`

| 字段 | 默认 | 含义 |
|---|---|---|
| `mode` | `tcp` | 传输方式 `tcp` / `vsock`（同时驱动自身监听与取状态后端），须与 tee-host `enclave.mode` 一致 |
| `tcp_listen` | `0.0.0.0:50051` | 自身 ② PutTx：TCP 模式监听地址，等于 tee-host `enclave.tcp_host:tcp_port` |
| `vsock_port` | `50051` | 自身 ② PutTx：vsock 模式监听端口 |
| `host_tcp` | `127.0.0.1:5005` | ③ 状态查询：enclave->tee-host（enclave_server）的 TCP 对端地址，等于 tee-host `enclave.server_tcp_host:server_tcp_port` |
| `host_vsock_cid` | `4` | ③ 状态查询：vsock 模式下 tee-host 的 CID |
| `host_vsock_port` | `5005` | ③ 状态查询：vsock 模式下 tee-host 的 enclave_server 端口 |

> `mode` 同时决定两条链路：① tee-host->enclave 的 PutTx 监听；③ enclave->tee-host 的状态查询后端（`tee-enclave/main.go:29-35` `request.SetBackend`）。**两端 `mode` 必须一致。**

---

## 5. 可选：`tee-host/config/partition_example.json`

- **加载点**：仅当 `config.yml` 的 `sharding.partition_file` 指向它时才加载（`start.go:130`）
- **格式**：`{ "<addrHex>": <shardID>, ... }`

```json
{
  "0x0000000000000000000000000000000000000000": 0,
  "0x1111111111111111111111111111111111111111": 0
}
```

- 用途：当默认 `Addr2Shard` 划分不符合需求时，显式指定某些地址归属的分片（覆盖默认）。

---

## 6. ⭐ 手工配置清单（按场景）

### 场景 A：本地单机联调（最常用）

| # | 文件 | 改什么 | 改成 |
|---|---|---|---|
| 1 | `sharding-blockchain/paramsConfig.json` | `RpcEndPoint` | `127.0.0.1:17178`（原为远端 IP） |
| 2 | `tee-host/config/config.yml` | `enclave.mode` | `tcp` |
| 3 | `tee-enclave/config/config.yml` | `mode` | `tcp` |
| 4 | `tee-host/config/config.yml` | `sharding.shard_num` / `shard_endpoints` | 与 `ipTable.json` 分片数、`build.go` 的 `12886+shardID` 对齐 |

> 其余端口若都用默认值（50051 / 5005 / 17178）且本机起，可不改。

### 场景 B：多机部署

1. `ipTable.json`：把每个节点的 `ip:port` 改成各机器真实 IP（不能用 `127.0.0.1`）。
2. `paramsConfig.json` 的 `RpcEndPoint`：指向运行 tee-host 的机器 `IP:17178`。
3. `tee-host/config/config.yml`：
   - `enclave.tcp_host`：改成 tee-enclave 所在机器 IP。
   - `sharding.shard_endpoints`：改成各分片 node0 所在机器 `IP:(12886+shardID)`。
4. `tee-enclave/config/config.yml` 的 `host_tcp`：改成 tee-host 所在机器 `IP:5005`。

### 场景 C：切换到 vsock（Nitro Enclave 生产环境）

1. tee-host `config.yml`：`enclave.mode: vsock`，按实际 enclave CID 设 `enclave.vsock_cid`。
2. tee-enclave `config.yml`：`mode: vsock`，按 host CID 设 `host_vsock_cid`。
3. 两端重启。无需环境变量。

---

## 7. ⭐ 跨系统对齐约束（易踩坑）

这些约束**不在单一文件内**，配错会导致路由失败/连不上，且报错不明显：

| 约束 | 位置 A | 位置 B | 说明 |
|---|---|---|---|
| tee-host RPC 端口 | `paramsConfig.json: RpcEndPoint` | `tee-host/config.yml: rpc.port` | 链侧 ① SendTxs 发往 tee-host，二者 `host:port` 必须一致（默认 `17178`） |
| host->enclave PutTx | `tee-host: enclave.tcp_host:tcp_port` | `tee-enclave: tcp_listen` | tee-host 连 enclave 的地址 = enclave 自身监听地址（默认 `127.0.0.1:50051`） |
| enclave->host 状态查询 | `tee-enclave: host_tcp` | `tee-host: enclave.server_tcp_host:server_tcp_port` | enclave ③ 回连 host 的地址 = tee-host enclave_server 监听地址（默认 `127.0.0.1:5005`） |
| 通信模式 | `tee-host: enclave.mode` | `tee-enclave: mode` | 两端必须同为 `tcp` 或同为 `vsock` |
| 分片查询端口 | `tee-host: sharding.shard_endpoints[i]` | `sharding-blockchain/build/build.go:69` `12886+shardID` | 链侧查询 rpc 端口**硬编码** `12886+shardID`，tee-host 的 endpoints 必须对齐（如 shard2 -> `127.0.0.1:12888`）。③ 状态查询转发与 ⑤ RWSetTx 回推都走此端口 |
| 分片数 | `tee-host: sharding.shard_num` | `ipTable.json` 分片数 / 启动 `-S` | 三者一致，否则路由越界返回空 |
| 显式分片映射（可选） | `tee-host: sharding.partition_file` | 链侧 PartitionMap 语义 | 若用，JSON 格式须为 `{addr: shardID}`，且 shardID 在 `[0, shard_num)` 内 |

---

## 8. 硬编码项（不在配置文件，需改代码）

| 项 | 位置 | 说明 |
|---|---|---|
| **分片查询 RPC 端口 `12886 + shardID`** | `sharding-blockchain/build/build.go:69` | **链侧监听 tee-host 请求（③ 状态查询 / ⑤ RWSetTx）的端口，无配置项，写死在代码。** 每分片 node0 启动此 rpc_server。**改它必须同步改 tee-host `shard_endpoints`**，否则 tee-host 连不上 |
| 仅 node0 提供查询 rpc | `build.go:68` `if nid == 0` | 设计如此（状态经 PBFT 复制，副本一致） |
| supervisor 节点 ID | `build.go:54` `initConfig(123, ...)` | supervisor 固定用占位 ID `123` |
| `ExpDataRootDir` 子路径 | `global_config.go:42-44` | `result/`、`log`、`database/` 拼接于 `ExpDataRootDir` |

> 总结：tee-host 侧（发）的端口是**配置驱动**（`shard_endpoints`），链侧（收）的端口是**代码硬编码**（`build.go:69`），两边只靠“`12886+shardID`”约定对齐，没有共享配置源--这是当前最大的配置不对称点。

---

## 9. enclave pool 配置（每分片 master-slave 复执 + 投票）

> 设计详见 [`ENCLAVE_POOL_DESIGN.md`](./ENCLAVE_POOL_DESIGN.md)。本节聚焦"配什么、在哪配"。

每个 shard 对应一个 **enclave pool**，pool 内 `m` 个节点（1 master + m−1 slave）。master 执行块并捕获 `ReadContext`，广播给 slave 复执；slave 复执后投票；master 收齐 `c` 票一致才回推分片。**一个 tee-host 进程 = pool 内一个节点**，由 `enclave_pools.self` 指定身份。

配置文件：`tee-host/config/config.yml` 的 `enclave_pools` 段（加载点 `module/conf/conf.go` `applyEnclavePoolsDefaults`）。

```yaml
enclave_pools:
  mode: tcp                  # pool 内 host 间通信：tcp | vsock（默认 tcp）
  quorum: 2                  # c：法定人数（含 master）。缺省=⌊m/2⌋+1；强 BFT 取 ⌈2m/3⌉+1
  timeout_sec: 5             # master 等票超时（秒），缺省 5
  self:                      # 本进程身份：pools[self.shard_id][self.node_id]
    shard_id: 0
    node_id: 0
  pools:                     # index = shardID，每元素是该分片 pool 的节点列表（m 个）
    -                        # shard 0 pool（m=3）
      - role: master
        pool_rpc: "127.0.0.1:17100"   # 本节点收 ReplicateExec/Vote 的 gRPC 地址
        enclave:                       # 本节点 tee-enclave 端点
          tcp_host: 127.0.0.1
          tcp_port: "50051"
      - role: slave
        pool_rpc: "127.0.0.1:17101"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50052" }
      - role: slave
        pool_rpc: "127.0.0.1:17102"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50053" }
```

### 字段含义

| 字段 | 含义 | 默认 |
|---|---|---|
| `mode` | pool 内 host 间通信方式（`ReplicateExec`/`Vote`） | `tcp`（pool 内传输当前仅实现 tcp） |
| `quorum` | `c`：法定人数（含 master 自身 1 票）。一致票 ≥ c 才回推 | `⌊m/2⌋+1`（诚实多数） |
| `timeout_sec` | master 等票超时；超时/分歧过多则中止、不回推 | `5` |
| `self.shard_id` / `self.node_id` | 本进程在 `pools` 中的位置 → 决定角色（master/slave）、监听 `pool_rpc`、本节点 enclave 端点 | `(0, 0)` |
| `pools[shardID]` | 该分片 pool 的节点列表；`role=master` 的节点为该 pool 主，其余为 slave | — |
| `pools[i][j].pool_rpc` | 该节点收 pool 内 RPC 的 `ip:port`（master 收 Vote，slave 收 ReplicateExec） | — |
| `pools[i][j].enclave` | 该节点 tee-enclave 端点（`tcp_host`/`tcp_port` 或 `vsock_cid`/`vsock_port`）；缺省字段从旧 `enclave` 块继承 | — |

### 角色与端口（单机多进程部署）

每个节点是**独立 tee-host 进程**（config 的 `self` 不同），各占独立端口：

| 角色 | tee-host `rpc.port`（收 SendTxs） | `enclave.server_tcp_port`（enclave 回连取状态） | `pool_rpc`（pool 内 RPC） | tee-enclave `listen` |
|---|---|---|---|---|
| master | 17178 | 5005 | 17100 | 50051 |
| slave 1 | 17179 | 5006 | 17101 | 50052 |
| slave 2 | 17180 | 5007 | 17102 | 50053 |

- **master 的 `enclave_server`（5005）转发状态到 shard**；**slave 的 `enclave_server`（5006/5007）从 ReadContext 应答**（不转发分片）。
- master 收到 `SendTxs`（来自 chain）才处理；slave 的 `rpc.port` 不应被 chain 路由（误路由时 `SendTxs` 返回 `Success:false`）。
- chain 侧 `SendBlockTxsToTee` 的 `RpcEndPoint` 须指向 **master** 的 `rpc.port`（17178）。

### 单节点回退

删除 `enclave_pools` 段（或 `pools` 为空）→ 自动退化为 `m=1, c=1`（仅 master，无 slave、不捕获 ReadContext、不投票），等价原单 enclave 行为，不破坏存量配置。

### 一键启动

`scripts/start_enclave_pool.sh` 编译并拉起 shard 0 的 3 节点 pool（1 master + 2 slave，各 1 个 tee-enclave）：

```bash
bash scripts/start_enclave_pool.sh          # 起全部 6 个进程（3 tee-host + 3 tee-enclave）
bash scripts/start_enclave_pool.sh build    # 仅编译
```

node0 直接用 `tee-host/config/config.yml`（master）；node1/node2 由脚本从 config.yml 派生（覆盖 `rpc.port`/`server_tcp_port`/`enclave.tcp_port`/`self.node_id`）。tee-enclave 用新增的 `-listen`/`-host` flag 覆盖监听/回连地址（执行行为不变，见下）。

### 新增命令行参数

tee-enclave 增加（`tee-enclave/main.go`，可选，便于多实例）：

| 参数 | 默认 | 含义 |
|---|---|---|
| `-listen` | 空（用配置） | 覆盖 `tcp_listen`，如 `0.0.0.0:50052` |
| `-host` | 空（用配置） | 覆盖 `host_tcp`（回连的 tee-host enclave_server），如 `127.0.0.1:5006` |

tee-host 仍用 `-c` 指定配置文件（每节点一份，`self` 不同）。

---

## 10. 命令行参数

### sharding-blockchain（`main.go:32-40`）

| 参数 | 短 | 默认 | 含义 |
|---|---|---|---|
| `--shardNum` | `-S` | `params.ShardNum`（4） | 分片总数 |
| `--nodeNum` | `-N` | `params.NodesInShard`（4） | 每分片节点数 |
| `--shardID` | `-s` | `-1`（必填） | 本节点所属分片 `[0, shardNum)` |
| `--nodeID` | `-n` | `-1`（必填） | 本节点 ID `[0, nodeNum)` |
| `--supervisor` | `-c` | `false` | 是否以 supervisor 启动 |
| `--gen` | `-g` | `false` | 生成批处理脚本（配合 `ipTable.json`） |
| `--shellForExe` | `-f` | `false` | `-g` 时为可执行文件生成脚本（否则为 `go run`） |

### tee-host / tee-enclave

| 参数 | 短 | 默认 | 含义 |
|---|---|---|---|
| `--config` | `-c` | `./config/config.yml` | 指定配置文件路径（覆盖默认） |

---

## 11. 速查：改一个东西，要动哪些文件

| 你想做的 | 改哪里 |
|---|---|
| 调 tee-host 对外 RPC 端口 | `tee-host/config/config.yml: rpc.port` **+** `paramsConfig.json: RpcEndPoint`（保持一致） |
| 调链侧节点间 P2P 端口 | `sharding-blockchain/ipTable.json` |
| 调链侧分片查询 RPC 端口（收 tee-host） | **改代码 `build.go:69`（`12886+shardID`）** + tee-host `sharding.shard_endpoints` 对齐（无配置文件可改） |
| 调 host↔enclave 端口 | tee-host `enclave.*` **+** tee-enclave `tcp_listen` / `host_tcp`（两两对齐） |
| 切 tcp / vsock | tee-host `enclave.mode` **+** tee-enclave `mode`（同时改） |
| 改分片数 | `ipTable.json` **+** 启动 `-S` **+** tee-host `sharding.shard_num` + `shard_endpoints` |
| 用显式 addr->分片映射 | tee-host `sharding.partition_file` 指向一个 `{addr: shardID}` JSON |
| 改出块间隔/注入速度/数据集 | `paramsConfig.json`（`Block_Interval` / `InjectSpeed` / `DatasetFile` 等） |
| 换合约 / 创世账户 | `alloc.json`（路径由 `paramsConfig.json: AllocFilePath` 指定） |
| 启 enclave pool（复执+投票） | tee-host `enclave_pools`（`self` 定角色、`pools` 定拓扑、`quorum` 定 c）；每节点一份配置；详见第 9 节 |
| 改 pool 法定人数 / 超时 | tee-host `enclave_pools.quorum` / `enclave_pools.timeout_sec` |
| 改 pool 内 RPC 端口 | tee-host `enclave_pools.pools[i][j].pool_rpc`（master 收 Vote、slave 收 ReplicateExec） |
| 启 GNN 配置分片 | `paramsConfig.json`：`EnableGnnStats=1`（默认关）；按需调 `GnnEpochLen` / `GnnScriptDir` / `GnnPython` / `GnnOutDir`。开启后分片 0 每 `GnnEpochLen` 块触发 `run_epoch_allocation.py` 重算账户→分片映射并写回链路由；关闭则保持 `Addr2Shard` |
