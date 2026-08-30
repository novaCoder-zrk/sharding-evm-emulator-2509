// Package tee_attestation 实现论文 §IV-C1 注册阶段远程证明 ρ 的链上验证。
//
// 流程：enclave 运营方（用户）将 enclave 生成的 Intel SGX DCAP v3 quote
// 随 RegisterEnclave 请求上链（RegisterEnclaveRequest.attestation，hex 编码），
// 链侧在本分片 EVM 上调用已部署的 Automata DCAP v3 attestation 合约
// （contracts/automata-dcap-v3-attestation，源自 automata-network 开源实现）的
// verifyAndAttestOnChain(bytes) 完成 quote 的完整链上认证，随后校验：
//  1. TCB status 可接受（非 OutOfDate / Revoked / Unrecognized）；
//  2. quote 内 ISV report 的 report data 与注册的 enclave 签名公钥 pk_o 绑定。
//
// report data 绑定约定（与 tee-enclave/attestation 包一致）：
//
//	reportData(64B) = SHA256(pk_o 的 PEM/hex 字符串字节) || 0^32
//
// 合约来源与编译见 contracts/README.md（zip 内 lib/ 子模块为空，需先拉取
// automata-on-chain-pccs / forge-std / risc0-ethereum 后 forge build）。
package tee_attestation

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	gethCore "github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	gethParams "github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"

	"blockEmulator/core"
	"blockEmulator/params"
)

// ---- AutomataDcapV3Attestation 合约的序列化输出布局 ----
// verifyAndAttestOnChain 返回 _serializeOutput 的 abi.encodePacked 结果：
//
//	uint16 quote_version(=3) ++ bytes4 tee_type(=0x00000000, SGX)
//	++ uint8 tcbStatus ++ bytes6 fmspc ++ rawLocalIsvReport(384B)
//
// ISV report（SGX REPORT，384B）内偏移：mrEnclave@48(32B)、mrSigner@112(32B)、
// reportData@320(64B)。
const (
	serializedOutputLen = 2 + 4 + 1 + 6 + 384 // 397

	offTCBStatus  = 6
	offFMSPC      = 7
	offISVReport  = 13
	isvReportLen  = 384
	offMrEnclave  = offISVReport + 48
	offMrSigner   = offISVReport + 112
	offReportData = offISVReport + 320
	reportDataLen = 64
)

// TCBStatus 取值镜像 automata-on-chain-pccs FmspcTcbHelper.sol 的枚举顺序。
const (
	TCBStatusOK                                    = 0
	TCBStatusSWHardeningNeeded                     = 1
	TCBStatusConfigurationNeeded                   = 2
	TCBStatusConfigurationAndSWHardeningNeeded     = 3
	TCBStatusOutOfDate                             = 4
	TCBStatusOutOfDateConfigurationNeeded          = 5
	TCBStatusRevoked                               = 6
	TCBStatusUnrecognized                          = 7
)

// 链上 quote 验证的 gas 上限（完整 DCAP 验证 gas 开销大，这里给足；
// 只读调用回滚快照，不消耗真实手续费）。
const verifyCallGas = 500_000_000

// deployGas 创世部署 AutomataDcapV3Attestation 的 gas 上限。
const deployGas = 100_000_000

// attestationDeployer 创世部署合约的固定部署者地址（确定性，各节点一致，
// 从而 crypto.CreateAddress(deployer, 0) 推出的合约地址全网一致）。
var attestationDeployer = common.BytesToAddress([]byte("tee-attest-deployer"))

// attestationABI 仅保留本流程用到的 constructor 与 verifyAndAttestOnChain。
const attestationABIJSON = `[
	{"type":"constructor","inputs":[
		{"name":"enclaveIdDaoAddr","type":"address"},
		{"name":"enclaveIdHelperAddr","type":"address"},
		{"name":"pckHelperAddr","type":"address"},
		{"name":"tcbDaoAddr","type":"address"},
		{"name":"tcbHelperAddr","type":"address"},
		{"name":"crlHelperAddr","type":"address"},
		{"name":"pcsDaoAddr","type":"address"},
		{"name":"risc0Verifier","type":"address"},
		{"name":"imageId","type":"bytes32"}
	]},
	{"type":"function","name":"verifyAndAttestOnChain","stateMutability":"view",
		"inputs":[{"name":"input","type":"bytes"}],
		"outputs":[{"name":"output","type":"bytes"}]}
]`

var parsedABI = mustParseABI()

func mustParseABI() abi.ABI {
	a, err := abi.JSON(strings.NewReader(attestationABIJSON))
	if err != nil {
		panic(fmt.Sprintf("tee_attestation: bad embedded ABI: %v", err))
	}
	return a
}

// deployedAddr 创世部署得到的合约地址（MaybeDeployAttestationContract 设置）。
var deployedAddr common.Address
var deployed bool

// VerifiedOutput 是合约序列化输出解析后的结构。
type VerifiedOutput struct {
	QuoteVersion uint16
	TEEType      [4]byte
	TCBStatus    uint8
	FMSPC        [6]byte
	MrEnclave    [32]byte
	MrSigner     [32]byte
	ReportData   [reportDataLen]byte
}

// ReportDataForPublicKey 计算 pk_o 与 quote report data 的绑定值：
// reportData = SHA256(pk) || 0^32。与 tee-enclave/attestation 的约定一致。
func ReportDataForPublicKey(publicKey string) [reportDataLen]byte {
	var rd [reportDataLen]byte
	h := sha256.Sum256([]byte(publicKey))
	copy(rd[:sha256.Size], h[:])
	return rd
}

// ParseVerifiedOutput 解析合约 verifyAndAttestOnChain 返回的序列化字节。
func ParseVerifiedOutput(out []byte) (*VerifiedOutput, error) {
	if len(out) != serializedOutputLen {
		return nil, fmt.Errorf("unexpected verified output length %d (want %d)", len(out), serializedOutputLen)
	}
	v := &VerifiedOutput{
		QuoteVersion: uint16(out[0])<<8 | uint16(out[1]),
		TCBStatus:    out[offTCBStatus],
	}
	copy(v.TEEType[:], out[2:6])
	copy(v.FMSPC[:], out[offFMSPC:offISVReport])
	copy(v.MrEnclave[:], out[offMrEnclave:offMrEnclave+32])
	copy(v.MrSigner[:], out[offMrSigner:offMrSigner+32])
	copy(v.ReportData[:], out[offReportData:offReportData+reportDataLen])
	if v.QuoteVersion != 3 {
		return nil, fmt.Errorf("unexpected quote version %d (want 3)", v.QuoteVersion)
	}
	return v, nil
}

// tcbStatusAcceptable 注册准入的 TCB 状态判定：拒绝 OutOfDate / Revoked /
// Unrecognized；SW/Configuration hardening 类提示性状态仍准入。
func tcbStatusAcceptable(s uint8) bool {
	switch s {
	case TCBStatusOK,
		TCBStatusSWHardeningNeeded,
		TCBStatusConfigurationNeeded,
		TCBStatusConfigurationAndSWHardeningNeeded:
		return true
	default:
		return false
	}
}

// ContractAddress 返回链上 attestation 合约地址：优先 params 配置的
// 已部署地址，其次创世部署记录的地址。
func ContractAddress() (common.Address, error) {
	if params.AttestationContractAddr != "" {
		return common.HexToAddress(params.AttestationContractAddr), nil
	}
	if deployed {
		return deployedAddr, nil
	}
	return common.Address{}, fmt.Errorf("attestation contract unavailable: set AttestationContractAddr or AttestationContractBin in paramsConfig.json")
}

// ---- 创世部署 ----

// loadContractBytecode 读取合约创建字节码：支持裸 hex 文件（.bin，可带 0x）
// 或 forge 产物 JSON（取 .bytecode.object 字段）。
func loadContractBytecode(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.TrimSpace(string(data))
	if strings.HasPrefix(s, "{") {
		var artifact struct {
			Bytecode struct {
				Object string `json:"object"`
			} `json:"bytecode"`
		}
		if err := json.Unmarshal(data, &artifact); err != nil {
			return nil, fmt.Errorf("parse forge artifact %s: %v", path, err)
		}
		s = artifact.Bytecode.Object
	}
	bin, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		return nil, fmt.Errorf("decode contract bytecode %s: %v", path, err)
	}
	if len(bin) == 0 {
		return nil, fmt.Errorf("empty contract bytecode %s", path)
	}
	return bin, nil
}

// constructorArgs 从 params 组装构造函数参数（PCCS 栈地址 + Risc0 配置，
// 未配置项退化为零值——此时 quote 验证必然失败，仅用于打通部署逻辑）。
func constructorArgs() ([]interface{}, error) {
	addr := func(key string) common.Address {
		if params.AttestationPCCS != nil {
			if v, ok := params.AttestationPCCS[key]; ok && v != "" {
				return common.HexToAddress(v)
			}
		}
		return common.Address{}
	}
	var imageID [32]byte
	if params.AttestationRisc0ImageID != "" {
		b, err := hex.DecodeString(strings.TrimPrefix(params.AttestationRisc0ImageID, "0x"))
		if err != nil || len(b) != 32 {
			return nil, fmt.Errorf("AttestationRisc0ImageID must be 32-byte hex")
		}
		copy(imageID[:], b)
	}
	return []interface{}{
		addr("enclave_id_dao"),
		addr("enclave_id_helper"),
		addr("pck_helper"),
		addr("tcb_dao"),
		addr("tcb_helper"),
		addr("crl_helper"),
		addr("pcs_dao"),
		common.HexToAddress(params.AttestationRisc0Verifier),
		imageID,
	}, nil
}

// MaybeDeployAttestationContract 在创世状态上部署 AutomataDcapV3Attestation：
// 配置了 params.AttestationContractBin 时由 NewBlockChain 在 statedb 初始化后
// 调用；所有节点启动时执行相同部署（固定 deployer + nonce 0），合约地址与
// 创世状态全网确定一致。未配置则 no-op（保持既有演示行为）。
//
// 返回 (合约地址, 是否本次部署, 错误)。
func MaybeDeployAttestationContract(statedb *state.StateDB, env *core.StEnv,
	chainConfig *gethParams.ChainConfig, vmConfig vm.Config, shardNum int) (common.Address, bool, error) {
	if params.AttestationContractAddr != "" {
		deployedAddr = common.HexToAddress(params.AttestationContractAddr)
		deployed = true
		return deployedAddr, false, nil
	}
	if params.AttestationContractBin == "" {
		return common.Address{}, false, nil
	}

	bin, err := loadContractBytecode(params.AttestationContractBin)
	if err != nil {
		return common.Address{}, false, err
	}
	args, err := constructorArgs()
	if err != nil {
		return common.Address{}, false, err
	}
	ctor, err := parsedABI.Constructor.Inputs.Pack(args...)
	if err != nil {
		return common.Address{}, false, fmt.Errorf("pack constructor args: %v", err)
	}
	initCode := append(bin, ctor...)

	evm := core.BuildEvm(*env, statedb, chainConfig, vmConfig, shardNum)
	evm.TxContext = vm.TxContext{Origin: attestationDeployer, GasPrice: big.NewInt(0)}

	nonce := statedb.GetNonce(attestationDeployer)
	msg := &gethCore.Message{
		From:              attestationDeployer,
		To:                nil, // 合约创建
		Nonce:             nonce,
		Value:             big.NewInt(0),
		GasLimit:          deployGas,
		GasPrice:          big.NewInt(0),
		GasFeeCap:         big.NewInt(0),
		GasTipCap:         big.NewInt(0),
		Data:              initCode,
		SkipNonceChecks:   true,
		SkipFromEOACheck:  true,
	}
	gaspool := new(gethCore.GasPool)
	gaspool.AddGas(deployGas)
	res, err := gethCore.ApplyMessage(evm, msg, gaspool)
	if err != nil {
		return common.Address{}, false, fmt.Errorf("deploy attestation contract failed: %v", err)
	}
	if res == nil || res.Err != nil {
		var execErr interface{}
		if res != nil {
			execErr = res.Err
		}
		return common.Address{}, false, fmt.Errorf("deploy attestation contract execution failed: %v", execErr)
	}

	addr := crypto.CreateAddress(attestationDeployer, nonce)
	if len(statedb.GetCode(addr)) == 0 {
		return common.Address{}, false, fmt.Errorf("deploy attestation contract: no code at %s", addr.Hex())
	}
	deployedAddr = addr
	deployed = true
	return addr, true, nil
}

// ---- 链上 quote 验证 ----

// ChainView 验证所需的链上状态视图（由 rpc_handler 在调用时从
// chain.GlobalChain 构造，避免 tee_attestation 反向依赖 chain 包）。
type ChainView struct {
	Statedb     *state.StateDB
	Env         *core.StEnv
	ChainConfig *gethParams.ChainConfig
	ShardNum    int
}

// VerifyQuoteOnChain 在链上 EVM 中对 attestation 合约发起
// verifyAndAttestOnChain(quote) 只读调用（snapshot + revert，不污染状态）。
// quote 验证失败时合约 revert（Failed_To_Verify_Quote），此处返回 error。
func VerifyQuoteOnChain(view ChainView, quote []byte) (*VerifiedOutput, error) {
	if view.Statedb == nil || view.Env == nil || view.ChainConfig == nil {
		return nil, fmt.Errorf("incomplete chain view")
	}
	addr, err := ContractAddress()
	if err != nil {
		return nil, err
	}
	input, err := parsedABI.Pack("verifyAndAttestOnChain", quote)
	if err != nil {
		return nil, fmt.Errorf("pack verifyAndAttestOnChain: %v", err)
	}

	snapshot := view.Statedb.Snapshot()
	defer view.Statedb.RevertToSnapshot(snapshot) // 只读验证，丢弃一切状态变更

	evm := core.BuildEvm(*view.Env, view.Statedb, view.ChainConfig, vm.Config{}, view.ShardNum)
	caller := common.Address{}
	ret, _, err := evm.Call(caller, addr, input, verifyCallGas, uint256.NewInt(0))
	if err != nil {
		return nil, fmt.Errorf("on-chain quote verification reverted: %v", err)
	}
	out, err := parsedABI.Unpack("verifyAndAttestOnChain", ret)
	if err != nil || len(out) != 1 {
		return nil, fmt.Errorf("unpack verify output: %v", err)
	}
	raw, ok := out[0].([]byte)
	if !ok {
		return nil, fmt.Errorf("unexpected verify output type %T", out[0])
	}
	return ParseVerifiedOutput(raw)
}

// VerifyRegistrationAttestation 是注册阶段的完整认证入口（tee_registry 经
// SetAttestationVerifier 注入的回调）：解码 hex quote → 链上合约验证 →
// TCB 状态准入 → report data 与 pk_o 绑定校验。
func VerifyRegistrationAttestation(attestation, publicKey string, view ChainView) (bool, string) {
	quote, err := hex.DecodeString(strings.TrimPrefix(attestation, "0x"))
	if err != nil || len(quote) == 0 {
		return false, "attestation is neither a sim placeholder nor hex-encoded DCAP quote"
	}
	vo, err := VerifyQuoteOnChain(view, quote)
	if err != nil {
		return false, fmt.Sprintf("DCAP quote verification failed: %v", err)
	}
	if !tcbStatusAcceptable(vo.TCBStatus) {
		return false, fmt.Sprintf("unacceptable TCB status %d", vo.TCBStatus)
	}
	want := ReportDataForPublicKey(publicKey)
	if subtle.ConstantTimeCompare(vo.ReportData[:], want[:]) != 1 {
		return false, "quote report data does not bind the registered public key"
	}
	fmt.Printf("[Demo] DCAP attestation verified on-chain: tcbStatus=%d fmspc=%x mrenclave=%x...\n",
		vo.TCBStatus, vo.FMSPC, vo.MrEnclave[:8])
	return true, ""
}
