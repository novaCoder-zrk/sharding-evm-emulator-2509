# 跨分片 TEE Demo

两个版本任选（在仓库根目录）：

```bash
bash scripts/demo/run_cross_shard_demo.sh        # 单 enclave 版（每分片 1 个 enclave，m=1 回退）
bash scripts/demo/run_cross_shard_demo_pool.sh   # enclave pool 版（论文 §IV-C：每分片 1 major + 1 guardian，c=2）
```

流程：账户映射 → 交易注入 → 分片跨分片检测 → 转发本分片 enclave pool → major 执行并捕获 ReadContext → guardian 复执验证投票 → quorum 达成后 RWSetTx 回推 → OCC 锁定提交 → 状态查询验证。

## enclave pool 版拓扑（每分片 m=2, c=2）

| 分片 | 节点 | tee-host rpc | enclave_server | pool_rpc | tee-enclave |
|---|---|---|---|---|---|
| shard0 | major | 17178 | 5005 | 17100 | 50051 |
| shard0 | guardian | 17179 | 5006 | 17101 | 50052 |
| shard1 | major | 17188 | 5015 | 17110 | 50061 |
| shard1 | guardian | 17189 | 5016 | 17111 | 50062 |

- 链侧通过 `paramsConfig.json` 的 `TeeRpcEndPoints`（下标=shardID）把各分片 CSCTx 发往本分片 pool 的 major；两个脚本启动时都会自动设置该字段，可交替运行。
- pool 验证标记：`Enclave pool master: executed block`（major 执行+广播）、`Enclave pool guardian: re-executed block ... match=true`（guardian 复执一致）、`Enclave pool: block N quorum reached (2/2 votes)`（法定人数达成回推）。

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
"AllocFilePath": "../scripts/demo/gen/alloc.json"
```

## 已知限制

- 部署合约的代码只存在于部署分片；其他分片无法对“跨分片调用已部署合约”做本地检测。
  因此 demo 用真实部署（Counter_A，验证部署链路）+ alloc 预置合约（Counter_B/C，承载两个方向的跨分片调用）。
- enclave 为 TCP 模拟（无 vsock/TEE 硬件）；签名不校验；OCC 无超时处理。
