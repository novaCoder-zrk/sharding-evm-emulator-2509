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
	RpcConfig       *RpcConfig           `mapstructure:"rpc"`           // Web监听配置
	EnclaveConfig   *EnclaveConfig       `mapstructure:"enclave"`       // tee-enclave 通信配置（tcp/vsock）；单节点回退时复用
	ShardingConfig  *ShardingConfig      `mapstructure:"sharding"`      // 分片路由配置（address -> shard）
	EnclavePools    *EnclavePoolsConfig  `mapstructure:"enclave_pools"` // 每分片 enclave pool（master-slave 复执 + 投票）
}

// EnclavePoolsConfig 每分片 enclave pool 配置。
//
// 论文设计：每个 shard 对应一个 enclave pool，pool 内 m 个节点（1 master + m-1 slave）。
// master 执行块并捕获 ReadContext，广播给 slave 复执；slave 复执后投票；master 收齐 c 票回推分片。
//
// 一个 tee-host 进程 = pool 内一个节点。本进程的身份由 Self 指定（shard_id + node_id），
// 据此决定自身角色（master/slave）、监听的 pool_rpc 地址、本节点 enclave 端点，以及 pool 内对端节点。
//
// 单节点回退：若 enclave_pools 缺失或 pools 为空，退化为 m=1,c=1（仅 master，无 slave、不投票），
// 等价当前单 enclave 行为，不破坏存量配置。
type EnclavePoolsConfig struct {
	Mode       string          `mapstructure:"mode"`        // pool 内 host 间通信：tcp | vsock（默认 tcp）
	Quorum     int             `mapstructure:"quorum"`      // c：法定人数（含 master）；默认 ⌊m/2⌋+1
	TimeoutSec int             `mapstructure:"timeout_sec"` // master 等票超时（秒），默认 5
	Pools      [][]PoolNode    `mapstructure:"pools"`       // pools[shardID] = 该分片 pool 的节点列表（m 个）
	Self       PoolSelf        `mapstructure:"self"`        // 本进程身份
	Challenge  *ChallengeConfig `mapstructure:"challenge"`  // 四种 Challenge 检测提交开关（论文 §IV-C2）
}

// ChallengeConfig challenge 流程开关（检测→向源分片 pb-challenge.SubmitChallenge 提交）。
// 链侧还有一道 params.EnableChallenge 受理开关，两侧任一关闭即不产生效果。
type ChallengeConfig struct {
	Enable           bool   `mapstructure:"enable"`              // 总开关；默认 false
	VoteTimeoutSec   int    `mapstructure:"vote_timeout_sec"`    // δ_off：签名收集超时 → Voting challenge；默认 = timeout_sec
	LivenessTauSec   int    `mapstructure:"liveness_timeout_sec"`// τ_live（秒）：guardian 迟迟收不到 ReplicateExec → Liveness challenge；默认 60
	StaleSlackBlocks uint64 `mapstructure:"stale_slack_blocks"`  // τ_slack：读取高度落后分片当前高度超过该值 → Stale challenge；默认 8
}

// PoolSelf 标识本 tee-host 进程在 pool 拓扑中的位置。
type PoolSelf struct {
	ShardID int `mapstructure:"shard_id"` // 本节点所属 pool（= 源分片 ID）
	NodeID  int `mapstructure:"node_id"`  // 本节点在 pools[shard_id] 中的下标
}

// PoolNode pool 内一个节点（= 一个 tee-host + 一个 tee-enclave）。
type PoolNode struct {
	Role    string      `mapstructure:"role"`     // "master" | "slave"
	PoolRpc string      `mapstructure:"pool_rpc"` // 本节点收 ReplicateExec/Vote 的 gRPC 地址 "ip:port"
	Enclave PoolEnclave `mapstructure:"enclave"`  // 本节点的 tee-enclave 端点
}

// PoolEnclave 本节点 tee-enclave 的通信端点（与既有 EnclaveConfig 字段语义一致）。
type PoolEnclave struct {
	TcpHost   string `mapstructure:"tcp_host"`   // TCP 模式下 enclave 地址
	TcpPort   string `mapstructure:"tcp_port"`   // TCP 模式下 enclave 端口
	VsockCID  uint32 `mapstructure:"vsock_cid"`  // vsock 模式下 enclave CID
	VsockPort uint32 `mapstructure:"vsock_port"` // vsock 模式下 enclave 端口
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
	VerifyMerkle   bool     `mapstructure:"verify_merkle"`    // true = 走 ChainProofRpc 拉取状态并携带 Merkle proof（论文 §IV-B2）；默认 false = 原无证明路径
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
	configLog.Infof("[INFO] EnclavePools: mode=%s quorum=%d timeout=%ds pools=%d self=(shard=%d,node=%d)\n",
		Config.EnclavePools.Mode, Config.EnclavePools.Quorum, Config.EnclavePools.TimeoutSec,
		len(Config.EnclavePools.Pools), Config.EnclavePools.Self.ShardID, Config.EnclavePools.Self.NodeID)
	configLog.Infof("[INFO] VerifyMerkle: %v (sharding.verify_merkle)\n", Config.ShardingConfig.VerifyMerkle)
	configLog.Infof("[INFO] Challenge: enable=%v vote_timeout=%ds liveness_tau=%ds stale_slack=%d\n",
		Config.EnclavePools.Challenge.Enable, Config.EnclavePools.Challenge.VoteTimeoutSec,
		Config.EnclavePools.Challenge.LivenessTauSec, Config.EnclavePools.Challenge.StaleSlackBlocks)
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

	// 6. 填充 enclave_pools 配置默认值（含单节点回退）
	applyEnclavePoolsDefaults(config)

	return config, nil
}

// applyEnclavePoolsDefaults 填充 enclave_pools 默认值并处理单节点回退。
//
//   - 若 enclave_pools 缺失或 pools 为空：用旧 enclave 块合成单节点 pool（m=1,c=1，仅 master），
//     等价当前单 enclave 行为。Self 默认 (shard 0, node 0)。
//   - Mode 默认 "tcp"；TimeoutSec 默认 5；Quorum 默认 ⌊m/2⌋+1（诚实多数）。
//   - 每个 PoolNode 的 Enclave 缺省字段从旧 enclave 块继承（tcp_host/tcp_port/vsock_*）。
func applyEnclavePoolsDefaults(config *GlobalConfig) {
	legacy := config.EnclaveConfig // applyEnclaveDefaults 已保证非 nil

	// 单节点回退：enclave_pools 缺失或无 pool
	if config.EnclavePools == nil || len(config.EnclavePools.Pools) == 0 {
		node := PoolNode{
			Role:    "master",
			PoolRpc: "127.0.0.1:17100",
			Enclave: PoolEnclave{
				TcpHost:   legacy.TcpHost,
				TcpPort:   legacy.TcpPort,
				VsockCID:  legacy.VsockCID,
				VsockPort: legacy.VsockPort,
			},
		}
		config.EnclavePools = &EnclavePoolsConfig{
			Mode:       legacy.Mode,
			Quorum:     1,
			TimeoutSec: 5,
			Pools:      [][]PoolNode{{node}},
			Self:       PoolSelf{ShardID: 0, NodeID: 0},
			Challenge:  &ChallengeConfig{VoteTimeoutSec: 5, LivenessTauSec: 60, StaleSlackBlocks: 8},
		}
		return
	}

	pc := config.EnclavePools
	if pc.Mode == "" {
		pc.Mode = legacy.Mode
	}
	if pc.Mode == "" {
		pc.Mode = "tcp"
	}
	if pc.TimeoutSec <= 0 {
		pc.TimeoutSec = 5
	}

	// challenge 子配置默认值（总开关默认关，见 ChallengeConfig 注释）
	if pc.Challenge == nil {
		pc.Challenge = &ChallengeConfig{}
	}
	if pc.Challenge.VoteTimeoutSec <= 0 {
		pc.Challenge.VoteTimeoutSec = pc.TimeoutSec
	}
	if pc.Challenge.LivenessTauSec <= 0 {
		pc.Challenge.LivenessTauSec = 60
	}
	if pc.Challenge.StaleSlackBlocks == 0 {
		pc.Challenge.StaleSlackBlocks = 8
	}

	// 填充每个节点 enclave 端点的缺省字段，并规整 role
	for sid, pool := range pc.Pools {
		for nid := range pool {
			ep := &pool[nid].Enclave
			if ep.TcpHost == "" {
				ep.TcpHost = legacy.TcpHost
			}
			if ep.TcpPort == "" {
				ep.TcpPort = legacy.TcpPort
			}
			if ep.VsockCID == 0 {
				ep.VsockCID = legacy.VsockCID
			}
			if ep.VsockPort == 0 {
				ep.VsockPort = legacy.VsockPort
			}
			if pool[nid].Role == "" {
				pool[nid].Role = "slave"
			}
			_ = sid
		}
	}

	// Quorum 默认：第一个 pool 的节点数的诚实多数 ⌊m/2⌋+1
	if pc.Quorum <= 0 && len(pc.Pools) > 0 {
		m := len(pc.Pools[0])
		if m > 0 {
			pc.Quorum = m/2 + 1
		} else {
			pc.Quorum = 1
		}
	}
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
