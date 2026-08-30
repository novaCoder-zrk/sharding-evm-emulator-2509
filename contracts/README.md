# Automata DCAP v3 Attestation 合约

`automata-dcap-v3-attestation/` 为 automata-network 的 DCAP v3 链上认证合约源码
（由仓库根目录 `automata-dcap-v3-attestation-main.zip` 解压而来），用于 TEE enclave
注册阶段远程证明 ρ 的链上验证

- enclave 侧（`tee-enclave/attestation`）生成绑定签名公钥 pk_o 的 DCAP v3 quote；
- 用户（enclave 运营方，经 `demotools/tee_registry -quotes`）将 hex 编码的 quote
  随 `RegisterEnclave` 请求上链；
- 链侧（`sharding-blockchain/tee_attestation`）在本分片 EVM 上调用
  `AutomataDcapV3Attestation.verifyAndAttestOnChain(bytes)` 完成 quote 认证，
  并校验 TCB 状态与 report data 对 pk_o 的绑定。
