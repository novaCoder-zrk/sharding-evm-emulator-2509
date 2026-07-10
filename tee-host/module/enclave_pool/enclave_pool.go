// Package enclave_pool 实现每分片 enclave pool 的 master-slave 复执 + 投票。
//
// 一个 tee-host 进程 = pool 内一个节点（master 或 slave），由 config.yml 的
// enclave_pools.self 指定身份。详见 ENCLAVE_POOL_DESIGN.md。
//
//	- master（PoolExecutor）：执行块→捕获 ReadContext→广播 ReplicateExec 给 slave→
//	  收 Vote→达 c 票回推分片（PutRWTx）。串行执行单块（sniff 的 ReadContext 不串块）。
//	- slave（ReplicaServer）：收 ReplicateExec→从 ReadContext 复执→Vote 回 master。
//
// 单节点回退（m=1,c=1）：仅 master，不捕获、不投票，直接 ExecBlock+PutRWTx，等价单 enclave。
package enclave_pool

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"tee-host/module/types"
)

// 角色常量。
const (
	RoleMaster = "master"
	RoleSlave  = "slave"
)

// BlockTask 表示一个待处理的区块（包含所有 CSCTxs）。从原 block_pool 迁移而来。
type BlockTask struct {
	BlockNumber   uint64
	CsctxRoot     []byte
	TxsRlp        [][]byte
	SourceShardID int // 源分片 ID（来自 TxsRequest.shard_id），PutRWTx 据此回推到源分片
}

// rwsetHash 计算 RWSetTx 列表的 canonical hash：
// 逐笔反序列化为 types.RWSetTx → 清空 Sign（各 enclave 私钥不同）→ 重新 JSON 序列化
// （struct 字段顺序确定、slice 顺序保留）→ 拼接 → sha256。
// master 与 slave 跑相同 ExecBlock + 相同 ReadContext → 产出相同 RWSetTxList → hash 一致。
func rwsetHash(rwTxBytesList [][]byte) (string, error) {
	h := sha256.New()
	for i, rwBytes := range rwTxBytesList {
		if len(rwBytes) == 0 {
			// 空_rwset（enclave 内执行失败）：用固定占位，保证 master/slave 一致
			if _, err := h.Write([]byte(fmt.Sprintf("empty#%d;", i))); err != nil {
				return "", err
			}
			continue
		}
		var rw types.RWSetTx
		if err := json.Unmarshal(rwBytes, &rw); err != nil {
			return "", fmt.Errorf("rwsetHash: unmarshal tx#%d: %w", i, err)
		}
		rw.Sign = nil // 去 Sign：各 enclave 私钥不同，不纳入比对
		canonical, err := json.Marshal(rw)
		if err != nil {
			return "", fmt.Errorf("rwsetHash: marshal tx#%d: %w", i, err)
		}
		if _, err := h.Write(canonical); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extractBlockID 从 RWSetTxList 中取出 BlockID（同源块所有 RWSetTx 共享）。
// 取第一个非空 rwset 的 BlockID；全空则用 fallback（blockNumber）。
func extractBlockID(rwTxBytesList [][]byte, blockNumber uint64) string {
	for _, rwBytes := range rwTxBytesList {
		if len(rwBytes) == 0 {
			continue
		}
		var rw types.RWSetTx
		if err := json.Unmarshal(rwBytes, &rw); err == nil && rw.BlockID != "" {
			return rw.BlockID
		}
	}
	return fmt.Sprintf("block-%d", blockNumber)
}
