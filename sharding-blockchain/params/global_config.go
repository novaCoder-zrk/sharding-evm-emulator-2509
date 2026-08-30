package params

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
)

var (
	// The following parameters can be set in main.go.
	// default values:
	NodesInShard = 4 // \# of Nodes in a shard.
	ShardNum     = 4 // \# of shards.

	// ShardID 本节点所属分片 ID（由 build.initConfig 在节点启动时按 -s 参数写入）。
	// 供 rpcmodule.SendBlockTxsToTee 填入 TxsRequest.shard_id，tee-host 据此把
	// RWSetTx 经 PutRWTx 回推到源分片。
	ShardID = 0
)

// consensus layer & output file path
var (
	ConsensusMethod = 0 // ConsensusMethod an Integer, which indicates the choice ID of methods / consensuses. Value range: [0, 4), representing [CLPA_Broker, CLPA, Broker, Relay]"

	PbftViewChangeTimeOut = 10000 // The view change threshold of pbft. If the process of PBFT is too slow, the view change mechanism will be triggered.

	Block_Interval = 5000 // The time interval for generating a new block

	MaxBlockSize_global = 2000  // The maximum number of transactions a block contains
	BlocksizeInBytes    = 20000 // The maximum size (in bytes) of block body
	UseBlocksizeInBytes = 0     // Use blocksizeInBytes as the blocksize measurement if '1'.

	InjectSpeed   = 2000   // The speed of transaction injection
	TotalDataSize = 160000 // The total number of txs to be injected
	TxBatchSize   = 16000  // The supervisor read a batch of txs then send them. The size of a batch is 'TxBatchSize'

	BrokerNum            = 10 // The # of Broker accounts used in Broker / CLPA_Broker.
	RelayWithMerkleProof = 0  // When using a consensus about "Relay", nodes will send Tx Relay with proof if "RelayWithMerkleProof" = 1

	ExpDataRootDir     = "expTest"                     // The root dir where the experimental data should locate.
	DataWrite_path     = ExpDataRootDir + "/result/"   // Measurement data result output path
	LogWrite_path      = ExpDataRootDir + "/log"       // Log output path
	DatabaseWrite_path = ExpDataRootDir + "/database/" // database write path

	SupervisorAddr = "127.0.0.1:18800"        // Supervisor ip address
	DatasetFile    = `./selectedTxs_300K.csv` // The raw BlockTransaction data path

	ReconfigTimeGap = 50 // The time gap between epochs. This variable is only used in CLPA / CLPA_Broker now.
	EnvFilePath     = "./env.json"
	AllocFilePath   = "./alloc.json"
	RpcEndPoint     = "localhost:17178" // tee-host rpc endpoint, used by rpcmodule.SendBlockTxsToTee to send CSCTxs to tee-host

	// TeeRpcEndPoints 每分片的 tee-host（enclave pool major 节点）入口，下标 = shardID。
	// 论文设计：每个 shard 对应一个 enclave pool，本分片的 CSCTx 发往本分片 pool 的 major。
	// 为空时回退到单一 RpcEndPoint（兼容单 pool 部署）。
	TeeRpcEndPoints []string

	// EnableChallenge 四种 Challenge 的受理开关（论文 §IV-C2）：1 = 链侧接受并裁决
	// challenge 提交；0 = 受理即拒（注册/质押不受此开关影响）。默认 0。
	EnableChallenge = 0

	// OCC 超时开关：1 = 启用 lock-then-commit 协议的超时回滚（等待锁回复/等待终态
	// 超过 OccTimeoutSec 秒的 RWSetTx 强制回滚 + 强制解锁，防止锁泄漏与依赖级联阻塞）；
	// 0 = 关闭（原行为：OCC 无超时处理，卡死即永久卡死）。默认 0。
	OccTimeoutEnabled = 0
	OccTimeoutSec     = 30

	// GNN 配置分片闭环开关：1 = 启用每分片交易流采集 + 回传 shard 0 + 0 号启动 GNN
	// 产出 address->shard 分配并经 CPartitionMsg 回写 PartitionMap 改变路由；
	// 0 = 关闭（保持 Addr2Shard 路由，零回归）。默认 0。
	EnableGnnStats = 0
	// GnnEpochLen 触发一次 GNN 重分配的区块间隔（区块数）。
	GnnEpochLen = 10000
	// GnnScriptDir 是 run_epoch_allocation.py 所在目录（shard 0 经 exec 调用）。
	GnnScriptDir = "../GNN"
	// GnnPython 是启动 GNN 脚本的解释器。
	GnnPython = "python3"
	// GnnOutDir 是 GNN 输入 CSV / allocation_epoch*.csv 的读写目录。
	GnnOutDir = "../GNN/outputs"

	// ---- TEE 远程认证的链上验证（Automata DCAP v3，论文 §IV-C1 注册阶段 ρ） ----
	// 均缺省为空 = 不启用链上验证，注册退回 "sim-attest-" 占位校验（原行为）。
	//
	// AttestationContractAddr 已部署的 AutomataDcapV3Attestation 合约地址
	// （链外预先部署时直接配置，优先级高于创世部署）。
	AttestationContractAddr = ""
	// AttestationContractBin 合约创建字节码来源：裸 hex 文件（.bin）或 forge
	// 产物 JSON（out/AutomataDcapV3Attestation.sol/AutomataDcapV3Attestation.json）。
	// 配置后各节点在创世状态上确定性部署该合约（见 tee_attestation 包）。
	AttestationContractBin = ""
	// AttestationPCCS 合约构造参数：on-chain PCCS 栈各合约地址，key ∈
	// {enclave_id_dao, enclave_id_helper, pck_helper, tcb_dao, tcb_helper,
	//  crl_helper, pcs_dao}；缺省项按零地址处理（此时 quote 验证必然失败）。
	AttestationPCCS map[string]string
	// AttestationRisc0Verifier / AttestationRisc0ImageID 仅 ZK 路径使用，
	// 链上完整验证（verifyAndAttestOnChain）可留空/零值。
	AttestationRisc0Verifier = ""
	AttestationRisc0ImageID  = ""
)

// network layer
var (
	Delay       int // The delay of network (ms) when sending. 0 if delay < 0
	JitterRange int // The jitter range of delay (ms). Jitter follows a uniform distribution. 0 if JitterRange < 0.
	Bandwidth   int // The bandwidth limit (Bytes). +inf if bandwidth < 0
)

// read from file
type globalConfig struct {
	ConsensusMethod int `json:"ConsensusMethod"`

	PbftViewChangeTimeOut int `json:"PbftViewChangeTimeOut"`

	ExpDataRootDir string `json:"ExpDataRootDir"`

	BlockInterval int `json:"Block_Interval"`

	BlocksizeInBytes    int `json:"BlocksizeInBytes"`
	MaxBlockSizeGlobal  int `json:"BlockSize"`
	UseBlocksizeInBytes int `json:"UseBlocksizeInBytes"`

	InjectSpeed   int `json:"InjectSpeed"`
	TotalDataSize int `json:"TotalDataSize"`

	TxBatchSize          int    `json:"TxBatchSize"`
	BrokerNum            int    `json:"BrokerNum"`
	RelayWithMerkleProof int    `json:"RelayWithMerkleProof"`
	DatasetFile          string `json:"DatasetFile"`
	ReconfigTimeGap      int    `json:"ReconfigTimeGap"`

	Delay       int `json:"Delay"`
	JitterRange int `json:"JitterRange"`
	Bandwidth   int `json:"Bandwidth"`

	EnvFilePath   string `json:"EnvFilePath"`   // the path of env.json
	AllocFilePath string `json:"AllocFilePath"` // the path of alloc.json

	RpcEndPoint string `json:"RpcEndPoint"` // the rpc endpoint of geth

	TeeRpcEndPoints []string `json:"TeeRpcEndPoints"` // 每分片 tee-host 入口（enclave pool major），下标=shardID；可空

	EnableChallenge int `json:"EnableChallenge"` // 1 = 启用四种 Challenge 受理/裁决；0 = 关闭

	OccTimeoutEnabled int `json:"OccTimeoutEnabled"` // 1 = 启用 OCC 超时回滚；0 = 关闭（原行为）
	OccTimeoutSec     int `json:"OccTimeoutSec"`     // OCC 超时阈值（秒）；建议 ≥ 数个出块间隔

	EnableGnnStats int    `json:"EnableGnnStats"` // 1 = 启用 GNN 配置分片闭环；0 = 关闭
	GnnEpochLen    int    `json:"GnnEpochLen"`    // 触发一次 GNN 重分配的区块间隔
	GnnScriptDir   string `json:"GnnScriptDir"`   // run_epoch_allocation.py 所在目录
	GnnPython      string `json:"GnnPython"`      // 启动 GNN 脚本的解释器
	GnnOutDir      string `json:"GnnOutDir"`      // GNN 输入/输出 CSV 读写目录

	AttestationContractAddr  string            `json:"AttestationContractAddr"`  // 已部署的 DCAP attestation 合约地址；可空
	AttestationContractBin   string            `json:"AttestationContractBin"`   // 合约创建字节码文件（hex 或 forge 产物 JSON）；可空
	AttestationPCCS          map[string]string `json:"AttestationPCCS"`          // PCCS 栈构造参数地址；可空
	AttestationRisc0Verifier string            `json:"AttestationRisc0Verifier"` // ZK 路径 Risc0 verifier 地址；可空
	AttestationRisc0ImageID  string            `json:"AttestationRisc0ImageID"`  // ZK 路径 imageID（32B hex）；可空
}

func ReadConfigFile() {
	// read configurations from paramsConfig.json
	data, err := os.ReadFile("paramsConfig.json")
	if err != nil {
		log.Fatalf("Error reading file: %v", err)
	}
	var config globalConfig
	err = json.Unmarshal(data, &config)
	if err != nil {
		log.Fatalf("Error unmarshalling JSON: %v", err)
	}

	// output configurations
	fmt.Printf("Config: %+v\n", config)

	// set configurations to params
	// consensus params
	ConsensusMethod = config.ConsensusMethod

	PbftViewChangeTimeOut = config.PbftViewChangeTimeOut

	// data file params
	ExpDataRootDir = config.ExpDataRootDir
	DataWrite_path = ExpDataRootDir + "/result/"
	LogWrite_path = ExpDataRootDir + "/log"
	DatabaseWrite_path = ExpDataRootDir + "/database/"

	Block_Interval = config.BlockInterval

	MaxBlockSize_global = config.MaxBlockSizeGlobal
	BlocksizeInBytes = config.BlocksizeInBytes
	UseBlocksizeInBytes = config.UseBlocksizeInBytes

	InjectSpeed = config.InjectSpeed
	TotalDataSize = config.TotalDataSize
	TxBatchSize = config.TxBatchSize

	BrokerNum = config.BrokerNum
	RelayWithMerkleProof = config.RelayWithMerkleProof
	DatasetFile = config.DatasetFile

	ReconfigTimeGap = config.ReconfigTimeGap

	// network params
	Delay = config.Delay
	JitterRange = config.JitterRange
	Bandwidth = config.Bandwidth

	// 输入文件
	EnvFilePath = config.EnvFilePath
	AllocFilePath = config.AllocFilePath
	RpcEndPoint = config.RpcEndPoint
	TeeRpcEndPoints = config.TeeRpcEndPoints

	if config.EnableChallenge != 0 {
		EnableChallenge = 1
	} else {
		EnableChallenge = 0
	}

	if config.OccTimeoutEnabled != 0 {
		OccTimeoutEnabled = 1
	} else {
		OccTimeoutEnabled = 0
	}
	if config.OccTimeoutSec > 0 {
		OccTimeoutSec = config.OccTimeoutSec
	} else {
		OccTimeoutSec = 30
	}

	if config.EnableGnnStats != 0 {
		EnableGnnStats = 1
	} else {
		EnableGnnStats = 0
	}
	if config.GnnEpochLen > 0 {
		GnnEpochLen = config.GnnEpochLen
	} else {
		GnnEpochLen = 10000
	}
	if config.GnnScriptDir != "" {
		GnnScriptDir = config.GnnScriptDir
	}
	if config.GnnPython != "" {
		GnnPython = config.GnnPython
	}
	if config.GnnOutDir != "" {
		GnnOutDir = config.GnnOutDir
	}

	// TEE 远程认证链上验证配置（缺省为空 = 保持 "sim-attest-" 占位路径）
	AttestationContractAddr = config.AttestationContractAddr
	AttestationContractBin = config.AttestationContractBin
	AttestationPCCS = config.AttestationPCCS
	AttestationRisc0Verifier = config.AttestationRisc0Verifier
	AttestationRisc0ImageID = config.AttestationRisc0ImageID
}

// TeeEndPointForShard 返回指定分片应拨的 tee-host 入口：
// 优先 TeeRpcEndPoints[shardID]（每分片独立 enclave pool），越界/未配置回退 RpcEndPoint。
func TeeEndPointForShard(shardID int) string {
	if shardID >= 0 && shardID < len(TeeRpcEndPoints) && TeeRpcEndPoints[shardID] != "" {
		return TeeRpcEndPoints[shardID]
	}
	return RpcEndPoint
}
