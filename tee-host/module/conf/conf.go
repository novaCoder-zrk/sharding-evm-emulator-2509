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

	return config, nil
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
