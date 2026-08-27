package tee_registry

// challenge.go —— 四种 Challenge 的链侧裁决（论文 §IV-C2）。
//
// 对应关系与简化（均已在各裁决函数注释说明）：
//
//  (i) Correctness：论文要求链上按 read set 重放冲突的 update transactions 并与
//      <Te> 比对。本实现以「读集重放」近似：Te.ReadSet 的每个 <A,k,v> 与分片
//      当前状态逐项比对（与 OCC LockState 同一语义）；任一项矛盾即证明 major
//      基于错误状态产出结果 → 罚没 major、挑战者得一半并接任 major（接任记录
//      于日志/台账，pool 内实际换主由部署配置承载）。
//  (ii) Voting：超时后提交已收集签名；裁决按重放是否支持 Te 决定罚没对象
//      （支持→罚未投票者并分配给投票者；反对→罚投赞成票者），再补一个
//      “票数已达阈值即驳回”的前置检查。
//  (iii) Liveness：height_s − height_m > τ_live 即成立，罚 major 一半给首个
//       成功挑战者。
//  (iv) Stale：论文用 guardian 轻客户端 + QC 头部证据；本实现由分片自证当前
//       高度，claimed_height 落后超过 τ_slack 即成立。
//
// 开关：params.EnableChallenge == 0 时 rpc_handler 直接拒绝受理。

import (
	"encoding/json"
	"fmt"
	"math/big"
)

// ChallengeType 四种 challenge 类型常量。
const (
	TypeCorrectness = "correctness"
	TypeVoting      = "voting"
	TypeLiveness    = "liveness"
	TypeStale       = "stale"
)

// 默认阈值（提交方未显式携带时使用）。
const (
	DefaultLivenessTauBlocks = 16 // τ_live：块差阈值（演示节点出块间隔较大，取保守值）
	DefaultStaleSlackBlocks  = 8  // τ_slack：新鲜度松弛窗口
	DefaultVoteNeedCount     = 2  // Voting：视为已凑齐的最少签名数（演示 pool m=2,c=2）
)

// ChallengeRequest 与 pb-challenge SubmitChallengeRequest 字段对应（解耦 proto 便于单测）。
type ChallengeRequest struct {
	Type             string // correctness|voting|liveness|stale
	ChallengerID     string
	AccusedID        string // 通常为 major
	MasterRwsetBytes []byte // <Te>：RWSetTx 数组 JSON
	CollectedVotes   []byte // Voting 用：[{"enclave_id","ok"}] JSON
	ClaimedHeight    uint64 // Liveness=height_m；Stale=读取时声称的块高
	Threshold        uint64 // 0 → 各类型默认值
}

// ChallengeResult 裁决结论。
type ChallengeResult struct {
	Successful bool
	Reason     string
}

// VoteEvidence Voting challenge 的单条签名存证。
type VoteEvidence struct {
	EnclaveID string `json:"enclave_id"`
	OK        bool   `json:"ok"`
}

// ReadView 供裁决读取分片当前状态的抽象接口（rpc_handler 注入
// GlobalChain.Statedb 包装；单测注入 map 实现）。
type ReadView interface {
	GetStateHex(addrHex, keyHex string) string
}

// Adjudicate 入口。height 为本分片当前高度。
func (r *Registry) Adjudicate(req ChallengeRequest, height uint64, view ReadView) *ChallengeResult {
	switch req.Type {
	case TypeCorrectness:
		return r.adjudicateCorrectness(req, view)
	case TypeVoting:
		return r.adjudicateVoting(req, view)
	case TypeLiveness:
		return r.adjudicateHeightBacked(req, height, TypeLiveness, DefaultLivenessTauBlocks,
			"major failed to produce results within liveness threshold")
	case TypeStale:
		return r.adjudicateHeightBacked(req, height, TypeStale, DefaultStaleSlackBlocks,
			"execution based on stale headers beyond freshness slack")
	default:
		return &ChallengeResult{Successful: false, Reason: "unknown challenge type: " + req.Type}
	}
}

// ---- (i) Correctness ----

func (r *Registry) adjudicateCorrectness(req ChallengeRequest, view ReadView) *ChallengeResult {
	rwList, err := decodeRWSets(req.MasterRwsetBytes)
	if err != nil || len(rwList) == 0 {
		r.RejectChallenger(req.ChallengerID, TypeCorrectness, "evidence <Te> missing/unreadable")
		return &ChallengeResult{Successful: false, Reason: "invalid Te evidence"}
	}
	bad := firstReadContradiction(rwList, view)
	if bad == "" {
		r.RejectChallenger(req.ChallengerID, TypeCorrectness, "on-chain read replay supports Te")
		return &ChallengeResult{Successful: false, Reason: "replay contradicts nothing, challenger punished"}
	}
	half := r.SlashHalf(req.AccusedID, TypeCorrectness, "replayed read contradicts Te ("+bad+")")
	r.Reward(req.ChallengerID, TypeCorrectness, "correctness challenge upheld", new(big.Int).Rsh(half, 1))
	fmt.Printf("[Demo] Pool rotation recorded: challenger %s becomes major of %s (config-level)\n",
		req.ChallengerID, req.AccusedID)
	return &ChallengeResult{Successful: true, Reason: "correctness violation confirmed: " + bad}
}

// firstReadContradiction 找到第一个与当前状态矛盾的读取项，返回描述；
// 全部一致返回空串。（accounts/balance 属终值不可比，故只重放存储读取，
// 与 OCC LockState 校验范围一致。）
func firstReadContradiction(rwList []*rwSetLite, view ReadView) string {
	for _, rw := range rwList {
		for _, rs := range rw.ReadSet {
			cur := lower(view.GetStateHex(rs.Addr, rs.Key))
			claimed := lower(rs.Value)
			if cur == "" || claimed == "" {
				continue // 链上无此键或证据缺值：无法判定，跳过（缺席不构成罪证）
			}
			if strip0x(cur) != strip0x(claimed) {
				return fmt.Sprintf("addr=%s key=%s te=%s chain=%s", rs.Addr, rs.Key, short(claimed), short(cur))
			}
		}
	}
	return ""
}

// ---- (ii) Voting ----

func (r *Registry) adjudicateVoting(req ChallengeRequest, view ReadView) *ChallengeResult {
	var votes []VoteEvidence
	if len(req.CollectedVotes) > 0 {
		if err := json.Unmarshal(req.CollectedVotes, &votes); err != nil {
			votes = nil
		}
	}
	need := int(req.Threshold)
	if need <= 0 {
		need = DefaultVoteNeedCount
	}
	// 已凑齐法定人数 → 挑战不成立（liveness 无虞）
	if len(votes) >= need {
		r.RejectChallenger(req.ChallengerID, TypeVoting, "enough signatures already collected")
		return &ChallengeResult{Successful: false, Reason: "signatures sufficient"}
	}

	// 重放决定罚没方向：
	//   - 重放支持 Te（读集一致）→ 罚未投票者，分给已投票者；
	//   - 重放反对 Te              → 罚投赞成票者，分给未投票者。
	contra := false
	if rwList, err := decodeRWSets(req.MasterRwsetBytes); err == nil && len(rwList) > 0 {
		contra = firstReadContradiction(rwList, view) != ""
	} else {
		contra = true // 无法验证结果真伪时从紧：视为结果不可信
	}

	votedOK := make(map[string]bool)
	abstained := make(map[string]bool)
	for _, v := range votes {
		if v.OK {
			votedOK[v.EnclaveID] = true
		} else {
			abstained[v.EnclaveID] = true
		}
	}
	// 名册：优先用已完成 epoch 分配的注册名册；否则只惩罚被指控者
	roster := map[string]bool{}
	recs, _, fin := r.Snapshot()
	if fin && len(recs) > 0 {
		for _, rec := range recs {
			if rec.Status != StatusForfeited {
				roster[rec.EnclaveID] = true
			}
		}
	} else {
		roster[req.AccusedID] = true
	}

	typ := TypeVoting
	reasonFmt := func() string {
		if contra {
			return "replay contradicts Te: pro-voters slashed, redistributed to abstainers"
		}
		return "Te confirmed: non-voters slashed, redistributed to voters"
	}
	punishedTotal := new(big.Int)
	if contra {
		for id := range votedOK {
			punishedTotal.Add(punishedTotal, r.Slash(id, typ, reasonFmt(), nil))
		}
		share := distributeShare(punishedTotal, len(abstained)+1)
		for id := range abstained {
			r.Reward(id, typ, reasonFmt(), share)
		}
		r.Reward(req.ChallengerID, typ, reasonFmt(), share)
	} else {
		for id := range roster {
			if _, v := votedOK[id]; v {
				continue
			}
			punishedTotal.Add(punishedTotal, r.Slash(id, typ, reasonFmt(), nil))
		}
		share := distributeShare(punishedTotal, len(votedOK)+1)
		for id := range votedOK {
			r.Reward(id, typ, reasonFmt(), share)
		}
		r.Reward(req.ChallengerID, typ, reasonFmt(), share)
	}
	return &ChallengeResult{Successful: true, Reason: reasonFmt()}
}

// ---- (iii)(iv) 高度背书的裁决（Liveness / Stale 共用骨架） ----

func (r *Registry) adjudicateHeightBacked(req ChallengeRequest, height uint64, typ string, defTau uint64, reasonOnSuccess string) *ChallengeResult {
	tau := req.Threshold
	if tau <= 0 {
		tau = defTau
	}
	if height <= req.ClaimedHeight+tau {
		r.RejectChallenger(req.ChallengerID, typ, "accused within freshness/liveness bounds")
		return &ChallengeResult{Successful: false,
			Reason: fmt.Sprintf("rejected: height=%d claimed=%d tau=%d", height, req.ClaimedHeight, tau)}
	}
	half := r.SlashHalf(req.AccusedID, typ, reasonOnSuccess)
	r.Reward(req.ChallengerID, typ, typ+" challenge upheld", new(big.Int).Rsh(half, 1))
	fmt.Printf("[Demo] Pool rotation recorded: challenger %s to replace %s as major (config-level)\n",
		req.ChallengerID, req.AccusedID)
	return &ChallengeResult{Successful: true,
		Reason: fmt.Sprintf("%s confirmed: height=%d claimed=%d tau=%d", typ, height, req.ClaimedHeight, tau)}
}

// ---- 工具 ----

// rwSetLite 只取 adjudication 所需字段（避免依赖 tee-host/types 结构体直拷）。
type rwSetLite struct {
	ReadSet []struct {
		Addr  string `json:"addr"`
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"read_set"`
}

func decodeRWSets(data []byte) ([]*rwSetLite, error) {
	var out []*rwSetLite
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func distributeShare(total *big.Int, n int) *big.Int {
	if total.Sign() <= 0 {
		total = big.NewInt(1)
	}
	if n <= 0 {
		n = 1
	}
	return new(big.Int).Div(total, big.NewInt(int64(n)))
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'F' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func short(s string) string {
	if len(s) > 10 {
		return s[:8] + ".."
	}
	return s
}
