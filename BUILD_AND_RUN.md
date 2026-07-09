# 编译与运行文档

本文档说明 `sharding-evm-emulator` 各子目录（Go 模块）的编译与运行方式，以及端到端联调步骤。所有命令默认在对应模块目录下执行（配置文件多为相对路径）。

环境：Go 1.23+（仓库使用 `go1.23.7`，linux/amd64）。

---

## 1. 系统概览

系统由 6 个 Go 模块组成，通过 `go.mod` 的 `replace` 指令相互引用本地目录：

| 目录 | go.mod module | 作用 | geth 来源（replace） | 其它 replace |
|---|---|---|---|---|
| `sharding-blockchain` | `blockEmulator` | 分片区块链主链（PBFT 节点 + supervisor） | `../sharding-evm` | `tee-host => ../tee-host` |
| `tee-host` | `tee-host` | TEE ↔ 分片 通信代理 | 无（见 §5 注意事项） | — |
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
| `12886` | TCP | sharding-blockchain `rpc_server` | 接收 tee-host 的 `PutRWTx` / `GetState` / `GetAccount` / `GetCode` |
| `32217/32227/32237/32247` | TCP | sharding-blockchain PBFT 节点（shard 0） | 节点间共识通信 |
| `38800` | TCP | sharding-blockchain supervisor | 监督节点 |

> tee-host 的 `request_chain.PutRWTx` 当前**硬编码** `localhost:12886`（见 `tee-host/module/request/request_chain/request_chain.go`）。因此源链的 `rpc_server` 必须在本机 12886 监听；如部署到不同主机，需修改该常量。

---

## 2. sharding-blockchain（主分片链）

模块名 `blockEmulator`，入口 `main.go`，使用 `github.com/spf13/pflag` 解析参数。

### 2.1 配置文件（均在 `sharding-blockchain/` 目录下，相对路径）

| 文件 | 说明 |
|---|---|
| `paramsConfig.json` | **必需**。启动时 `params.ReadConfigFile()` 读取；缺失会 `log.Fatal`。含共识参数、数据集路径、`RpcEndPoint` 等 |
| `ipTable.json` | 分片→节点→`ip:port` 映射表。`-g` 生成批处理与节点启动均依赖它 |
| `env.json` / `alloc.json` | EVM 环境 / 预分配账户。实际路径由 `paramsConfig.json` 的 `EnvFilePath`、`AllocFilePath` 指定（默认指向 `./watermelon/` 下的同名文件） |
| `DatasetFile` | 原始交易数据集，路径在 `paramsConfig.json` 中（默认 `./watermelon/txs.json`） |

> 当前 `paramsConfig.json` 中 `RpcEndPoint` 为 `121.89.95.133:17178`（远端 tee-host）。**本地联调时改为 `127.0.0.1:17178`**，指向本机 tee-host。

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

---

## 3. tee-host（TEE 通信代理）

模块名 `tee-host`，入口 `main/main.go`（cobra 命令 `start`）。启动时初始化 `BlockPool`（2 worker / 64 队列）与分区表，并拉起两个 gRPC server：
- `chain_server`（TCP `17178`）：接收 sharding-blockchain 的 `SendTxs`。
- `enclave_server`（`5005`）：供 enclave 回连；监听方式（TCP/vsock）由配置决定。

### 3.1 配置文件

`tee-host/config/config.yml`：
```yaml
rpc:
  port: 17178            # chain_server 监听端口（须与 sharding-blockchain 的 RpcEndPoint 一致）
  restful:
    max_resp_body_size: 10
  max_send_msg_size: 10  # 单位 M
  max_recv_msg_size: 10
contract:
  contract_name: documentStore

# tee-host ↔ tee-enclave 通信配置
# mode: tcp（普通环境验证）| vsock（enclave 环境验证）
enclave:
  mode: tcp                       # 传输方式：tcp | vsock
  tcp_host: 127.0.0.1             # host->enclave TCP：enclave 地址
  tcp_port: "50051"               # host->enclave TCP：enclave 端口
  vsock_cid: 4                    # host->enclave vsock：enclave CID
  vsock_port: 50051               # host->enclave vsock：enclave 端口
  server_tcp_host: 0.0.0.0        # enclave_server TCP：监听 host
  server_tcp_port: 5005           # enclave_server TCP：监听端口
  server_vsock_port: 5005         # enclave_server vsock：监听端口
```

### 3.2 与 enclave 的通信方式（配置驱动）

tee-host 通过 `request_enclave.PutTX` 调用 enclave，传输方式与地址/端口**全部由 `config.yml` 的 `enclave` 段决定**（不再使用环境变量）。缺省项由 `conf.applyEnclaveDefaults` 补默认值：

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

模块名 `tee-enclave`，入口 `main.go`（模块根）。启动时读取 `config/config.yml` 决定监听方式（tcp/vsock），生成签名密钥对，拉起 gRPC server 接收 tee-host 的 `PutTx`，内部用 `enclave-evm`（改造版 geth）执行交易并返回签名后的 `RWSetTx`。

### 4.1 配置文件

`tee-enclave/config/config.yml`：
```yaml
# mode: tcp（普通环境验证）| vsock（enclave 环境验证）
mode: tcp                       # 传输方式：tcp | vsock
tcp_listen: "0.0.0.0:50051"     # mode=tcp 时监听地址
vsock_port: 50051               # mode=vsock 时监听端口
```
缺省项由 `conf.Load` 补默认值（mode=tcp, tcp_listen=`0.0.0.0:50051`, vsock_port=50051）。可用 `-c` 指定其它配置路径。

### 4.2 编译

```bash
cd tee-enclave
go build -o tee-enclave .     # 产出可执行文件 tee-enclave
```

### 4.3 运行

```bash
cd tee-enclave
./tee-enclave -c ./config/config.yml     # 默认即读 ./config/config.yml，-c 可省略
```

监听方式由 `config.yml` 的 `mode` 决定，需与 tee-host 的 `enclave.mode` 保持一致：
- `mode: tcp` → 监听 TCP `0.0.0.0:50051`（普通环境，本地联调）。
- `mode: vsock` → 监听 vsock `50051`（生产 Nitro Enclave）。

**生产环境（Nitro Enclave，vsock）**：把 `config/config.yml` 的 `mode` 设为 `vsock`，打包部署（见顶层 `readme.md`）：
```bash
# 1. 将 tee-enclave + enclave-evm 打包为 docker 镜像（注意镜像内需含 config/config.yml 且 mode=vsock）
docker build -t enclave:latest .
# 2. 构建 EIF
sudo nitro-cli build-enclave --docker-uri enclave:latest --output-file enclave.eif
# 3. 运行 enclave
sudo nitro-cli run-enclave --cpu-count 2 --memory 1024 --eif-path enclave.eif
```

### 4.4 测试客户端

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

## 7. 端到端本地联调

启动顺序：**tee-enclave → tee-host → sharding-blockchain**。

前提：`tee-enclave/config/config.yml` 与 `tee-host/config/config.yml` 的 `mode` 均为 `tcp`（默认），且 `sharding-blockchain/paramsConfig.json` 的 `RpcEndPoint` 已改为 `127.0.0.1:17178`。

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

数据流：sharding-blockchain 把整块 CSCTxs 经 `SendTxs` 发到 tee-host:17178 → tee-host 的 BlockPool 先执行完全部交易（逐笔 `PutTx` 到 enclave:50051）→ enclave 返回带 `TxHash` 的签名 `RWSetTx` → tee-host 统一经 `PutRWTx` 推回源链 `localhost:12886` → 源链以 `rwTx.TxHash` 索引入池。

### 联调前端口检查
确保以下端口未被占用：`50051`（enclave）、`17178`、`5005`（tee-host）、`12886`、`32217/32227/32237/32247`、`38800`（sharding-blockchain）。
```bash
ss -ltnp | grep -E '50051|17178|5005|12886|32217|32227|32237|32247|38800'
```

---

## 8. 常见问题

| 现象 | 原因 / 处理 |
|---|---|
| sharding-blockchain 启动即 `Error reading file: ... paramsConfig.json` | 未在 `sharding-blockchain/` 目录运行，或缺少 `paramsConfig.json` |
| 节点无法把交易送到 TEE | `paramsConfig.json` 的 `RpcEndPoint` 未指向 tee-host（本地应为 `127.0.0.1:17178`） |
| tee-host 报 `PutRWTx` 连接失败 | 源链 `rpc_server` 未在 `12886` 监听，或不在本机（需改 `request_chain.go` 中的硬编码地址） |
| tee-host 报 `PutTx` 连接 enclave 失败 | enclave 未启动；或两端 `config.yml` 的 `mode` 不一致；或 tcp 模式下 `tcp_host/tcp_port` 指向错误 |
| tee-host 启动即退出，日志含 `failed to listen on vsock port 5005` | `enclave.mode` 设为了 `vsock` 但本机无 vsock 设备；本地联调改回 `mode: tcp` |
| `go mod tidy` 在 tee-host 报 `../go-ethereum` 不存在 | 删除 `tee-host/go.mod` 中无用的 `replace ... => ../go-ethereum` |
| enclave 启动报 vsock 相关错误 | 本地无 vsock 设备；把 `tee-enclave/config/config.yml` 的 `mode` 改为 `tcp` |
| 端口冲突 | 用 `bash sharding-blockchain/kill.sh` 或 `ss -ltnp` 定位并释放 |
