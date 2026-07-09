# 开发计划 — Symphony 项目（学术验证版）

> **目标**：跑通跨分片合约调用 → TEE 执行 → RWSet → OCC 校验的完整工作流
> **定位**：学术验证，非生产系统
> **排除**：Challenge-Response、质押机制、Merkle 证明、远程认证、签名验证、密钥管理

---

## 阶段一：打通端到端流程 🔴 P0

> 完成这 5 个任务后，整个工作流可在无 TEE 环境的本地机器上完整运行。

### Task 1.1: 修复 RWSetTx Accounts 未填充
**文件**: `enclave-evm/core/state_transition.go:465-493`  
**问题**: for 循环获取了 balance 和 nonce 但未 append 到 `rwTx.Accounts`  
**修复**:
```go
for _, addr := range rwset.GlobalRWset.AccountAddrs {
    account := tee_type.Account{
        Addr: addr,
    }
    account.Balance = st.state.GetBalance(common.HexToAddress(addr)).ToBig().Text(10)
    account.Nonce = st.state.GetNonce(common.HexToAddress(addr))
    account.CodeHash = st.state.GetCodeHash(common.HexToAddress(addr)).Bytes()
    rwTx.Accounts = append(rwTx.Accounts, account)  // 添加这一行
}
```
**预计工时**: 0.5h

### Task 1.2: 实现 PartitionMap 同步到 tee-host
**涉及文件**:
- `tee-host/module/partition/partition.go` — 已有结构，需填充数据
- `tee-host/main/main.go` — 启动时加载分区配置

**方案**:
1. 创建一个 `partition.json` 配置文件，内容为 `{address: "shardIP:12886"}` 映射
2. tee-host 启动时加载此文件，调用 `GlobalMap.AddPartition(address, shardIP)`
3. 分区信息可直接从分片的 `ipTable.json` 推导生成

**预计工时**: 2h

### Task 1.3: 修复 PutRWTx 目标地址
**文件**: `tee-host/module/request/request_chain/request_chain.go:21-41`  
**问题**: `address := "localhost:12886"` 硬编码，始终发回同一个分片

**方案**:
1. 解析 RWSetTx 中涉及的 Accounts，查询 PartitionMap 确定各账户所在分片
2. 将 RWSetTx 发送到所有涉及分片（参照 `pbftInside_module.go:219-237` 已有的多分片中继逻辑）
3. 对于交易发起方分片也需要发送（用于汇总 OCC 结果）

**预计工时**: 2h

### Task 1.4: Enclave-Host 双通信模式支持（vsock + TCP）
**涉及文件** (6个):

| 文件 | 当前状态 | 待修改 |
|------|---------|--------|
| `tee-enclave/server/vsockserver.go` | 硬编码 `vsock.Listen` | 根据配置选择 vsock 或 `net.Listen("tcp", ...)` |
| `tee-enclave/listener/tcp_listener.go` | JSON-line 协议，非 gRPC，未集成 | 废弃，统一用 gRPC |
| `tee-host/module/server/enclave_server/vsockserver.go` | 硬编码 `vsock.Listen` | 根据配置选择 vsock 或 TCP 监听 |
| `tee-host/module/request/request_enclave/request_enclave.go` | 硬编码 `vsock.Dial` | 增加 TCP 模式，根据配置切换 |
| `enclave-evm/core/request/vsock_request.go` | 3 个函数均硬编码 vsock dial | 增加模式切换 |
| `enclave-evm/core/request/tcp_request.go` | **仅 `GetStateAccountTcp()`**，缺 `GetStateTcp()` 和 `GetCodeTcp()` | 补全缺失函数 |

**方案**:
1. 增加配置文件字段，通过 `mode: "tcp"` / `mode: "vsock"` 切换：
   ```yaml
   enclave_transport:
     mode: "tcp"           # "vsock" | "tcp"
     vsock_cid: 4
     tcp_host: "127.0.0.1"
     tcp_port: 50051
   ```
2. **tee-enclave `server/vsockserver.go`**: `Start()` 方法根据 config 选择 `vsock.Listen` 或 `net.Listen("tcp", ...)`
3. **tee-host `enclave_server/vsockserver.go`**: 同上
4. **tee-host `request_enclave/request_enclave.go`**: 增加 `PutTXTcp()`，与 `PutTXVsock()` 并行；统一入口根据 config 分发
5. **enclave-evm `request/tcp_request.go`**: 补全 `GetStateTcp()` 和 `GetCodeTcp()`（参照已有 `GetStateAccountTcp`）；创建包装函数根据配置选择 vsock/TCP
6. **tee-enclave `listener/tcp_listener.go`**: 废弃（其中的 JSON-line 协议逻辑不再需要）

> **注意**：此任务放在阶段一最后，因为前面 3 个修复是逻辑正确性问题，vsock/TCP 只是通信方式适配。无 TEE 环境下默认使用 TCP 模式开发调试。

**预计工时**: 6h

---

## 阶段二：集成测试与验证 🟡 P1

### Task 2.1: 端到端集成测试
**目标**: 用一个跨分片合约调用交易，走通完整流程

**方案**:
1. 编写部署脚本：启动 2 个分片（每分片 1 节点）+ 1 个 supervisor + tee-host + tee-enclave（TCP 模式）
2. 部署一个简单合约（如 Counter）到分片 A 和分片 B
3. 注入一笔从分片 A 的账户调用分片 B 上合约的交易
4. 验证完整链路：
   - 分片 A 检测到跨分片调用 → `tx.SendTee = true`
   - 交易发送到 tee-host → tee-enclave 执行
   - enclave 通过 host 向分片 B 查询合约代码和状态
   - enclave 生成 RWSetTx 并返回
   - RWSetTx 在分片 A/B 间完成 OCC 加锁→提交
5. 验证最终状态正确（分片 A 余额减少、分片 B 合约状态更新）

**预计工时**: 8h

### Task 2.2: 多分片多合约场景测试
**目标**: 验证涉及 3+ 分片的更复杂场景

**方案**:
1. 部署合约到 3 个分片
2. 构造跨分片合约调用链（A→B→C）
3. 构造 OCC 冲突场景（两笔交易同时修改同一状态）
4. 验证冲突交易被正确回滚

**预计工时**: 4h

---

## 阶段三：论文实验数据采集 🟢 P2（可选）

### Task 3.1: 性能基准测试
**目标**: 为论文提供实验数据

**方案**:
1. 测量不同分片数量下的 TPS
2. 测量跨分片合约调用的端到端延迟
3. 测量 OCC 冲突率随交易量的变化
4. 对比有/无 TEE 执行的开销差异

**预计工时**: 6h

---

## 总工时估算

| 阶段 | 任务数 | 预计总工时 |
|------|--------|-----------|
| 阶段一（打通流程） | 4 | 10.5h |
| 阶段二（集成测试） | 2 | 12h |
| 阶段三（论文实验） | 1 | 6h |
| **合计** | **7** | **28.5h** |

---

## 建议的开发顺序

```
Task 1.1 (Accounts 修复) ──┐
                           │
Task 1.2 (PartitionMap)  ──┼──▶ 核心逻辑就绪
                           │
Task 1.3 (PutRWTx 路由)  ──┘
     │
     ▼
Task 1.4 (vsock/TCP 双模式) ──▶ 本地可运行
     │
     ▼
Task 2.1 (端到端集成测试) ──▶ 工作流验证通过
     │
     ▼
Task 2.2 (多分片场景测试) ──▶ 鲁棒性验证
     │
     ▼
Task 3.1 (论文实验数据) ──▶ 论文素材就绪
```

---

## 不做的事情（明确排除）

| 排除项 | 原因 |
|--------|------|
| Enclave 签名/验签 | 学术验证不需要，不影响工作流正确性 |
| Merkle 证明 | 状态值直接信任分片返回即可 |
| 远程认证 (Remote Attestation) | 无 TEE 硬件环境，且学术验证不必要 |
| 重分片 (Re-sharding) | 超出当前验证范围 |
| Consumer 重试/死信队列 | 测试阶段手动排查即可 |
| OCC 超时处理 | 测试环境不会出现分片故障 |
| 批量状态查询 | 逐个查询对学术验证足够 |

---

*文档生成日期: 2026-07-07*
