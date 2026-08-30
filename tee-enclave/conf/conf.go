package conf

import (
	"fmt"

	"github.com/spf13/viper"
)

// EnclaveServerConfig tee-enclave 服务端传输配置。
// Mode 决定监听方式：tcp（普通环境验证）或 vsock（enclave 环境验证）。
// 同一个 Mode 既驱动自身 PutTx 监听，也驱动 enclave→host 取状态的后端选择。
type EnclaveServerConfig struct {
	Mode      string `mapstructure:"mode"`       // "tcp" | "vsock"，默认 "tcp"
	TcpListen string `mapstructure:"tcp_listen"` // 自身 PutTx：mode=tcp 时监听地址，如 "0.0.0.0:50051"
	VsockPort uint32 `mapstructure:"vsock_port"` // 自身 PutTx：mode=vsock 时监听端口，如 50051

	// enclave → host（enclave_server）取状态的对端地址
	HostTcp       string `mapstructure:"host_tcp"`        // mode=tcp：host 的 enclave_server 地址，如 "127.0.0.1:5005"
	HostVsockCID  uint32 `mapstructure:"host_vsock_cid"`  // mode=vsock：host 的 vsock CID
	HostVsockPort uint32 `mapstructure:"host_vsock_port"` // mode=vsock：host 的 enclave_server vsock 端口

	// VerifyMerkle true = 状态读取走 EnclaveProofRpc 并在 enclave 内逐项验证
	// Merkle proof（论文 §IV-B2）；失败即中止执行。默认 false = 原无证明路径。
	// 对端 tee-host 需同步开启 sharding.verify_merkle。
	VerifyMerkle bool `mapstructure:"verify_merkle"`

	// Attestation 远程证明（DCAP v3 quote）生成配置，见 attestation 包。
	Attestation AttestationConfig `mapstructure:"attestation"`
}

// AttestationConfig 远程证明来源配置。Provider 缺省 "sim"（占位证明，
// 链侧 "sim-attest-" 前缀直接通过）；"file" 读取预生成的真实 DCAP v3 quote，
// 由链上 AutomataDcapV3Attestation 合约验证。
type AttestationConfig struct {
	Provider  string `mapstructure:"provider"`   // "sim"（默认）| "file"
	QuoteFile string `mapstructure:"quote_file"` // provider=file：DCAP v3 quote 文件（hex/base64）
	QuoteOut  string `mapstructure:"quote_out"`  // 生成的证明写出路径（供注册 demotool -quotes 读取）
	EnclaveID string `mapstructure:"enclave_id"` // sim 模式的占位 ID（缺省以公钥摘要派生）
}

// Config 全局配置，由 Load 填充。
var Config *EnclaveServerConfig

// Load 从 path 读取 YAML 配置并填充默认值。
func Load(path string) error {
	v := viper.New()
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("read config %s: %w", path, err)
	}

	c := &EnclaveServerConfig{}
	if err := v.Unmarshal(c); err != nil {
		return fmt.Errorf("unmarshal config: %w", err)
	}

	// 默认值
	if c.Mode == "" {
		c.Mode = "tcp"
	}
	if c.TcpListen == "" {
		c.TcpListen = "0.0.0.0:50051"
	}
	if c.VsockPort == 0 {
		c.VsockPort = 50051
	}
	if c.HostTcp == "" {
		c.HostTcp = "127.0.0.1:5005"
	}
	if c.HostVsockCID == 0 {
		c.HostVsockCID = 4
	}
	if c.HostVsockPort == 0 {
		c.HostVsockPort = 5005
	}

	Config = c
	return nil
}
