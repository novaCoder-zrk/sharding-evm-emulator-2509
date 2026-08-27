// Package challenge 实现 enclave pool 侧四种 Challenge 的检测与提交
// （论文 §IV-C2）。检测点全部挂接在既有流程的异常分支上，仅当
// enclave_pools.challenge.enable=true 时才动作：
//
//   - Correctness：master 收票发现 guardian 复执 hash 不一致（pool_executor.collectVotes）；
//   - Voting：签名收集超时 δ_off，提交已收集投票（pool_executor.collectVotes 超时分支）；
//   - Liveness：guardian 在 τ_live 内未收到任何 ReplicateExec（replica_server 看门狗）；
//   - Stale：guardian 复执前发现读取高度落后分片当前高度超过 τ_slack（replica_server）。
//
// 提交目标是源分片（或本分片）rpc_server 的 pb-challenge.ChallengeApi。
// 链侧还有 params.EnableChallenge 受理开关；两侧任一关闭即无效果。
package challenge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"google.golang.org/grpc"

	pbchallenge "tee-host/module/pb-challenge-go"
	"tee-host/module/partition"
)

// Config 运行参数（conf.EnclavePoolsConfig.Challenge 的拷贝视图）。
type Config struct {
	Enable           bool
	VoteTimeoutSec   int
	LivenessTauSec   int
	StaleSlackBlocks uint64
}

var (
	mu       sync.Mutex
	cfg      Config
	selfID   string // 本节点标识（challenger 身份，演示用 pool_rpc 地址）
	enclaves []string
)

// InitFromConf 由 enclave_pool.InitFromConfig 注入开关配置与本节点身份。
func InitFromConf(c Config, self, masterAddr string) {
	mu.Lock()
	defer mu.Unlock()
	cfg = c
	if self != "" {
		selfID = self
	} else if selfID == "" {
		selfID = masterAddr
	}
}

// SetPoolRoster 记录本 pool 全员名册（voting/liveness 提交证据用）。
func SetPoolRoster(ids []string) {
	mu.Lock()
	defer mu.Unlock()
	enclaves = append([]string(nil), ids...)
}

// Enabled 是否启用检测提交。
func Enabled() bool {
	mu.Lock()
	defer mu.Unlock()
	return cfg.Enable
}

func snapshot() Config {
	mu.Lock()
	defer mu.Unlock()
	return cfg
}

// ---- 四个检测点入口（均为 fire-and-forget，绝不阻塞主流程） ----

// OnHashMismatch Correctness 检测点：guardian 复执 hash 与 master 不一致。
// rwsetBytes 为 master 的 <Te>（RWSetTx 数组 JSON 字节列表拼接前的原始数组）。
func OnHashMismatch(sourceShardID int, blockID string, teJSONList [][]byte) {
	if !Enabled() {
		return
	}
	c := snapshot()
	fmt.Printf("[Demo] Challenge submitted (type=correctness challenger=%s accused=major block=%s)\n",
		challengerLabel(), short(blockID))
	go submit(sourceShardID, &pbchallenge.SubmitChallengeRequest{
		Type:                "correctness",
		ChallengerEnclaveId: selfID,
		AccusedEnclaveId:    "major@" + rosterHead(),
		MasterRwsetBytes:    flattenTxs(teJSONList),
	})
	_ = c
}

// OnVoteTimeout Voting 检测点：δ_off 内未凑齐 c+1 签名，提交已收集投票。
func OnVoteTimeout(sourceShardID int, blockID string, votes []VoteRecord) {
	if !Enabled() {
		return
	}
	ev := make([]map[string]any, 0, len(votes))
	for _, v := range votes {
		ev = append(ev, map[string]any{"enclave_id": v.Voter, "ok": v.OK})
	}
	evidence, _ := json.Marshal(ev)
	fmt.Printf("[Demo] Challenge submitted (type=voting challenger=%s collected_votes=%d block=%s)\n",
		challengerLabel(), len(votes), short(blockID))
	go submit(sourceShardID, &pbchallenge.SubmitChallengeRequest{
		Type:                "voting",
		ChallengerEnclaveId: selfID,
		CollectedVotes:      evidence,
		MasterRwsetBytes:    nil,
	})
}

// WatchLiveness Liveness 看门狗（guardian 侧启动）：τ_live 秒内没收到 master 的
// 任何复执任务则提交挑战。返回停止函数（demo 进程生命周期内一般不触发停止）。
func WatchLiveness(ownShardID int, lastActivity *AtomicHeight) (stop func()) {
	if !Enabled() || ownShardID < 0 {
		return func() {}
	}
	c := snapshot()
	tau := time.Duration(c.LivenessTauSec) * time.Second
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(tau / 2)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				lastH, ago := lastActivity.Get()
				if ago >= tau && lastH > 0 { // 从未活动过（lastH==0）不作为失活依据
					fmt.Printf("[Demo] Challenge submitted (type=liveness challenger=%s claimed_height=%d)\n",
						challengerLabel(), lastH)
					submit(ownShardID, &pbchallenge.SubmitChallengeRequest{
						Type:                "liveness",
						ChallengerEnclaveId: selfID,
						AccusedEnclaveId:    "major@" + rosterHead(),
						ClaimedHeight:       lastH,
					})
				}
			}
		}
	}()
	return func() { close(done) }
}

// CheckStale Stale 检测点（guardian 复执前置检查）：claimed_height 落后分片当前
// 高度超过 τ_slack 视为过期执行。返回是否检出 stale（true → 放弃投票并提交挑战）。
func CheckStale(sourceShardID int, claimedHeight uint64) bool {
	if !Enabled() || claimedHeight == 0 {
		return false
	}
	cur, err := QueryShardHeight(sourceShardID)
	if err != nil {
		return false // 分片不可达时按现有路径放行（OCC 读集校验兜底）
	}
	c := snapshot()
	if cur > claimedHeight && cur-claimedHeight > c.StaleSlackBlocks {
		fmt.Printf("[Demo] Challenge submitted (type=stale challenger=%s claimed_height=%d current_height=%d)\n",
			challengerLabel(), claimedHeight, cur)
		go submit(sourceShardID, &pbchallenge.SubmitChallengeRequest{
			Type:                "stale",
			ChallengerEnclaveId: selfID,
			AccusedEnclaveId:    "major@" + rosterHead(),
			ClaimedHeight:       claimedHeight,
		})
		return true
	}
	return false
}

// ---- 客户端与工具 ----

// VoteRecord 已收集投票存证（pendingBlock 内累计）。
type VoteRecord struct {
	Voter string
	OK    bool
	Hash  string
}

// AtomicHeight 记录最近一次活动高度/时间（看门狗读）。
type AtomicHeight struct {
	mu      sync.Mutex
	height  uint64
	at      time.Time
}

// Bump 记录一次活动。
func (a *AtomicHeight) Bump(h uint64) {
	a.mu.Lock()
	a.height = h
	a.at = time.Now()
	a.mu.Unlock()
}

// Get 返回 (最近高度, 距上次活动的时长)；从未活动时 at 为零值（时长极大）。
func (a *AtomicHeight) Get() (uint64, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.height, time.Since(a.at)
}

// QueryShardHeight 查询指定分片当前高度（ChallengeApi.GetShardHeight）。
func QueryShardHeight(shardID int) (uint64, error) {
	ep := endpointForShard(shardID)
	if ep == "" {
		return 0, fmt.Errorf("no shard endpoint for %d", shardID)
	}
	conn, err := grpc.Dial(ep, grpc.WithInsecure())
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	resp, err := pbchallenge.NewChallengeApiClient(conn).GetShardHeight(context.Background(), &pbchallenge.GetShardHeightRequest{})
	if err != nil {
		return 0, err
	}
	return uint64(resp.GetHeight()), nil
}

// submit 提交挑战到指定分片（fire-and-forget；失败只打日志，不影响主流程）。
func submit(shardID int, req *pbchallenge.SubmitChallengeRequest) {
	ep := endpointForShard(shardID)
	if ep == "" {
		fmt.Printf("[Demo] Challenge submit skipped: no rpc endpoint for shard %d\n", shardID)
		return
	}
	conn, err := grpc.Dial(ep, grpc.WithInsecure())
	if err != nil {
		fmt.Printf("[Demo] Challenge submit failed: %v\n", err)
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := pbchallenge.NewChallengeApiClient(conn).SubmitChallenge(ctx, req)
	if err != nil {
		fmt.Printf("[Demo] Challenge submit failed: %v\n", err)
		return
	}
	fmt.Printf("[Demo] Challenge adjudicated on shard %d (type=%s received=%v successful=%v): %s\n",
		shardID, req.GetType(), resp.GetReceived(), resp.GetSuccessful(), resp.GetReason())
}

// endpointForShard 分片 ID -> rpc_server 地址（shardID<0 取自身所在分片）。
func endpointForShard(shardID int) string {
	if partition.GlobalMap == nil {
		return ""
	}
	sid := shardID
	if sid < 0 {
		sid = 0
	}
	return partition.GlobalMap.GetShardEndpointByShardID(sid)
}

// challengerLabel 本节点标识（缺省 anonymous）。
func challengerLabel() string {
	if selfID == "" {
		return "anonymous"
	}
	return selfID
}

// rosterHead 名册首个成员（accused 标注用；正式分配以链侧 epoch 结果为准）。
func rosterHead() string {
	if len(enclaves) == 0 {
		return "unknown"
	}
	return enclaves[0]
}

func flattenTxs(list [][]byte) []byte {
	var out []byte
	for _, b := range list {
		out = append(out, b...)
		out = append(out, '\n')
	}
	return out
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12] + ".."
	}
	return s
}
