# Build & Run Documentation

This document covers how to build and run each subdirectory (Go module) of the `sharding-evm-emulator` (Symphony) project, plus end-to-end integration steps. The Chinese version is [`BUILD_AND_RUN.md`](./BUILD_AND_RUN.md); the component descriptions are in [`COMPONENTS_EN.md`](./COMPONENTS_EN.md).

Unless noted, run commands from the module's own directory (config files use relative paths).

Environment: Go 1.23+ (the repo uses `go1.23.7`, linux/amd64); the demo additionally needs Python 3 and `solc` (only when regenerating assets).

---

## 1. System Overview

The system consists of 6 Go modules that reference each other via `go.mod` `replace` directives:

| Directory | go.mod module | Role | geth source (replace) | Other replace |
|---|---|---|---|---|
| `sharding-blockchain` | `blockEmulator` | Sharded blockchain main chain (PBFT nodes + supervisor) | `../sharding-evm` | `tee-host => ../tee-host` |
| `tee-host` | `tee-host` | TEE ↔ shard proxy + enclave pool + challenge | none (see §5 caveat) | — |
| `tee-enclave` | `tee-enclave` | In-TEE stateless EVM execution engine | `../enclave-evm` | `tee-host => ../tee-host` |
| `enclave-evm` | `github.com/ethereum/go-ethereum` | Modified geth (for the enclave) | — | `tee-host => ../tee-host` |
| `sharding-evm` | `github.com/ethereum/go-ethereum` | Modified geth (for the main chain, detects cross-shard contract calls) | — | — |
| `vsock-rpc-demo` | `vsock-rpc` | vsock RPC example project | — | — |

> `enclave-evm` and `sharding-evm` are two independent modified copies of geth, used as EVM libraries for `tee-enclave` and `sharding-blockchain` respectively (via `replace`); they are generally not run as standalone executables.

### Ports & roles

| Port | Protocol | Owner | Purpose |
|---|---|---|---|
| `17178` | TCP | tee-host `chain_server` | Receives `SendTxs` from sharding-blockchain (a block's CSCTxs) |
| `5005` | TCP / vsock | tee-host `enclave_server` | Enclave calls back to host (state forwarding, etc.); mode set by `config.yml` `enclave.mode` |
| `50051` | TCP / vsock | tee-enclave | Receives tee-host's `PutTx`; each side's `config.yml` `mode` picks tcp or vsock |
| `17100+` | TCP | tee-host `pool_rpc` | Intra-pool master↔slave (pool variant) |
| `12886` | TCP | sharding-blockchain `rpc_server` | Receives tee-host's `PutRWTx` / `GetState` / `GetAccount` / `GetCode` (+shardID) |
| `32217/32227/32317/32327` | TCP | sharding-blockchain PBFT nodes (demo 2 shards) | Inter-node consensus |
| `38800` | TCP | sharding-blockchain supervisor | Monitor node |

> tee-host's `request_chain.PutRWTx` used to hardcode `localhost:12886` in the legacy single-enclave path; the **current pool path** (`chain_server.SendTxs → enclave_pool.Submit → PoolExecutor`) threads `SourceShardID` all the way to `PutRWTx` to push back to the correct shard. The old `tx_consumer` path is deprecated.

---

## 2. sharding-blockchain (shard chain)

Module name `blockEmulator`, entry `main.go`, parses args via `github.com/spf13/pflag`.

### 2.1 Config files (in `sharding-blockchain/`, relative paths)

| File | Description |
|---|---|
| `paramsConfig.json` | **Required** (gitignored; must be local). Read by `params.ReadConfigFile()` at startup; missing → `log.Fatal`. Contains consensus params, dataset paths, `RpcEndPoint`/`TeeRpcEndPoints`, `EnableChallenge`, `OccTimeoutEnabled`/`OccTimeoutSec`, etc. |
| `ipTable.json` | shard→node→`ip:port` map. Both `-g` batch generation and node startup depend on it |
| `env.json` / `alloc.json` | EVM env / preallocated accounts. Actual paths come from `paramsConfig.json`'s `EnvFilePath`, `AllocFilePath` |
| `DatasetFile` | Raw transaction dataset; path is in `paramsConfig.json` |

> `paramsConfig.json` fields needed to run the demo (the demo scripts set the first two automatically; keep the rest locally):
> ```json
> "RpcEndPoint": "127.0.0.1:17178",
> "TeeRpcEndPoints": ["127.0.0.1:17178", "127.0.0.1:17188"],
> "DatasetFile": "../scripts/demo/gen/txs.json",
> "AllocFilePath": "../scripts/demo/gen/alloc.json",
> "EnableChallenge": 0,
> "OccTimeoutEnabled": 0,
> "OccTimeoutSec": 30
> ```
> Use `RpcEndPoint` for single-shard integration; the multi-shard pool demo uses `TeeRpcEndPoints` (index = shardID, points to each shard's pool major).

`ipTable.json` example (shard 0's 4 nodes + supervisor):
```json
{
  "0": { "0": "127.0.0.1:32217", "1": "127.0.0.1:32227", "2": "127.0.0.1:32237", "3": "127.0.0.1:32247" },
  "2147483647": { "0": "127.0.0.1:38800" }
}
```

### 2.2 CLI args (`main.go`)

| Flag | Meaning |
|---|---|
| `-S` / `--shardNum` | Total shards |
| `-N` / `--nodeNum` | Nodes per shard |
| `-s` / `--shardID` | This node's shard ID, in `[0, S)`; unused in supervisor mode |
| `-n` / `--nodeID` | This node's ID, in `[0, N)`; unused in supervisor mode |
| `-c` / `--supervisor` | Start as supervisor |
| `-g` / `--gen` | Generate batch scripts (`.sh`/`.bat`) and exit |
| `-f` / `--shellForExe` | Only with `-g`: generate scripts for the executable (else for `go run`) |

### 2.3 Build

```bash
cd sharding-blockchain
go build -o bc .          # produces executable bc
# or just go run (see below)
```

> First build pulls and compiles `sharding-evm` (the full geth) and `tee-host`; it takes a while.

### 2.4 Generate batch scripts

```bash
cd sharding-blockchain
go run main.go -g -S 1 -N 4          # read ipTable.json, generate go-run scripts
go run main.go -g -S 1 -N 4 -f       # generate executable scripts
```
Or just: `bash gen_config.sh` (runs `go run main.go -g -S 1 -N 4`).

### 2.5 Run

**Option A: one-shot script (recommended)**
```bash
cd sharding-blockchain
bash run.sh        # starts 4 PBFT nodes + 1 supervisor in the background; logs to 1.log..5.log, PIDs in command_N.pid
```
`run.sh` effectively runs:
```bash
go run main.go -n 0 -N 4 -s 0 -S 1
go run main.go -n 1 -N 4 -s 0 -S 1
go run main.go -n 2 -N 4 -s 0 -S 1
go run main.go -n 3 -N 4 -s 0 -S 1
go run main.go -c    -N 4 -S 1     # supervisor
```

**Option B: background parallel**
```bash
bash "complie_run_IpAddr=127_0_0_1.sh"   # equivalent to run.sh but uses & for parallelism
```

**Option C: manual single node**
```bash
go run main.go -n 0 -N 4 -s 0 -S 1    # start shard0's node0
go run main.go -c -N 4 -S 1           # start supervisor
```

### 2.6 Stop

```bash
cd sharding-blockchain
bash kill.sh        # kill processes by ports 32217/32227/32237/32247/38800
```
(`kill.sh` uses `lsof -ti:$port` to find and kill processes listening on those ports.)

### 2.7 demotools (helpers)

```bash
cd sharding-blockchain
go run ./demotools/tee_registry -endpoint 127.0.0.1:12886 -operators ../scripts/demo/registry_operators.json -shards 2
# Run the enclave registration/staking/Commit-Reveal demo (needs shards up; see §7)

go run ./demotools/verify_assets ../scripts/demo/gen
# In-process, network-free verification of demo assets (alloc/txs/meta)
```

---

## 3. tee-host (TEE proxy)

Module name `tee-host`, entry `main/main.go` (cobra `start`). Startup order: `initPartition` → `enclave_pool.InitFromConfig+Start` → `chainServer.Start` → `enclaveServer.Start`. It brings up two gRPC servers:
- `chain_server` (TCP `rpc.port`, default 17178): receives sharding-blockchain's `SendTxs`, calls `enclave_pool.Submit`.
- `enclave_server` (port 5005): for the enclave to call back; listen mode (TCP/vsock) from config; when `verify_merkle=true` also registers `EnclaveProofRpc` on the same handler.

### 3.1 Config

`tee-host/config/config.yml`:
```yaml
rpc:
  port: 17178            # chain_server port (must match sharding-blockchain's RpcEndPoint/TeeRpcEndPoints)
  restful:
    max_resp_body_size: 10
  max_send_msg_size: 10  # in M
  max_recv_msg_size: 10
contract:
  contract_name: documentStore

# tee-host ↔ tee-enclave communication
enclave:
  mode: tcp                       # tcp | vsock
  tcp_host: 127.0.0.1             # host->enclave TCP: enclave address
  tcp_port: "50051"               # host->enclave TCP: enclave port
  vsock_cid: 4                    # host->enclave vsock: enclave CID
  vsock_port: 50051               # host->enclave vsock: enclave port
  server_tcp_host: 0.0.0.0        # enclave_server TCP: listen address
  server_tcp_port: 5005           # enclave_server TCP: listen port
  server_vsock_port: 5005         # enclave_server vsock: listen port

# Shard routing
sharding:
  shard_num: 2
  shard_endpoints:
    - "127.0.0.1:12886"           # shard 0, node0
    - "127.0.0.1:12887"           # shard 1, node0
  partition_file: ""              # empty = Addr2Shard (last 8 hex of addr mod shard_num)
  verify_merkle: false            # true = Merkle-proof-authenticated cross-shard reads (§IV-B2)

# Enclave pool topology (omit this section => single-node fallback m=1,c=1 = single-enclave behavior)
enclave_pools:
  mode: tcp
  quorum: 2                       # c=2: major + guardian all agree
  timeout_sec: 15
  challenge:
    enable: false                 # true = enable the four challenges (§IV-C2; also needs chain-side EnableChallenge=1)
    vote_timeout_sec: 15
    liveness_timeout_sec: 16
    stale_slack_blocks: 8
  self:
    shard_id: 0
    node_id: 0                    # pools[shard_id][node_id], node_id=0 is major
  pools:
    -                             # shard 0 pool (major + guardian)
      - role: master
        pool_rpc: "127.0.0.1:17100"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50051" }
      - role: slave
        pool_rpc: "127.0.0.1:17101"
        enclave: { tcp_host: 127.0.0.1, tcp_port: "50052" }
```

Demo-specific configs: `config_demo.yml` (single enclave, 2 shards), `config_demo_pool_s{0,1}_{major,guard}.yml` (pool variant, major+guardian per shard). See `scripts/demo/README.md`.

### 3.2 Enclave communication (config-driven)

| Option | Default | Description |
|---|---|---|
| `enclave.mode` | `tcp` | `tcp` (normal env) or `vsock` (enclave env) |
| `enclave.tcp_host` / `tcp_port` | `127.0.0.1` / `50051` | host→enclave: address/port in TCP mode |
| `enclave.vsock_cid` / `vsock_port` | `4` / `50051` | host→enclave: CID/port in vsock mode |
| `enclave.server_tcp_host` / `server_tcp_port` | `0.0.0.0` / `5005` | enclave_server: TCP listen address |
| `enclave.server_vsock_port` | `5005` | enclave_server: vsock listen port |

> With `mode=tcp`, `enclave_server` listens on TCP `server_tcp_port` (default 5005) — no vsock device needed, runs on a normal host. With `mode=vsock` both sides use vsock (production Nitro Enclave).

### 3.3 Build

```bash
cd tee-host
make build        # produces tee-host/tee-host (with git/build-time ldflags)
# equivalent to: cd main && go build -ldflags '...' -o ../tee-host ./
```

### 3.4 Run

```bash
cd tee-host
bash run.sh
# equivalent to: ./tee-host start -c ./config/config.yml
```

The transport is decided by `config.yml`'s `enclave.mode` — no env vars. To switch to vsock, set `mode: vsock` and restart.

---

## 4. tee-enclave (in-enclave engine)

Module name `tee-enclave`, entry `main.go` (module root). On startup it reads `config/config.yml` for the listen mode (tcp/vsock), generates a keypair, and starts a gRPC server that receives tee-host's `PutTx`, executes with `enclave-evm`, and returns a signed `RWSetTx`.

### 4.1 Config

`tee-enclave/config/config.yml`:
```yaml
# mode: tcp (normal env) | vsock (enclave env)
mode: tcp                       # tcp | vsock
tcp_listen: "0.0.0.0:50051"     # listen address when mode=tcp
vsock_port: 50051               # listen port when mode=vsock
verify_merkle: false            # true = verify each cross-shard read's Merkle proof during execution (VERIFY_MERKLE=1 injects this)
```
Defaults are filled by `conf.Load`. Use `-c` to point at another config path.

### 4.2 CLI flags (for multi-instance)

For multiple instances (enclave pool / demo), use `-listen` / `-host` to override the listen address and the tee-host enclave_server to dial back — no config edit needed:
```bash
./tee-enclave -c ./config/config.yml -listen 0.0.0.0:50052 -host 127.0.0.1:5006
```

### 4.3 Build

```bash
cd tee-enclave
go build -o tee-enclave .     # produces executable tee-enclave
```

### 4.4 Run

```bash
cd tee-enclave
./tee-enclave -c ./config/config.yml     # reads ./config/config.yml by default; -c optional
```

The listen mode is decided by `config.yml`'s `mode` and must match tee-host's `enclave.mode`:
- `mode: tcp` → listens on TCP `0.0.0.0:50051` (normal env, local integration).
- `mode: vsock` → listens on vsock `50051` (production Nitro Enclave).

**Production (Nitro Enclave, vsock)**: set `config/config.yml`'s `mode` to `vsock` and package/deploy:
```bash
# 1. Build a docker image with tee-enclave + enclave-evm (the image must contain config/config.yml with mode=vsock)
docker build -t enclave:latest .
# 2. Build the EIF
sudo nitro-cli build-enclave --docker-uri enclave:latest --output-file enclave.eif
# 3. Run the enclave
sudo nitro-cli run-enclave --cpu-count 2 --memory 1024 --eif-path enclave.eif
```

### 4.5 Test client

```bash
cd tee-enclave/test-client
go run client.go        # send a test PutTx to the enclave (uses TCP)
```

---

## 5. enclave-evm / sharding-evm (modified geth)

Both have `go.mod` module name `github.com/ethereum/go-ethereum` and serve as the EVM libraries of `tee-enclave` and `sharding-blockchain` respectively (via `replace`); they **do not need to be run as standalone executables**.

For a compile check:
```bash
cd enclave-evm   && go build ./...
cd sharding-evm  && go build ./...
```

> Note: `tee-host/go.mod` has `replace github.com/ethereum/go-ethereum v1.15.6 => ../go-ethereum`, but there is **no `go-ethereum` directory** at the repo root. Since tee-host doesn't actually import go-ethereum, `go build` is unaffected; but `go mod tidy` may error — you can remove that replace line if needed.

---

## 6. vsock-rpc-demo (vsock example)

Module name `vsock-rpc`, entry `main/main.go` (cobra `start`).

```bash
cd vsock-rpc-demo
make build                # produces vsock-rpc-demo/vsock-rpc
bash run.sh               # ./vsock-rpc start -c ./config/config.yml
```

Docker packaging & distribution:
```bash
bash build_and_copy.sh    # docker build → docker save → scp to remote
```

---

## 7. Cross-shard TEE demo (one-shot end-to-end)

**The recommended way to validate the full closed loop** — no manual startup ordering needed. From the repo root:

```bash
bash scripts/demo/run_cross_shard_demo.sh        # single-enclave variant (1 enclave/shard, m=1 fallback)
bash scripts/demo/run_cross_shard_demo_pool.sh   # enclave-pool variant (§IV-C: 1 major + 1 guardian/shard, c=2)
```

The script automatically: builds the three components → sets chain-side `TeeRpcEndPoints` → cleans ports/old state → starts `tee-enclave → tee-host → shards → supervisor` in order → injects `gen/txs.json` → polls `[Demo]` log markers to verify the closed loop (8 steps single-enclave, 11 steps pool) → queries final contract state and asserts (Counter_B=122 / Counter_C=206 / Counter_A=0).

### 7.1 Pool-variant optional switches (env vars, all default off)

| Switch | Paper | What it does |
|---|---|---|
| `VERIFY_MERKLE=1` | §IV-B2 | Merkle-proof-authenticated cross-shard reads: shard generates proofs, tee-host carries them, major/guardian verify each item via `trie.VerifyProof` |
| `REGISTRY=1` | §IV-C1 | Run the enclave registration/staking/Commit-Reveal demo afterward (`demotools/tee_registry`) |
| `CHALLENGE=1` | §IV-C2 | Set chain-side `EnableChallenge=1` (challenge acceptance switch; also needs tee-host `enclave_pools.challenge.enable: true`) |
| `OCC_TIMEOUT_DEMO=1` | §IV-B | `OccTimeoutSec=2` to reliably trigger timeout rollback (source-shard force-revert + target-shard force-unlock) |

Example: `VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool.sh`

### 7.2 Enclave-pool topology (per shard m=2, c=2)

| Shard | Node | tee-host rpc | enclave_server | pool_rpc | tee-enclave |
|---|---|---|---|---|---|
| shard0 | major | 17178 | 5005 | 17100 | 50051 |
| shard0 | guardian | 17179 | 5006 | 17101 | 50052 |
| shard1 | major | 17188 | 5015 | 17110 | 50061 |
| shard1 | guardian | 17189 | 5016 | 17111 | 50062 |

> To launch a single-shard (shard0) pool standalone (m=3,c=2, not the demo): `bash scripts/start_enclave_pool.sh` (prerequisite: that shard's rpc_server is up on 12886). Pass `build` to compile only without starting.

### 7.3 Regenerate assets (optional)

```bash
cd scripts/demo
solc --bin --bin-runtime --abi Counter.sol -o build/
python3 gen_demo_assets.py          # brute-force-search addresses by last8hex%2
cd ../sharding-blockchain && go run ./demotools/verify_assets ../scripts/demo/gen   # in-process verification
```

> Demo limitation: deployed contract code exists only on the deploying shard, so other shards can't locally detect a cross-shard call to a deployed contract. The demo therefore uses a real deploy (Counter_A) + alloc preseed (Counter_B/C) to cover both cross-shard directions. Merkle proofs use a "Commit+reopen" mode that reopens the shard Statedb — only recommended for the `VERIFY_MERKLE=1` verification scenario.

---

## 8. Manual end-to-end local integration (without the demo script)

Startup order: **tee-enclave → tee-host → sharding-blockchain**.

Prerequisites: both `tee-enclave/config/config.yml` and `tee-host/config/config.yml` have `mode: tcp` (default), and `sharding-blockchain/paramsConfig.json`'s `RpcEndPoint` (single shard) or `TeeRpcEndPoints` (multi-shard) points at tee-host.

```bash
# 1) tee-enclave (mode=tcp, listens on TCP 50051)
cd tee-enclave && ./tee-enclave -c ./config/config.yml &

# 2) tee-host (enclave.mode=tcp, connects to enclave 50051; chain_server on 17178; enclave_server on TCP 5005)
cd ../tee-host
./tee-host start -c ./config/config.yml &

# 3) sharding-blockchain (rpc_server on 12886; nodes/supervisor on 32217.. / 38800)
cd ../sharding-blockchain
bash run.sh
```

> Switching to vsock (production): set both `config.yml` files' `mode` to `vsock` and restart in a vsock-capable environment — no code change.

Data flow: sharding-blockchain sends a block's CSCTxs via `SendTxs` to tee-host:17178 → tee-host's pool major executes all txs (sends each `PutTx` to enclave:50051, captures the ReadContext, broadcasts to the guardian for re-execution voting) → on reaching quorum the enclave returns a signed `RWSetTx` with a `TxHash` → tee-host pushes it back via `PutRWTx` to the source shard `12886+shardID` → the source chain indexes it by `rwTx.TxHash` into the pool and runs the OCC three phases (lock → tally → commit/revert).

### Pre-integration port check

Make sure these ports are free: `50051` (enclave), `17178`, `5005` (tee-host), `12886`, `32217/32227/32237/32247`, `38800` (sharding-blockchain).
```bash
ss -ltnp | grep -E '50051|17178|5005|12886|32217|32227|32237|32247|38800'
```

---

## 9. Troubleshooting

| Symptom | Cause / Fix |
|---|---|
| sharding-blockchain exits with `Error reading file: ... paramsConfig.json` | Not running in `sharding-blockchain/`, or missing `paramsConfig.json` (gitignored; must be local) |
| Node can't deliver txs to the TEE | `paramsConfig.json`'s `RpcEndPoint`/`TeeRpcEndPoints` not pointing at tee-host (local single-enclave should be `127.0.0.1:17178`; pool should be each shard's major port) |
| tee-host reports `PutRWTx` connection failure | Source shard's `rpc_server` not listening on `12886+shardID`; the old `tx_consumer` path is deprecated — use the pool path |
| tee-host reports `PutTx` connection to enclave failed | Enclave not started; or the two `config.yml` `mode` values disagree; or `tcp_host/tcp_port` point wrong in tcp mode |
| tee-host exits on startup with `failed to listen on vsock port 5005` | `enclave.mode` set to `vsock` but no vsock device; set `mode: tcp` for local integration |
| `go mod tidy` in tee-host errors on `../go-ethereum` | Remove the unused `replace ... => ../go-ethereum` from `tee-host/go.mod` |
| Enclave startup errors with vsock | No vsock device locally; set `tee-enclave/config/config.yml`'s `mode` to `tcp` |
| Re-generating pb-pool/pb-challenge/pb-proof proto errors with `SupportPackageIsVersion9`/`StaticMethod` | The repo pins `grpc v1.40.0`, incompatible with new `protoc-gen-go-grpc`; each package's `generate.sh` already sed-patches back to `Version7` and strips `StaticMethod` — don't run protoc manually and overwrite |
| Port conflict | Use `bash sharding-blockchain/kill.sh` or `ss -ltnp` to locate and free |
| OCC timeout falsely reverts in-flight txs | `OccTimeoutSec` too small (should be ≥ several block intervals); or disable `OccTimeoutEnabled` |

---

*Document date: 2026-08-28 · Based on `cross-shard-tee-demo` branch (commit f7966a1)*
