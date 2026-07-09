package conf

import (
	// "encoding/json"
	"path/filepath"
	// "fmt"
	// "io"
	// "os"
	"chainmaker.org/chainmaker/logger/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var (
	// CurrentVersion 当前版本
	CurrentVersion = "1.0.0"
	// CurrentBranch 当前版本
	CurrentBranch = ""
	// CurrentCommit 当前版本
	CurrentCommit = ""
	// BuildTime 编译时间
	BuildTime = ""
	// ConfigFilePath 默认配置位置
	ConfigFilePath = "./config/config.yml"

	Config    *GlobalConfig // 全局配置
	configLog *logger.CMLogger
)

type ClientConfig struct {
	SdkConfigPath         string `mapstructure:"sdk_config_path"`
	SignerCertFilePath    string `mapstructure:"signer_cert_file_path"`
	SignerPrivKeyFilePath string `mapstructure:"signer_priv_key_file_path"`
	SignerOrgId           string `mapstructure:"signer_org_id"`
}

type GlobalConfig struct {
	RpcConfig     *RpcConfig     `mapstructure:"rpc"`     // Web监听配置
	EnclaveConfig *EnclaveConfig `mapstructure:"enclave"` // tee-enclave 通信配置（tcp/vsock）
	ShardingConfig *ShardingConfig `mapstructure:"sharding"` // 分片路由配置（address -> shard）
}


type ContractConfig struct {
	ContractName string `mapstructure:"contract_name"` // 合约名称
}

type RpcConfig struct {
	Port           int          `mapstructure:"port"`      // 服务监听的端口号
	BlackList      []string     `mapstructure:"blacklist"` // 黑名单
	RestfulConfig  RstfulConfig `mapstructure:"restful"`   // resultful api 网关
	MaxSendMsgSize int          `mapstructure:"max_send_msg_size"`
	MaxRecvMsgSize int          `mapstructure:"max_recv_msg_size"`
}

// EnclaveConfig tee-host ↔ tee-enclave 通信配置。
// Mode 决定传输方式：tcp（普通环境验证）或 vsock（enclave 环境验证）。
type EnclaveConfig struct {
	Mode            string `mapstructure:"mode"`              // "tcp" | "vsock"，默认 "tcp"
	TcpHost         string `mapstructure:"tcp_host"`          // host->enclave：TCP 模式下 enclave 地址
	TcpPort         string `mapstructure:"tcp_port"`          // host->enclave：TCP 模式下 enclave 端口
	VsockCID        uint32 `mapstructure:"vsock_cid"`         // host->enclave：vsock 模式下 enclave CID
	VsockPort       uint32 `mapstructure:"vsock_port"`        // host->enclave：vsock 模式下 enclave 端口
	ServerTcpHost   string `mapstructure:"server_tcp_host"`   // enclave_server：TCP 模式监听 host
	ServerTcpPort   int    `mapstructure:"server_tcp_port"`   // enclave_server：TCP 模式监听端口
	ServerVsockPort uint32 `mapstructure:"server_vsock_port"` // enclave_server：vsock 模式监听端口
}

// ShardingConfig 分片路由配置。
// tee-host 收到 enclave 的状态查询（GetState/GetAccount/GetCode）时，按 addr 路由到对应分片的 rpc_server。
//   - 默认按 Addr2Shard（地址末 8 hex 字符 mod shard_num）划分，与 sharding-blockchain 一致；
//   - 可选从 partition_file 加载显式 addr->shardID 映射覆盖默认划分。
type ShardingConfig struct {
	ShardNum       int      `mapstructure:"shard_num"`        // 分片总数
	ShardEndpoints []string `mapstructure:"shard_endpoints"`  // shardID -> "ip:port"（分片 rpc_server 地址，如 127.0.0.1:12886）
	PartitionFile  string   `mapstructure:"partition_file"`   // 可选：addr->shardID 的 JSON 文件路径，覆盖默认划分
}



// RstfulConfig rest服务配置
type RstfulConfig struct {
	MaxRespBodySize int `mapstructure:"max_resp_body_size"`
}

func InitLocalConfig(cmd *cobra.Command) error {
	// 1. init config
	config, err := initLocal(cmd)
	if err != nil {
		return err
	}
	// 处理 log config
	configLog = logger.GetLogger("[CONFIG]")

	Config = config

	configLog.Info("[INFO] config loaded successfully")
	// 详细打印Config结构体内容
	configLog.Infof("[INFO] RpcConfig: %+v\n", Config.RpcConfig)
	configLog.Infof("[INFO] EnclaveConfig: %+v\n", Config.EnclaveConfig)
	configLog.Infof("[INFO] ShardingConfig: %+v\n", Config.ShardingConfig)
	return nil
}

// 这个才能处理 yml
func initLocal(cmd *cobra.Command) (*GlobalConfig, error) {
	v := viper.New()

	// 1. load the path of the config files
	ymlFile := ConfigFilePath
	ymlFile = GetAbsPath(ymlFile)
	ConfigFilePath = ymlFile

	// 2. load the config file
	v.SetConfigFile(ymlFile)
	if err := v.ReadInConfig(); err != nil {
		return nil, err
	}

	for _, command := range cmd.Commands() {
		err := v.BindPFlags(command.PersistentFlags())
		if err != nil {
			return nil, err
		}
	}

	// 3. create new CMConfig instance
	config := &GlobalConfig{}
	if err := v.Unmarshal(config); err != nil {
		return nil, err
	}

	// 4. 填充 enclave 通信配置默认值
	applyEnclaveDefaults(config)

	// 5. 填充 sharding 路由配置默认值
	applyShardingDefaults(config)

	return config, nil
}

// applyShardingDefaults 为缺失的 sharding 配置项填充默认值。
func applyShardingDefaults(config *GlobalConfig) {
	if config.ShardingConfig == nil {
		config.ShardingConfig = &ShardingConfig{}
	}
	sc := config.ShardingConfig
	// 默认 1 个分片，rpc_server 指向本机 12886（与 sharding-blockchain rpc_server 默认一致）
	if sc.ShardNum <= 0 {
		sc.ShardNum = 1
	}
	if len(sc.ShardEndpoints) == 0 {
		sc.ShardEndpoints = []string{"127.0.0.1:12886"}
	}
	// PartitionFile 为空则不加载文件，完全按 Addr2Shard 默认划分
}

// applyEnclaveDefaults 为缺失的 enclave 配置项填充默认值，确保 EnclaveConfig 永不为 nil。
func applyEnclaveDefaults(config *GlobalConfig) {
	if config.EnclaveConfig == nil {
		config.EnclaveConfig = &EnclaveConfig{}
	}
	ec := config.EnclaveConfig
	if ec.Mode == "" {
		ec.Mode = "tcp"
	}
	if ec.TcpHost == "" {
		ec.TcpHost = "127.0.0.1"
	}
	if ec.TcpPort == "" {
		ec.TcpPort = "50051"
	}
	if ec.VsockCID == 0 {
		ec.VsockCID = 4
	}
	if ec.VsockPort == 0 {
		ec.VsockPort = 50051
	}
	if ec.ServerTcpHost == "" {
		ec.ServerTcpHost = "0.0.0.0"
	}
	if ec.ServerTcpPort == 0 {
		ec.ServerTcpPort = 5005
	}
	if ec.ServerVsockPort == 0 {
		ec.ServerVsockPort = 5005
	}
}

// GetAbsPath 获取绝对路径
//
//	@param ymlFile
//	@return string
func GetAbsPath(ymlFile string) string {
	if !filepath.IsAbs(ymlFile) {
		ymlFile, _ = filepath.Abs(ymlFile)
	}
	return ymlFile
}
