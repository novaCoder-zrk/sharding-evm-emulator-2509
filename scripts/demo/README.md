# 跨分片 TEE Demo

两个版本任选（在仓库根目录）：

```bash
bash scripts/demo/run_cross_shard_demo.sh        # 单 enclave 版（每分片 1 个 enclave，m=1 回退）
bash scripts/demo/run_cross_shard_demo_pool.sh   # enclave pool 版（论文 §IV-C：每分片 1 major + 1 guardian，c=2）
```

流程：账户映射 → 交易注入 → 分片跨分片检测 → 转发本分片 enclave pool → major 执行并捕获 ReadContext → guardian 复执验证投票 → quorum 达成后 RWSetTx 回推 → OCC 锁定提交 → 状态查询验证。

## 可选开关（enclave pool 版脚本，环境变量，默认全关）

| 开关 | 内容 | 论文 |
|---|---|---|
| `VERIFY_MERKLE=1` | 跨分片读取的 Merkle proof 认证：分片 `ChainProofRpc` 生成 account/storage proof（Commit+重开模式），tee-host 捕获进 ReadContext 并随复执广播，enclave（master 与 guardian）逐项 `trie.VerifyProof` 验证（fail-closed），块末汇总 `Merkle proofs verified during execution: states=N accounts=M codes=K` | §IV-B2 |
| `REGISTRY=1` | 流程结束后运行 enclave 注册/质押/Commit-Reveal 演示（见下） | §IV-C1 |
| `CHALLENGE=1` | 把链侧 paramsConfig.json 的 `EnableChallenge` 置 1（challenge 受理开关）；检测提交还需 tee-host 侧 `enclave_pools.challenge.enable: true` | §IV-C2 |
| `OCC_TIMEOUT_DEMO=1` | 把链侧 paramsConfig.json 的 `OccTimeoutEnabled` 置 1、`OccTimeoutSec` 置 2（远小于出块间隔，稳定触发超时回滚）：卡死的 RWSetTx 强制回滚 + 强制解锁，演示锁泄漏与依赖级联的处理 | §IV-B |

示例：`VERIFY_MERKLE=1 REGISTRY=1 bash scripts/demo/run_cross_shard_demo_pool.sh`

## enclave pool 版拓扑（每分片 m=2, c=2）

| 分片 | 节点 | tee-host rpc | enclave_server | pool_rpc | tee-enclave |
|---|---|---|---|---|---|
| shard0 | major | 17178 | 5005 | 17100 | 50051 |
| shard0 | guardian | 17179 | 5006 | 17101 | 50052 |
| shard1 | major | 17188 | 5015 | 17110 | 50061 |
| shard1 | guardian | 17189 | 5016 | 17111 | 50062 |

- 链侧通过 `paramsConfig.json` 的 `TeeRpcEndPoints`（下标=shardID）把各分片 CSCTx 发往本分片 pool 的 major；两个脚本启动时都会自动设置该字段，可交替运行。
- pool 验证标记：`Enclave pool master: executed block`（major 执行+广播）、`Enclave pool guardian: re-executed block ... match=true`（guardian 复执一致）、`Enclave pool: block N quorum reached (2/2 votes)`（法定人数达成回推）。
- `VERIFY_MERKLE=1` 时追加标记：`Merkle proof verified (kind=state|account|code...)`、`Merkle proofs verified during execution`。

## enclave 注册 / 质押 / Commit-Reveal（§IV-C1 演示）

demo 起来后（或直接 `REGISTRY=1` 由脚本代跑）：

```bash
cd sharding-blockchain && go run ./demotools/tee_registry \
    -endpoint 127.0.0.1:12886 -operators ../scripts/demo/registry_operators.json -shards 2
```

流程：`RegisterEnclave(e_id, ρ占位, pk, c=SHA256(r), stake)` → `RevealEnclave(r)`（不揭示/揭示错误 → 没收质押）→ `FinalizeEpoch`：`Re=Hash(r1⊕…⊕rk)`、`S_o=Hash(Re‖pk) mod K`、分片内 score 最小者为 major → 质押账本（`GetStakeLedger`）。注册账本持久化在 `expTest/database/tee_registry.json`。

## 四种 Challenge（§IV-C2，默认关闭，不整链路测试）

两侧开关：链侧 `paramsConfig.json` `"EnableChallenge": 1` + tee-host `enclave_pools.challenge.enable: true`（可配 `vote_timeout_sec` / `liveness_timeout_sec` / `stale_slack_blocks`）。

| 类型 | 检测点（tee-host/module/challenge） | 链侧裁决（sharding-blockchain/tee_registry） |
|---|---|---|
| Correctness | master 收票发现 guardian 复执 hash 不一致 | 读集重放（与 OCC LockState 同语义）：矛盾→罚 major 一半、挑战者得一半；否则罚挑战者 |
| Voting | δ_off 内未凑齐 c 票，提交已收签名 | 票数已够→驳回；否则按重放方向罚未投票者/投赞成票者并分配 |
| Liveness | guardian τ_live 内无 master 活动（看门狗） | `height_s − height_m > τ_live` → 罚 major 一半 |
| Stale | guardian 复执前比对读取高度 vs 分片当前高度 | 落后超过 τ_slack → 罚 major 一半 |

提交标记 `Challenge submitted (type=...)`、裁决标记 `Challenge adjudicated on shard N (type=... successful=...)`；单测见 `sharding-blockchain/tee_registry/registry_test.go`。

## 组件与端口

| 组件 | 端口 |
|---|---|
| tee-enclave | TCP 50051 |
| tee-host | 17178（chain_server）/ 5005（enclave_server），配置 `tee-host/config/config_demo.yml` |
| shard0 / shard1 PBFT 节点 | ipTable.json：32217/32227、32317/32327 |
| shard0 / shard1 rpc_server | 12886 / 12887（各分片 node0） |
| supervisor | 38800 |

## 资产再生成（可选）

```bash
cd scripts/demo && solc --bin --bin-runtime --abi Counter.sol -o build/
python3 gen_demo_assets.py          # 地址按 last8hex%2 规则确定性暴力搜索
cd ../..//sharding-blockchain && go run ./demotools/verify_assets ../scripts/demo/gen   # 进程内验证
```

## 注意：paramsConfig.json 不入库

`sharding-blockchain/paramsConfig.json` 被 gitignore，需本地保持以下字段才能跑 demo：

```json
"RpcEndPoint": "127.0.0.1:17178",
"DatasetFile": "../scripts/demo/gen/txs.json",
"AllocFilePath": "../scripts/demo/gen/alloc.json",
"EnableChallenge": 0,
"OccTimeoutEnabled": 0,
"OccTimeoutSec": 30
```

## 已知限制

- 部署合约的代码只存在于部署分片；其他分片无法对“跨分片调用已部署合约”做本地检测。
  因此 demo 用真实部署（Counter_A，验证部署链路）+ alloc 预置合约（Counter_B/C，承载两个方向的跨分片调用）。
- enclave 为 TCP 模拟（无 vsock/TEE 硬件）。OCC 超时回滚可由 `OccTimeoutEnabled` 开关控制（默认关）；开启后卡死的 RWSetTx 在源分片强制 `reverted`（尊重终态单调性 + 级联唤醒依赖）+ 目标分片强制解锁，防止锁泄漏毒化后续冲突事务。处置粒度为块级（每出块主节点检查一次，先于本轮中继）。
- Merkle 证明生成采用「Commit+重开」模式（与 geth worker 一致），会重开分片 Statedb；仅建议在 `VERIFY_MERKLE=1` 的验证场景使用。
- 注册的远程证明 ρ 为占位校验（真实场景为 Automata DCAP 链上验证）；Stale 裁决由分片自证高度（论文为 guardian 轻客户端 + QC）。
