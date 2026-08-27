package tee_registry

// registry_test.go —— 注册/质押/Commit-Reveal 与四种 Challenge 裁决的逻辑单测。
// 全部使用临时目录持久化 + map 视图注入，不依赖运行中的链。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"testing"

	"blockEmulator/params"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	params.ExpDataRootDir = t.TempDir()
	return &Registry{
		records:     make(map[string]*EnclaveRecord),
		stakes:      make(map[string]*big.Int),
		rewards:     make(map[string]*big.Int),
		slashTotals: make(map[string]*big.Int),
	}
}

func registerTwo(t *testing.T, r *Registry, nonceA, nonceB []byte) {
	t.Helper()
	cA := sha256.Sum256(nonceA)
	cB := sha256.Sum256(nonceB)
	if ok, why := r.Register("enclave-A", "pk-A", hex.EncodeToString(cA[:]), "sim-attest-demo", "1000"); !ok {
		t.Fatalf("register A: %s", why)
	}
	if ok, why := r.Register("enclave-B", "pk-B", hex.EncodeToString(cB[:]), "sim-attest-demo", "500"); !ok {
		t.Fatalf("register B: %s", why)
	}
}

func TestCommitRevealFinalizeDeterministic(t *testing.T) {
	r1 := testRegistry(t)
	nonceA := []byte{1, 2, 3}
	nonceB := []byte{4, 5, 6}
	registerTwo(t, r1, nonceA, nonceB)
	if ok, why := r1.Reveal("enclave-A", hex.EncodeToString(nonceA)); !ok {
		t.Fatalf("reveal A failed: %s", why)
	}
	if ok, _ := r1.Reveal("enclave-B", hex.EncodeToString(nonceB)); !ok {
		t.Fatal("reveal B failed")
	}
	if ok, _ := r1.FinalizeEpoch(4); !ok {
		t.Fatal("finalize failed")
	}
	recs1, seed1, fin1 := r1.Snapshot()
	if !fin1 || len(seed1) != 32 {
		t.Fatalf("snapshot: fin=%v len=%d", fin1, len(seed1))
	}

	// 相同输入 → 相同分配（确定性）
	for i := 0; i < 3; i++ {
		r := testRegistry(t)
		registerTwo(t, r, nonceA, nonceB)
		r.Reveal("enclave-A", hex.EncodeToString(nonceA))
		r.Reveal("enclave-B", hex.EncodeToString(nonceB))
		ok, _ := r.FinalizeEpoch(4)
		if !ok {
			t.Fatal("finalize iteration failed")
		}
		recs, seed, _ := r.Snapshot()
		if hex.EncodeToString(seed) != hex.EncodeToString(seed1) {
			t.Fatalf("seed not deterministic")
		}
		for j := range recs {
			if recs[j].ShardID != recs1[j].ShardID || recs[j].IsMajor != recs1[j].IsMajor {
				t.Fatalf("assignment not deterministic at iter %d", i)
			}
		}
	}

	// 每个分片至多一个 major
	majorCount := map[uint64]int{}
	for _, rec := range recs1 {
		if rec.IsMajor {
			majorCount[rec.ShardID]++
		}
	}
	for sid, n := range majorCount {
		if n > 1 {
			t.Fatalf("shard %d has %d majors", sid, n)
		}
	}
}

func TestRevealForfeitOnWrongNonce(t *testing.T) {
	r := testRegistry(t)
	registerTwo(t, r, []byte{9, 9}, []byte{8, 8})
	if ok, _ := r.Reveal("enclave-A", hex.EncodeToString([]byte{1, 1, 1})); ok {
		t.Fatal("wrong nonce accepted")
	}
	ledger := r.Ledger()
	for _, e := range ledger {
		if e.EnclaveID == "enclave-A" && (e.Status != StatusForfeited || e.Staked.Sign() != 0) {
			t.Fatalf("forfeit not applied: %+v", e)
		}
		if e.EnclaveID == "enclave-B" && e.Staked.Cmp(big.NewInt(500)) != 0 {
			t.Fatalf("innocent stake changed: %+v", e)
		}
	}
}

type mapView map[string]string

func (m mapView) GetStateHex(addrHex, keyHex string) string { return m[addrHex+"/"+keyHex] }

func TestCorrectnessChallengeBothWays(t *testing.T) {
	r := testRegistry(t)
	registerTwo(t, r, []byte{1}, []byte{2})
	r.Reveal("enclave-A", hex.EncodeToString([]byte{1}))

	view := mapView{"0xaa/0x01": "0x000000000000000000000000000000000000000000000000000000000000007b"} // 链上真实值（GetState().Hex() 全宽 hex）
	type stateRead struct {
		Addr  string `json:"addr"`
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	type rwsetDoc struct {
		ReadSet []stateRead `json:"read_set"`
	}
	teMatch := []rwsetDoc{{ReadSet: []stateRead{
		{Addr: "0xaa", Key: "0x01", Value: "0x000000000000000000000000000000000000000000000000000000000000007b"},
	}}}
	b, _ := json.Marshal(teMatch)

	res := r.Adjudicate(ChallengeRequest{
		Type: TypeCorrectness, ChallengerID: "enclave-B", AccusedID: "enclave-A",
		MasterRwsetBytes: b,
	}, 10, view)
	if res.Successful {
		t.Fatalf("consistent Te should be upheld by chain: %s", res.Reason)
	}
	if got := r.stakeOfLocked("enclave-B"); got.Cmp(big.NewInt(0)) != 0 && got.Cmp(big.NewInt(500)) >= 0 {
		t.Fatalf("challenger should be slashed on reject: %s", got)
	}

	teBad := []rwsetDoc{{ReadSet: []stateRead{
		{Addr: "0xaa", Key: "0x01", Value: "0xdead"},
	}}}
	b2, _ := json.Marshal(teBad)
	res2 := r.Adjudicate(ChallengeRequest{
		Type: TypeCorrectness, ChallengerID: "enclave-B2", AccusedID: "enclave-A",
		MasterRwsetBytes: b2,
	}, 10, view)
	if !res2.Successful {
		t.Fatalf("contradicted Te should lose: %s", res2.Reason)
	}
	if r.stakeOfLocked("enclave-A").Cmp(big.NewInt(500)) != 0 {
		t.Fatalf("accused should lose half of 1000: %s", r.stakeOfLocked("enclave-A"))
	}
}

func TestVotingAndHeightBackedChallenges(t *testing.T) {
	r := testRegistry(t)
	registerTwo(t, r, []byte{3}, []byte{4})

	// Voting：票数不足 + 重放一致 → 罚未投票者。名册未 finalize 时仅罚被指控者。
	votes, _ := json.Marshal([]VoteEvidence{})
	res := r.Adjudicate(ChallengeRequest{
		Type: TypeVoting, ChallengerID: "enclave-B", AccusedID: "enclave-A",
		CollectedVotes: votes,
	}, 5, mapView{})
	if !res.Successful {
		t.Fatalf("voting challenge should pass with no signatures and empty roster replay-supporting Te: %s", res.Reason)
	}

	// 票数已达阈值 → 驳回并罚挑战者
	votesFull, _ := json.Marshal([]VoteEvidence{{EnclaveID: "enclave-B", OK: true}, {EnclaveID: "enclave-A", OK: true}})
	res2 := r.Adjudicate(ChallengeRequest{
		Type: TypeVoting, ChallengerID: "enclave-B", AccusedID: "enclave-A",
		CollectedVotes: votesFull,
	}, 5, mapView{})
	if res2.Successful {
		t.Fatal("sufficient votes should reject challenge")
	}
	if r.stakeOfLocked("enclave-B").Sign() != 0 {
		t.Fatalf("rejected challenger should be slashed fully: got %s", r.stakeOfLocked("enclave-B"))
	}

	// Liveness：落后超过默认 τ=16 → 成功；否则驳回
	rL := testRegistry(t)
	registerTwo(t, rL, []byte{5}, []byte{6})
	okRes := rL.Adjudicate(ChallengeRequest{
		Type: TypeLiveness, ChallengerID: "enclave-B", AccusedID: "enclave-A",
		ClaimedHeight: 10,
	}, 30, mapView{})
	if !okRes.Successful {
		t.Fatalf("liveness beyond tau should succeed: %s", okRes.Reason)
	}
	rejRes := rL.Adjudicate(ChallengeRequest{
		Type: TypeLiveness, ChallengerID: "enclave-B", AccusedID: "enclave-A",
		ClaimedHeight: 25,
	}, 30, mapView{})
	if rejRes.Successful {
		t.Fatalf("within-tau liveness claim must be rejected: %s", rejRes.Reason)
	}

	// Stale：slack 默认 8
	staleOK := rL.Adjudicate(ChallengeRequest{
		Type: TypeStale, ChallengerID: "enclave-B", AccusedID: "enclave-A", ClaimedHeight: 1,
	}, 20, mapView{})
	if !staleOK.Successful {
		t.Fatalf("stale beyond slack should succeed: %s", staleOK.Reason)
	}
}

func mustBig(s string) *big.Int {
	v, _ := new(big.Int).SetString(s, 10)
	return v
}
