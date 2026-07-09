package partition

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
)

// PartitionMap 维护 address → 分片 的映射，供 tee-host 把 enclave 的状态查询
// （GetState/GetAccount/GetCode）路由到正确的分片 rpc_server。
//
// 划分方式（参考 sharding-blockchain）：
//   - 默认：Addr2Shard(addr) = 地址末 8 个 hex 字符 mod ShardNum，与 sharding-blockchain 的 utils.Addr2Shard 一致；
//   - 覆盖：可从文件加载显式 addr -> shardID 映射（LoadFromFile），优先于默认划分。
//
// shardID -> 分片 rpc_server 地址（"ip:port"）由 SetShards 配置。
type PartitionMap struct {
	mu              sync.RWMutex
	ShardNum        int               // 分片总数
	ShardEndpoints  []string          // shardID -> "ip:port"（分片 rpc_server 地址，如 127.0.0.1:12886）
	Address2ShardID map[string]int    // addr -> shardID（文件覆盖 + 运行时缓存）
}

var GlobalMap *PartitionMap

func NewPartitionMap() *PartitionMap {
	return &PartitionMap{
		ShardNum:        0,
		ShardEndpoints:  nil,
		Address2ShardID: make(map[string]int),
	}
}

// Addr2Shard 与 sharding-blockchain 的 utils.Addr2Shard 一致：
// 取地址末 8 个 hex 字符解析为整数，对 shardNum 取模。
// 解析失败时退化为 0（不 panic，避免 tee-host 因单个坏地址崩溃）。
func Addr2Shard(addr string, shardNum int) int {
	if shardNum <= 0 {
		return 0
	}
	last8 := addr
	if len(last8) > 8 {
		last8 = last8[len(last8)-8:]
	}
	num, err := strconv.ParseUint(last8, 16, 64)
	if err != nil {
		return 0
	}
	return int(num) % shardNum
}

// GetShardEndpoint 返回 addr 对应分片的 rpc_server 地址。
// 命中显式映射则用之，否则按 Addr2Shard 计算并缓存；未配置分片时返回空串。
func (p *PartitionMap) GetShardEndpoint(addr string) string {
	p.mu.RLock()
	sid, ok := p.Address2ShardID[addr]
	p.mu.RUnlock()

	if !ok {
		sid = Addr2Shard(addr, p.ShardNum)
		p.mu.Lock()
		p.Address2ShardID[addr] = sid
		p.mu.Unlock()
	}

	if sid < 0 || sid >= len(p.ShardEndpoints) {
		return ""
	}
	return p.ShardEndpoints[sid]
}

// GetShardEndpointByShardID 返回指定 shardID 对应的 rpc_server 地址（供 PutRWTx 按
// 源分片回推 RWSetTx 时路由）。越界或未配置返回空串，由调用方做 guard。
func (p *PartitionMap) GetShardEndpointByShardID(sid int) string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if sid < 0 || sid >= len(p.ShardEndpoints) {
		return ""
	}
	return p.ShardEndpoints[sid]
}

// SetShards 配置分片总数与各分片 rpc_server 地址（shardID -> "ip:port"）。
func (p *PartitionMap) SetShards(shardNum int, endpoints []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ShardNum = shardNum
	p.ShardEndpoints = endpoints
}

// AddPartition 显式设置 addr -> shardID（覆盖默认 Addr2Shard 划分）。
func (p *PartitionMap) AddPartition(addr string, shardID int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Address2ShardID[addr] = shardID
}

// LoadFromFile 从 JSON 文件加载显式 addr -> shardID 映射，覆盖默认划分。
// 文件格式：{"<addrHex>": <shardID>, ...}（与 sharding-blockchain 的 PartitionMap 语义一致）。
func (p *PartitionMap) LoadFromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read partition file %s: %w", path, err)
	}
	var m map[string]int
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("unmarshal partition file %s: %w", path, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for addr, sid := range m {
		p.Address2ShardID[addr] = sid
	}
	return nil
}
