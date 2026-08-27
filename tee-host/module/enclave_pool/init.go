package enclave_pool

// 按配置初始化本节点的 pool 角色（master 或 slave）。

import (
	"fmt"

	"chainmaker.org/chainmaker/logger/v2"

	"tee-host/module/challenge"
	"tee-host/module/conf"
)

// Runtime 本节点 pool 运行时。Master 与 Slave 二者有且其一非 nil。
type Runtime struct {
	Role     string
	Executor *PoolExecutor // master 时非 nil
	Replica  *ReplicaServer // slave 时非 nil
}

// Start 启动本节点 pool 服务。
func (r *Runtime) Start() error {
	if r.Executor != nil {
		return r.Executor.Start()
	}
	if r.Replica != nil {
		return r.Replica.Start()
	}
	return fmt.Errorf("pool runtime has neither executor nor replica")
}

// Stop 停止本节点 pool 服务。
func (r *Runtime) Stop() {
	if r.Executor != nil {
		r.Executor.Stop()
	}
	if r.Replica != nil {
		r.Replica.Stop()
	}
}

var initLog = logger.GetLogger("EnclavePool")

// InitFromConfig 按 config.yml 的 enclave_pools.self 初始化本节点角色。
//
//   - 取 pools[self.shard_id][self.node_id] 作为本节点（越界回退 pool 0 / node 0，记 warn）。
//   - role=master：构造 PoolExecutor（peers=pool 内其余节点），设为 GlobalExecutor。
//   - role=slave：构造 ReplicaServer（masterAddr=pool 内 master 节点的 pool_rpc）。
func InitFromConfig() (*Runtime, error) {
	cfg := conf.Config.EnclavePools
	if cfg == nil || len(cfg.Pools) == 0 {
		return nil, fmt.Errorf("enclave_pools config missing")
	}

	self := cfg.Self
	shardID := self.ShardID
	if shardID < 0 || shardID >= len(cfg.Pools) {
		initLog.Warnf("self.shard_id=%d out of range (pools=%d), fallback to pool 0", shardID, len(cfg.Pools))
		shardID = 0
	}
	pool := cfg.Pools[shardID]
	if len(pool) == 0 {
		return nil, fmt.Errorf("pool %d has no nodes", shardID)
	}
	nodeID := self.NodeID
	if nodeID < 0 || nodeID >= len(pool) {
		initLog.Warnf("self.node_id=%d out of range (pool size=%d), fallback to node 0", nodeID, len(pool))
		nodeID = 0
	}
	selfNode := pool[nodeID]

	// 找 master 节点（slave 投票目标）；master 节点也用于校验本节点角色
	masterAddr := ""
	var slaves []conf.PoolNode
	for i, n := range pool {
		if n.Role == RoleMaster {
			masterAddr = n.PoolRpc
		}
		if i != nodeID {
			slaves = append(slaves, n)
		}
	}

	// Challenge 检测提交配置（论文 §IV-C2；enable=false 时全部检测点空转）
	cc := cfg.Challenge
	if cc == nil {
		cc = &conf.ChallengeConfig{}
	}
	challenge.InitFromConf(challenge.Config{
		Enable:           cc.Enable,
		VoteTimeoutSec:   cc.VoteTimeoutSec,
		LivenessTauSec:   cc.LivenessTauSec,
		StaleSlackBlocks: cc.StaleSlackBlocks,
	}, selfNode.PoolRpc, masterAddr)
	roster := make([]string, 0, len(pool))
	for _, n := range pool {
		roster = append(roster, n.PoolRpc)
	}
	challenge.SetPoolRoster(roster)

	rt := &Runtime{}
	switch selfNode.Role {
	case RoleMaster:
		if masterAddr == "" {
			masterAddr = selfNode.PoolRpc
		}
		exec := NewPoolExecutor(cfg, selfNode, slaves)
		GlobalExecutor = exec
		rt.Role = RoleMaster
		rt.Executor = exec
		initLog.Infof("this node = MASTER (shard=%d, node=%d, pool_rpc=%s, m=%d, c=%d)",
			shardID, nodeID, selfNode.PoolRpc, 1+len(slaves), cfg.Quorum)
	case RoleSlave:
		if masterAddr == "" {
			return nil, fmt.Errorf("slave node %d: no master found in pool %d", nodeID, shardID)
		}
		rt.Role = RoleSlave
		rt.Replica = NewReplicaServer(cfg, selfNode, masterAddr, shardID)
		initLog.Infof("this node = SLAVE (shard=%d, node=%d, pool_rpc=%s, master=%s)",
			shardID, nodeID, selfNode.PoolRpc, masterAddr)
	default:
		return nil, fmt.Errorf("unknown role %q for node %d in pool %d", selfNode.Role, nodeID, shardID)
	}
	return rt, nil
}
