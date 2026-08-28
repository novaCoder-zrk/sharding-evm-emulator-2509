# 编译与运行文档

本文档说明 `sharding-evm-emulator`（Symphony）各子目录（Go 模块）的编译与运行方式，以及端到端联调步骤。英文版见 [`BUILD_AND_RUN_EN.md`](./BUILD_AND_RUN_EN.md)；组件说明见 [`COMPONENTS.md`](./COMPONENTS.md)。

所有命令默认在对应模块目录下执行（配置文件多为相对路径）。

环境：Go 1.23+（仓库使用 `go1.23.7`，linux/amd64）；demo 另需 Python 3 与 `solc`（仅重新生成资产时）。

---

## 1. 系统概览

系统由 6 个 Go 模块组成，通过 `go.mod` 的 `replace` 指令相互引用本地目录：

| 目录 | go.mod module | 作用 | geth 来源（replace） | 其它 replace |
|---|---|---|---|---|
| `sharding-blockchain` | `blockEmulator` | 分片区块链主链（PBFT 节点 + supervisor） | `../sharding-evm` | `tee-host => ../tee-host` |
| `tee-host` | `tee-host` | TEE ↔ 分片 通信代理 + enclave pool + challenge | 无（见 §5 注意事项） | — |
| `tee-enclave` | `tee-enclave` | TEE 内无状态 EVM 执行引擎 | `../enclave-evm` | `tee-host => ../tee-host` |
| `enclave-evm` | `github.com/ethereum/go-ethereum` | 改造版 geth（供 enclave 使用） | — | `tee-host => ../tee-host` |
| `sharding-evm` | `github.com/ethereum/go-ethereum` | 改造版 geth（供主链使用，识别跨分片合约交易） | — | — |
| `vsock-rpc-demo` | `vsock-rpc` | vsock 通信示例工程 | — | — |

> `enclave-evm` 与 `sharding-evm` 是两份独立的改造版 geth，分别作为 `tee-enclave` 和 `sharding-blockchain` 的 EVM 库（通过 replace 引入），一般不单独运行为可执行程序。

### 端口与角色一览

| 端口 | 协议 | 归属 | 用途 |
|---|---|---|---|
| `17178` | TCP | tee-host `chain_server` | 接收 sharding-blockchain 的 `SendTxs`（整块 CSCTxs） |
| `5005`  | TCP / vsock | tee-host `enclave_server` | 供 enclave 回连 host（状态转发等）；模式由 `config.yml` 的 `enclave.mode` 决定 |
| `50051` | TCP / vsock | tee-enclave | 接收 tee-host 的 `PutTx`；两端各自 `config.yml` 的 `mode` 决定 tcp 或 vsock |
| `17100+` | TCP | tee-host `pool_rpc` | enclave pool 内 master↔slave 通信（pool 版） |
| `12886` | TCP | sharding-blockchain `rpc_server` | 接收 tee-host 的 `PutRWTx` / `GetState` / `GetAccount` / `GetCode`（+shardID） |
| `32217/32227/32317/32327` | TCP | sharding-blockchain PBFT 节点（demo 2 分片） | 节点间共识通信 |
| `38800` | TCP | sharding-blockchain supervisor | 监督节点 |

> tee-host 的 `request_chain.PutRWTx` 在传统单 enclave 路径下曾硬编码 `localhost:12886`；**当前 pool 路径**（`chain_server.SendTxs → enclave_pool.Submit → PoolExecutor`）会把 `SourceShardID` 一路透传到 `PutRWTx`，回推到正确分片。`tx_consumer`（旧路径）已废弃。

---

## 2. sharding-blockchain（主分片链）

模块名 `blockEmulator`，入口 `main.go`，使用 `github.com/spf13/pflag` 解析参数。

### 2.1 配置文件（均在 `sharding-blockchain/` 目录下，相对路径）

| 文件 | 说明 |
|---|---|
| `paramsConfig.json` | **必需**（被 gitignore，本地需自备）。启动时 `params.ReadConfigFile()` 读取；缺失会 `log.Fatal`。含共识参数、数据集路径、`RpcEndPoint`/`TeeRpcEndPoints`、`EnableChallenge`、`OccTimeoutEnabled`/`OccTimeoutSec` 等 |
| `ipTable.json` | 分片→节点→`ip:port` 映射表。`-g` 生成批处理与节点启动均依赖它 |
| `env.json` / `alloc.json` | EVM 环境 / 预分配账户。实际路径由 `paramsConfig.json` 的 `EnvFilePath`、`AllocFilePath` 指定 |
| `DatasetFile` | 原始交易数据集，路径在 `paramsConfig.json` 中 |

> 跑 demo 所需的 `paramsConfig.json` 关键字段（demo 脚本会自动设置前两项，其余需本地保持）：
> ```json
> "RpcEndPoint": "127.0.0.1:17178",
> "TeeRpcEndPoints": ["127.0.0.1:17178", "127.0.0.1:17188"],
> "DatasetFile": "../scripts/demo/gen/txs.json",
> "AllocFilePath": "../scripts/demo/gen/alloc.json",
> "EnableChallenge": 0,
> "OccTimeoutEnabled": 0,
> "OccTimeoutSec": 30
> ```
> 单分片联调用 `RpcEndPoint`；多分片 pool demo 用 `TeeRpcEndPoints`（下标=shardID 指向各分片 pool major）。

`ipTable.json` 结构示例（shard 0 的 4 个节点 + supervisor）：
```json
{
  "0": { "0": "127.0.0.1:32217", "1": "127.0.0.1:32227", "2": "127.0.0.1:32237", "3": "127.0.0.1:32247" },
  "2147483647": { "0": "127.0.0.1:38800" }
}
```

### 2.2 命令行参数（`main.go`）

| 参数 | 含义 |
|---|---|
| `-S` / `--shardNum` | 分片总数 |
| `-N` / `--nodeNum` | 每分片节点数 |
| `-s` / `--shardID` | 本节点所属分片 ID，范围 `[0, S)`；supervisor 模式下不用 |
| `-n` / `--nodeID` | 本节点 ID，范围 `[0, N)`；supervisor 模式下不用 |
| `-c` / `--supervisor` | 是否以 supervisor 身份启动 |
| `-g` / `--gen` | 生成批处理脚本（`.sh`/`.bat`）后退出 |
| `-f` / `--shellForExe` | 仅在 `-g` 时生效：为可执行文件生成脚本（否则为 `go run` 生成） |

### 2.3 编译

```bash
cd sharding-blockchain
go build -o bc .          # 产出可执行文件 bc
# 或直接 go run（见下）
```

> 首次编译会拉取并编译 `sharding-evm`（整份 geth）与 `tee-host`，耗时较长。

### 2.4 生成批处理脚本

```bash
cd sharding-blockchain
go run main.go -g -S 1 -N 4          # 读取 ipTable.json 生成 go run 版脚本
go run main.go -g -S 1 -N 4 -f       # 生成可执行文件版脚本
```
或直接：`bash gen_config.sh`（内容即 `go run main.go -g -S 1 -N 4`）。

### 2.5 运行

**方式 A：脚本一键启动（推荐）**
```bash
cd sharding-blockchain
bash run.sh        # 后台启动 4 个 PBFT 节点 + 1 个 supervisor，日志写入 1.log..5.log，PID 存入 command_N.pid
```
`run.sh` 实际执行：
```bash
go run main.go -n 0 -N 4 -s 0 -S 1
go run main.go -n 1 -N 4 -s 0 -S 1
go run main.go -n 2 -N 4 -s 0 -S 1
go run main.go -n 3 -N 4 -s 0 -S 1
go run main.go -c    -N 4 -S 1     # supervisor
```

**方式 B：后台并行启动**
```bash
bash "complie_run_IpAddr=127_0_0_1.sh"   # 与 run.sh 等价，但用 & 后台并行
```

**方式 C：单节点手动启动**
```bash
go run main.go -n 0 -N 4 -s 0 -S 1    # 启动 shard0 的 node0
go run main.go -c -N 4 -S 1           # 启动 supervisor
```

### 2.6 停止

```bash
cd sharding-blockchain
bash kill.sh        # 按端口 32217/32227/32237/32247/38800 杀进程
```
（`kill.sh` 通过 `lsof -ti:$port` 查杀监听对应端口的进程。）

### 2.7 demotools（辅助工具）

```bash
cd sharding-blockchain
go run ./demotools/tee_registry -endpoint 127.0.0.1:12886 -operators ../scripts/demo/registry_operators.json -shards 2
# 跑 enclave 注册/质押/Commit-Reveal demo（需分片已起，见 demo §7）

go run ./demotools/verify_assets ../scripts/demo/gen
# 进程内、无网络验证 demo 资产（alloc/txs/meta）正确性
```

---

## 3. tee-host（TEE 通信代理）

模块名 `tee-host`，入口 `main/main.go`（cobra 命令 `start`）。启动顺序：`initPartition` → `enclave_pool.InitFromConfig+Start` → `chainServer.Start` → `enclaveServer.Start`。拉起两个 gRPC server：
- `chain_server`（TCP `rpc.port`，默认 17178）：接收 sharding-blockchain 的 `SendTxs`，调 `enclave_pool.Submit`。
- `enclave_server`（`5005`）：供 enclave 回连；监听方式（TCP/vsock）由配置决定；`verify_merkle=true` 时同 handler 再注册 `EnclaveProofRpc`。

### 3.1 配置文件

`tee-host/config/config.yml`：
```yaml
rpc:
  port: 17178            # chain_server 监听端口（须与 sharding-blockchain 的 RpcEndPoint/TeeRpcEndPoints 一致）
  restful:
    max_resp_body_size: 10
  max_send_msg_size: 10  # 单位 M
  max_recv_msg_size: 10
contract:
  contract_name: documentStore

# tee-host ↔ tee-enclave 通信配置
enclave:
  mode: tcp                       # 传输方式：tcp | vsock
  tcp_host: 127.0.0.1             # host->enclave TCP：enclave 地址
  tcp_port: "50051"               # host->enclave TCP：enclave 端口
  vsock_cid: 4                    # host->enclave vsock：enclave CID
  vsock_port: 50051               # host->enclave vsock：enclave 端口
  server_tcp_host: 0.0.0.0        # enclave_server TCP：监听 host
  server_tcp_port: 5005           # enclave_server TCP：监听端口
  server_vsock_port: 5005         # enclave_server vsock：监听端口

# 分片路由配置
sharding:
  shard_num: 2
  shard_endpoints:
    - "127.0.0.1:12886"           # shard 0, node0
    - "127.0.0.1:12887"           # shard 1, node0
  partition_file: ""              # 空 = 按 Addr2Shard（地址末 8 hex mod shard_num）
  verify_merkle: false            # true = 开启跨分片读取 Merkle proof 认证（论文 §IV-B2）

# enclave pool 拓扑（无此段 => 单节点回退 m=1,c=1，等价单 enclave 行为）
enclave_pools:
  mode: tcp
  quorum: 2                       # c=2：major + guardian 全体同意
  timeout_sec: 15
  challenge:
    enable: false                 # true = 开启四种 challenge 检测（论文 §IV-C2，另需链侧 EnableChallenge=1）
    vote_timeout_sec: 15
    liveness_timeout_sec: 16
    stale_slack_blocks: 8
  self:
    shard_id: 0
    node_id: 0                    # pools[shard_id][node_id]，node_id=0 为 major
  pools:
    -                             # shard 0 pool（major + guardian）
      - role: master
        pool_rpc: "127.0.0.1:17100"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50051" }
      - role: slave
        pool_rpc: "127.0.0.1:17101"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50052" }
```

demo 专用配置：`config_demo.yml`（单 enclave，2 分片）、`config_demo_pool_s{0,1}_{major,guard}.yml`（pool 版，每分片 major+guardian）。详见 `scripts/demo/README.md`。

### 3.2 与 enclave 的通信方式（配置驱动）

| 配置项 | 默认值 | 说明 |
|---|---|---|
| `enclave.mode` | `tcp` | `tcp`（普通环境）或 `vsock`（enclave 环境） |
| `enclave.tcp_host` / `tcp_port` | `127.0.0.1` / `50051` | host→enclave：TCP 模式下 enclave 地址/端口 |
| `enclave.vsock_cid` / `vsock_port` | `4` / `50051` | host→enclave：vsock 模式下 enclave CID/端口 |
| `enclave.server_tcp_host` / `server_tcp_port` | `0.0.0.0` / `5005` | enclave_server：TCP 模式监听地址 |
| `enclave.server_vsock_port` | `5005` | enclave_server：vsock 模式监听端口 |

> `mode=tcp` 时，`enclave_server` 监听 TCP `server_tcp_port`（默认 5005），无需 vsock 设备，普通主机即可启动。`mode=vsock` 时两端走 vsock（生产 Nitro Enclave）。

### 3.3 编译

```bash
cd tee-host
make build        # 产出可执行文件 tee-host/tee-host（带 git/构建时间 ldflags）
# 等价于：cd main && go build -ldflags '...' -o ../tee-host ./
```

### 3.4 运行

```bash
cd tee-host
bash run.sh
# 等价于：./tee-host start -c ./config/config.yml
```

通信方式由 `config.yml` 的 `enclave.mode` 决定，无需环境变量。切换到 vsock 只需把 `mode` 改为 `vsock` 后重启。

---

## 4. tee-enclave（TEE 内执行引擎）

模块名 `tee-enclave`，入口 `main.go`（模块根）。启动时读取 `config/config.yml` 决定监听方式（tcp/vsock），生成签名密钥对，拉起 gRPC server 接收 tee-host 的 `PutTx`，内部用 `enclave-evm` 执行交易并返回签名后的 `RWSetTx`。

### 4.1 配置文件

`tee-enclave/config/config.yml`：
```yaml
# mode: tcp（普通环境验证）| vsock（enclave 环境验证）
mode: tcp                       # 传输方式：tcp | vsock
tcp_listen: "0.0.0.0:50051"     # mode=tcp 时监听地址
vsock_port: 50051               # mode=vsock 时监听端口
verify_merkle: false            # true = 执行中逐项验证跨分片读取的 Merkle proof（VERIFY_MERKLE=1 注入）
```
缺省项由 `conf.Load` 补默认值。可用 `-c` 指定其它配置路径。

### 4.2 命令行 flag（多实例用）

多实例（enclave pool / demo）用 `-listen` / `-host` 覆盖监听地址与回连的 tee-host enclave_server，无需改配置文件：
```bash
./tee-enclave -c ./config/config.yml -listen 0.0.0.0:50052 -host 127.0.0.1:5006
```

### 4.3 编译

```bash
cd tee-enclave
go build -o tee-enclave .     # 产出可执行文件 tee-enclave
```

### 4.4 运行

```bash
cd tee-enclave
./tee-enclave -c ./config/config.yml     # 默认即读 ./config/config.yml，-c 可省略
```

监听方式由 `config.yml` 的 `mode` 决定，需与 tee-host 的 `enclave.mode` 保持一致：
- `mode: tcp` → 监听 TCP `0.0.0.0:50051`（普通环境，本地联调）。
- `mode: vsock` → 监听 vsock `50051`（生产 Nitro Enclave）。

**生产环境（Nitro Enclave，vsock）**：把 `config/config.yml` 的 `mode` 设为 `vsock`，打包部署：
```bash
# 1. 将 tee-enclave + enclave-evm 打包为 docker 镜像（注意镜像内需含 config/config.yml 且 mode=vsock）
docker build -t enclave:latest .
# 2. 构建 EIF
sudo nitro-cli build-enclave --docker-uri enclave:latest --output-file enclave.eif
# 3. 运行 enclave
sudo nitro-cli run-enclave --cpu-count 2 --memory 1024 --eif-path enclave.eif
```

### 4.5 测试客户端

```bash
cd tee-enclave/test-client
go run client.go        # 向 enclave 发送测试 PutTx（已用 TCP）
```

---

## 5. enclave-evm / sharding-evm（改造版 geth）

两者 `go.mod` 模块名均为 `github.com/ethereum/go-ethereum`，分别作为 `tee-enclave`、`sharding-blockchain` 的 EVM 库（通过 replace 引入），**不需要单独运行为可执行程序**。

如需做编译检查：
```bash
cd enclave-evm   && go build ./...
cd sharding-evm  && go build ./...
```

> 注意：`tee-host/go.mod` 中有一条 `replace github.com/ethereum/go-ethereum v1.15.6 => ../go-ethereum`，但仓库顶层**不存在 `go-ethereum` 目录**。由于 tee-host 实际未 import go-ethereum，`go build` 不受影响；但执行 `go mod tidy` 可能报错，可按需删除该条 replace。

---

## 6. vsock-rpc-demo（vsock 通信示例）

模块名 `vsock-rpc`，入口 `main/main.go`（cobra `start`）。

```bash
cd vsock-rpc-demo
make build                # 产出 vsock-rpc-demo/vsock-rpc
bash run.sh               # ./vsock-rpc start -c ./config/config.yml
```

Docker 打包与分发：
```bash
bash build_and_copy.sh    # docker build → docker save → scp 到远端
```

---

## 7. 跨分片 TEE Demo（一键端到端）

**推荐用 demo 脚本验证完整闭环**，无需手写启动顺序。在仓库根目录：

```bash
bash scripts/demo/run_cross_shard_demo.sh        # 单 enclave 版（每分片 1 个 enclave，m=1 回退）
bash scripts/demo/run_cross_shard_demo_pool.sh   # enclave pool 版（论文 §IV-C：每分片 1 major + 1 guardian，c=2）
```

脚本自动：编译三组件 → 设链侧 `TeeRpcEndPoints` → 清端口/旧状态 → 按 `tee-enclave → tee-host → 分片 → supervisor` 顺序启动 → 注入 `gen/txs.json` → 轮询 `[Demo]` 日志标记验证闭环（单 enclave 8 步，pool 11 步）→ 查最终合约状态断言（Counter_B=122 / Counter_C=206 / Counter_A=0）。

### 7.1 pool 版可选开关（环境变量，默认全关）

| 开关 | 论文 | 内容 |
|---|---|---|
| `VERIFY_MERKLE=1` | §IV-B2 | 跨分片读取 Merkle proof 认证：分片生成证明、tee-host 透传、major/guardian 逐项 `trie.VerifyProof` 验证 |
| `REGISTRY=1` | §IV-C1 | 流程结束后跑 enclave 注册/质押/Commit-Reveal demo（`demotools/tee_registry`） |
| `CHALLENGE=1` | §IV-C2 | 链侧 `EnableChallenge=1`（challenge 受理开关，另需 tee-host `enclave_pools.challenge.enable: true`） |
| `OCC_TIMEOUT_DEMO=1` | §IV-B | `OccTimeoutSec=2` 稳定触发超时回滚（源分片强制回滚 + 目标分片强制解锁） |

示例：`VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool.sh`

### 7.2 enclave pool 版拓扑（每分片 m=2, c=2）

| 分片 | 节点 | tee-host rpc | enclave_server | pool_rpc | tee-enclave |
|---|---|---|---|---|---|
| shard0 | major | 17178 | 5005 | 17100 | 50051 |
| shard0 | guardian | 17179 | 5006 | 17101 | 50052 |
| shard1 | major | 17188 | 5015 | 17110 | 50061 |
| shard1 | guardian | 17189 | 5016 | 17111 | 50062 |

> 单独拉起单分片（shard0）pool（m=3,c=2，非 demo 用）可用 `bash scripts/start_enclave_pool.sh`（前置：该分片 rpc_server 已在 12886 监听）。`build` 参数仅编译不启动。

### 7.3 资产再生成（可选）

```bash
cd scripts/demo
solc --bin --bin-runtime --abi Counter.sol -o build/
python3 gen_demo_assets.py          # 地址按 last8hex%2 确定性暴力搜索
cd ../sharding-blockchain && go run ./demotools/verify_assets ../scripts/demo/gen   # 进程内验证
```

> demo 限制：部署合约代码只存在于部署分片；其他分片无法本地检测"跨分片调用已部署合约"。故 demo 用真实部署（Counter_A）+ alloc 预置（Counter_B/C）覆盖两方向跨分片调用。Merkle 证明用「Commit+重开」模式，会重开分片 Statedb，仅建议 `VERIFY_MERKLE=1` 验证场景用。

---

## 8. 手动端到端本地联调（不用 demo 脚本）

启动顺序：**tee-enclave → tee-host → sharding-blockchain**。

前提：`tee-enclave/config/config.yml` 与 `tee-host/config/config.yml` 的 `mode` 均为 `tcp`（默认），且 `sharding-blockchain/paramsConfig.json` 的 `RpcEndPoint`（单分片）或 `TeeRpcEndPoints`（多分片）已指向 tee-host。

```bash
# 1) tee-enclave（mode=tcp，监听 TCP 50051）
cd tee-enclave && ./tee-enclave -c ./config/config.yml &

# 2) tee-host（enclave.mode=tcp，连 enclave 50051；chain_server 监听 17178；enclave_server 监听 TCP 5005）
cd ../tee-host
./tee-host start -c ./config/config.yml &

# 3) sharding-blockchain（rpc_server 监听 12886；节点/supervisor 监听 32217.. / 38800）
cd ../sharding-blockchain
bash run.sh
```

> 切换到 vsock（生产）：把两个 `config.yml` 的 `mode` 都改为 `vsock`，在 vsock-capable 环境重启即可，无需改代码。

数据流：sharding-blockchain 把整块 CSCTxs 经 `SendTxs` 发到 tee-host:17178 → tee-host 的 pool master 先执行完全部交易（逐笔 `PutTx` 到 enclave:50051，捕获 ReadContext 广播给 guardian 复执投票）→ 达 quorum 后 enclave 返回带 `TxHash` 的签名 `RWSetTx` → tee-host 经 `PutRWTx` 推回源分片 `12886+shardID` → 源链以 `rwTx.TxHash` 索引入池，跑 OCC 三阶段（加锁→汇总→提交/回滚）。

### 联调前端口检查

确保以下端口未被占用：`50051`（enclave）、`17178`、`5005`（tee-host）、`12886`、`32217/32227/32237/32247`、`38800`（sharding-blockchain）。
```bash
ss -ltnp | grep -E '50051|17178|5005|12886|32217|32227|32237|32247|38800'
```

---

## 9. 常见问题

| 现象 | 原因 / 处理 |
|---|---|
| sharding-blockchain 启动即 `Error reading file: ... paramsConfig.json` | 未在 `sharding-blockchain/` 目录运行，或缺少 `paramsConfig.json`（被 gitignore，需本地自备） |
| 节点无法把交易送到 TEE | `paramsConfig.json` 的 `RpcEndPoint`/`TeeRpcEndPoints` 未指向 tee-host（本地单 enclave 应 `127.0.0.1:17178`；pool 应为各分片 major 端口） |
| tee-host 报 `PutRWTx` 连接失败 | 源分片 `rpc_server` 未在 `12886+shardID` 监听；旧 `tx_consumer` 路径已废弃，应走 pool 路径 |
| tee-host 报 `PutTx` 连接 enclave 失败 | enclave 未启动；或两端 `config.yml` 的 `mode` 不一致；或 tcp 模式下 `tcp_host/tcp_port` 指向错误 |
| tee-host 启动即退出，日志含 `failed to listen on vsock port 5005` | `enclave.mode` 设为了 `vsock` 但本机无 vsock 设备；本地联调改回 `mode: tcp` |
| `go mod tidy` 在 tee-host 报 `../go-ethereum` 不存在 | 删除 `tee-host/go.mod` 中无用的 `replace ... => ../go-ethereum` |
| enclave 启动报 vsock 相关错误 | 本地无 vsock 设备；把 `tee-enclave/config/config.yml` 的 `mode` 改为 `tcp` |
| pb-pool/pb-challenge/pb-proof 重新生成 proto 报 `SupportPackageIsVersion9`/`StaticMethod` | 仓库 pin `grpc v1.40.0` 与新版 `protoc-gen-go-grpc` 不兼容；各包 `generate.sh` 已 sed 回退到 `Version7` 并去 `StaticMethod`，勿手跑 protoc 覆盖 |
| 端口冲突 | 用 `bash sharding-blockchain/kill.sh` 或 `ss -ltnp` 定位并释放 |
| OCC 超时误杀在途事务 | `OccTimeoutSec` 设得过小（应 ≥ 数个出块间隔）；或关 `OccTimeoutEnabled` |

---

*文档日期：2026-08-28 · 基于 `cross-shard-tee-demo` 分支（commit f7966a1）*
