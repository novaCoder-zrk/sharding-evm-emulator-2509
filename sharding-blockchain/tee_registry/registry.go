package tee_registry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"blockEmulator/params"
)

// Status enclave 
const (
	StatusRegistered = "registered"
	StatusRevealed   = "revealed"
	StatusForfeited  = "forfeited" // Reveal 失败/未揭示：没收质押
	StatusSlashed    = "slashed"
)

// EnclaveRecord 一个已注册 enclave 的注册信息与分配结果。
type EnclaveRecord struct {
	EnclaveID   string `json:"enclave_id"`
	PublicKey   string `json:"public_key"`
	Commitment  string `json:"commitment_hex"` // c = Hash(r)
	Attestation string `json:"attestation"`
	NonceHex    string `json:"nonce_hex,omitempty"` // reveal 后才有
	ScoreHex    string `json:"score_hex,omitempty"` // Hash(Re||pk)
	ShardID     uint64 `json:"shard_id,omitempty"`
	IsMajor     bool   `json:"is_major"`
	Status      string `json:"status"`
}

// SlashRecord 一次罚没/奖励事件（challenge 裁决产物）。
type SlashRecord struct {
	Type      string `json:"type"` // correctness|voting|liveness|stale|reveal-forfeit
	EnclaveID string `json:"enclave_id"`
	Amount    string `json:"amount"`
	Reason    string `json:"reason"`
	Success   bool   `json:"successful"` // 裁决是否成立（false=挑战者被罚）
	Height    uint64 `json:"height"`
}

// Registry 链侧内存注册中心（configuration shard 单例）。
type Registry struct {
	mu        sync.Mutex
	shardNum  uint64
	seed      []byte          // Re
	finalized bool
	records   map[string]*EnclaveRecord // eid -> record（插入序见 order）
	order     []string
	stakes    map[string]*big.Int // eid -> 当前质押余量
	slashes   []*SlashRecord      // 罚没/奖励流水（奖励记 beneficiary）
	rewards   map[string]*big.Int // eid -> 累计奖励
	slashTotals map[string]*big.Int // eid -> 累计罚没
}

var (
	globalMu sync.Mutex
	global   *Registry
)

// Global 进程内唯一实例（懒加载；若存在持久化文件则恢复）。
func Global() *Registry {
	globalMu.Lock()
	defer globalMu.Unlock()
	if global == nil {
		global = loadFromDisk()
		if global == nil {
			global = &Registry{
				records:     make(map[string]*EnclaveRecord),
				stakes:      make(map[string]*big.Int),
				rewards:     make(map[string]*big.Int),
				slashTotals: make(map[string]*big.Int),
			}
		}
	}
	return global
}


// SimAttestationPrefix 占位远程证明前缀（无真实 TEE 的演示路径）。
const SimAttestationPrefix = "sim-attest-"

// attestationVerifier 链上远程证明验证器，由 rpc_handler 注入
// （tee_attestation.VerifyRegistrationAttestation：调用链上 Automata DCAP v3
// attestation 合约验证 quote，并校验 report data 与 pk_o 的绑定）。
// 为 nil 时非占位证明一律拒绝。
var attestationVerifier func(attestation, publicKey string) (bool, string)

// SetAttestationVerifier 注入链上验证器（与 SetHeightGetter 同型，避免
// tee_registry 依赖 chain 包造成环形引用）。
func SetAttestationVerifier(f func(attestation, publicKey string) (bool, string)) {
	attestationVerifier = f
}

// verifyAttestation 校验注册附带的远程证明 ρ：
//   - "sim-attest-" 前缀：占位证明，直接通过（演示路径，保持原行为）；
//   - 否则视为 hex 编码的 DCAP v3 quote，委派链上验证器（Automata DCAP
//     合约 verifyAndAttestOnChain）完成认证。
func verifyAttestation(attestation, publicKey string) (bool, string) {
	if attestation == "" {
		return false, "empty attestation"
	}
	if strings.HasPrefix(attestation, SimAttestationPrefix) {
		return true, ""
	}
	if attestationVerifier == nil {
		return false, "attestation is not a sim placeholder and no on-chain DCAP verifier is configured"
	}
	return attestationVerifier(attestation, publicKey)
}

// Register Registration Phase：登记 (e_id, ρ, pk, c=Hash(r)) 并锁定质押。
func (r *Registry) Register(enclaveID, publicKey, commitmentHex, attestation, stakeStr string) (bool, string) {
	if enclaveID == "" || publicKey == "" || commitmentHex == "" {
		return false, "empty field in registration tuple"
	}
	if ok, reason := verifyAttestation(attestation, publicKey); !ok {
		return false, "attestation invalid: " + reason
	}
	stake, ok := new(big.Int).SetString(stakeStr, 10)
	if !ok || stake.Sign() <= 0 {
		return false, "stake must be positive decimal"
	}
	cBytes, err := hex.DecodeString(strip0x(commitmentHex))
	if err != nil || len(cBytes) != sha256.Size {
		return false, fmt.Sprintf("commitment must be %d-byte hex", sha256.Size)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.records[enclaveID]; dup {
		return false, "enclave already registered"
	}
	r.records[enclaveID] = &EnclaveRecord{
		EnclaveID:   enclaveID,
		PublicKey:   publicKey,
		Commitment:  "0x" + hex.EncodeToString(cBytes),
		Attestation: attestation,
		Status:      StatusRegistered,
	}
	r.order = append(r.order, enclaveID)
	r.stakes[enclaveID] = stake
	fmt.Printf("[Demo] Enclave registered: id=%s stake=%s commitment=%s...\n",
		enclaveID, stake.String(), cBytes[:4])
	r.persistLocked()
	return true, ""
}

// Reveal Reveal Phase：揭示 r 并校验 c == Hash(r)；失败按论文没收质押。
func (r *Registry) Reveal(enclaveID, nonceHex string) (bool, string) {
	nBytes, err := hex.DecodeString(strip0x(nonceHex))
	if err != nil || len(nBytes) == 0 {
		return false, "invalid nonce hex"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.records[enclaveID]
	if rec == nil {
		return false, "unknown enclave"
	}
	if rec.Status != StatusRegistered {
		return false, "enclave not awaiting reveal (status=" + rec.Status + ")"
	}
	want := sha256.Sum256(nBytes)
	got := strip0x(rec.Commitment)
	if !equalHex(want[:], got) {
		slashLocked(r, enclaveID, "reveal-forfeit", "commitment mismatch on reveal", nil)
		rec.Status = StatusForfeited
		r.persistLocked()
		return false, "commitment mismatch, stake forfeited"
	}
	rec.NonceHex = "0x" + hex.EncodeToString(nBytes)
	rec.Status = StatusRevealed
	fmt.Printf("[Demo] Enclave reveal accepted: id=%s nonce=%x\n", enclaveID, nBytes)
	r.persistLocked()
	return true, ""
}

// FinalizeEpoch Reveal 后聚合随机数并完成分片分配 + major 选举：
// Re = Hash(r1 ⊕ … ⊕ rk)（k 为已 reveal 者）；S_o = Hash(Re‖pk) mod K；
// 分片内 score 最小者为 major。至少一个诚实参与者保证种子不可预测（论文命题）。
func (r *Registry) FinalizeEpoch(shardNum uint64) (bool, string) {
	if shardNum == 0 {
		return false, "shard_num must be positive"
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	var xor []byte
	count := 0
	for _, rec := range r.records {
		if rec.Status == StatusForfeited {
			continue // 未揭示者已被罚没且不出资 randomness
		}
		n, err := hex.DecodeString(strip0x(rec.NonceHex))
		if err != nil || len(n) == 0 {
			continue
		}
		if xor == nil {
			xor = make([]byte, len(n))
			copy(xor, n)
		} else {
			for i := range xor {
				xor[i] ^= n[i%len(n)]
			}
		}
		count++
	}
	if count == 0 {
		return false, "no enclave revealed its nonce"
	}

	seed := sha256.Sum256(xor)
	r.seed = seed[:]
	r.shardNum = shardNum
	for _, rec := range r.records {
		if rec.Status != StatusRevealed && rec.Status != StatusSlashed {
			continue
		}
		score := sha256.Sum256(append(seed[:], []byte(rec.PublicKey)...))
		rec.ScoreHex = "0x" + hex.EncodeToString(score[:])
		rec.ShardID = new(big.Int).SetBytes(score[:]).Uint64() % shardNum
		rec.IsMajor = false
	}
	// 每分片内 score 最小者为 major
	best := make(map[uint64]string)
	for _, id := range r.order {
		rec := r.records[id]
		if rec.ScoreHex == "" {
			continue
		}
		sid := rec.ShardID
		if cur, ok := best[sid]; !ok {
			best[sid] = id
		} else if rec.ScoreHex < r.records[cur].ScoreHex {
			best[sid] = id
		}
	}
	for sid, id := range best {
		r.records[id].IsMajor = true
		fmt.Printf("[Demo] Pool assignment: shard %d major=%s\n", sid, id)
	}
	r.finalized = true
	r.persistLocked()
	return true, fmt.Sprintf("finalized seed=%x pools=%d", seed[:], len(best))
}

// Finalized 返回是否已完成 epoch 分配。
func (r *Registry) Finalized() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finalized
}

// ---- 查询 ----

// Snapshot 全量导出（RPC GetPoolAssignment / GetStakeLedger 用）。
func (r *Registry) Snapshot() ([]*EnclaveRecord, []byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*EnclaveRecord, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.records[id])
	}
	seed := make([]byte, len(r.seed))
	copy(seed, r.seed)
	return out, seed, r.finalized
}

// StakeEntry 单条质押台账。
type StakeEntry struct {
	EnclaveID    string
	Staked       *big.Int
	SlashedTotal *big.Int
	RewardedTotal *big.Int
	Status       string
}

// Ledger 导出全部质押台账。
func (r *Registry) Ledger() []*StakeEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*StakeEntry, 0, len(r.order))
	for _, id := range r.order {
		e := &StakeEntry{
			EnclaveID:    id,
			Staked:       new(big.Int),
			SlashedTotal: new(big.Int),
			RewardedTotal: new(big.Int),
			Status:       r.records[id].Status,
		}
		if v, ok := r.stakes[id]; ok {
			e.Staked.Set(v)
		}
		if v, ok := r.slashTotals[id]; ok {
			e.SlashedTotal.Set(v)
		}
		if v, ok := r.rewards[id]; ok {
			e.RewardedTotal.Set(v)
		}
		out = append(out, e)
	}
	return out
}

// SlashHistory 罚没/奖励流水副本。
func (r *Registry) SlashHistory() []*SlashRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*SlashRecord, len(r.slashes))
	copy(out, r.slashes)
	return out
}

// ---- 罚没 / 奖励原语（challenge.go 调用） ----

// slashLocked 按 amount 罚没；不足时没收全部余量。需持有 r.mu。
func slashLocked(r *Registry, enclaveID, typ, reason string, amount *big.Int) (actual *big.Int) {
	cur := r.stakes[enclaveID]
	if cur == nil {
		cur = new(big.Int)
		r.stakes[enclaveID] = cur
	}
	actual = new(big.Int)
	if amount == nil || amount.Sign() <= 0 || amount.Cmp(cur) > 0 {
		actual.Set(cur) // 全没
	} else {
		actual.Set(amount)
	}
	cur.Sub(cur, actual)

	total := r.slashTotals[enclaveID]
	if total == nil {
		total = new(big.Int)
		r.slashTotals[enclaveID] = total
	}
	total.Add(total, actual)

	h := uint64(0)
	if heightGetter != nil {
		h = heightGetter()
	}
	r.slashes = append(r.slashes, &SlashRecord{
		Type: typ, EnclaveID: enclaveID, Amount: actual.String(),
		Reason: reason, Success: true, Height: h,
	})
	if rec := r.records[enclaveID]; rec != nil && actual.Sign() > 0 {
		if rec.Status == StatusRevealed || rec.Status == StatusRegistered {
			rec.Status = StatusSlashed
		}
	}
	fmt.Printf("[Demo] Stake slashed: enclave=%s type=%s amount=%s (%s)\n",
		enclaveID, typ, actual.String(), reason)
	return actual
}

// HeightGetter 由 rpc_handler 注入（返回当前分片高度），避免环形依赖 chain 包。
var heightGetter func() uint64

// SetHeightGetter 注入高度查询函数。
func SetHeightGetter(f func() uint64) { heightGetter = f }

// Reward 奖励受益者（挑战者/投票者）。
func (r *Registry) Reward(beneficiary, typ, reason string, amount *big.Int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if amount == nil || amount.Sign() <= 0 {
		amount = big.NewInt(1)
	}
	total := r.rewards[beneficiary]
	if total == nil {
		total = new(big.Int)
		r.rewards[beneficiary] = total
	}
	total.Add(total, amount)
	if r.stakes[beneficiary] == nil {
		r.stakes[beneficiary] = new(big.Int)
	}
	r.stakes[beneficiary].Add(r.stakes[beneficiary], amount)
	h := uint64(0)
	if heightGetter != nil {
		h = heightGetter()
	}
	r.slashes = append(r.slashes, &SlashRecord{
		Type: typ, EnclaveID: beneficiary, Amount: "-" + amount.String(),
		Reason: "reward: " + reason, Success: true, Height: h,
	})
	fmt.Printf("[Demo] Stake rewarded: enclave=%s type=%s amount=%s (%s)\n",
		beneficiary, typ, amount.String(), reason)
}

// Slash 带锁罚没入口（跨包调用用）。amount=nil 表示全额没收。
func (r *Registry) Slash(enclaveID, typ, reason string, amount *big.Int) *big.Int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slashLocked(r, enclaveID, typ, reason, amount)
}

// SlashHalf 罚没一半质押（论文：challenger 获得 slashed 一半）。
func (r *Registry) SlashHalf(enclaveID, typ, reason string) *big.Int {
	r.mu.Lock()
	defer r.mu.Unlock()
	half := new(big.Int).Rsh(new(big.Int).Set(r.stakeOfLocked(enclaveID)), 1)
	return slashLocked(r, enclaveID, typ, reason, half)
}

// stakeOfLocked 需持有 r.mu。
func (r *Registry) stakeOfLocked(id string) *big.Int {
	if v, ok := r.stakes[id]; ok {
		return v
	}
	return new(big.Int)
}

// RejectChallenger 裁决不成立：罚挑战者全部质押。
func (r *Registry) RejectChallenger(challengerID, typ, reason string) {
	r.Slash(challengerID, typ, "rejected: "+reason, nil)
}

// ---- 持久化 ----

func persistPath() string {
	dir := filepath.Join(params.ExpDataRootDir, "database")
	return filepath.Join(dir, "tee_registry.json")
}

func (r *Registry) persistLocked() {
	type persisted struct {
		Finalized bool                       `json:"finalized"`
		SeedHex   string                     `json:"seed_hex,omitempty"`
		ShardNum  uint64                     `json:"shard_num,omitempty"`
		Records   map[string]*EnclaveRecord  `json:"records"`
		Order     []string                   `json:"order"`
		Stakes    map[string]string          `json:"stakes"`
		Slashes   []*SlashRecord             `json:"slashes"`
	}
	p := persisted{
		Finalized: r.finalized,
		ShardNum:  r.shardNum,
		Records:   r.records,
		Order:     r.order,
		Stakes:    make(map[string]string, len(r.stakes)),
		Slashes:   r.slashes,
	}
	if len(r.seed) > 0 {
		p.SeedHex = hex.EncodeToString(r.seed)
	}
	for id, v := range r.stakes {
		p.Stakes[id] = v.String()
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		fmt.Printf("[Demo] tee_registry persist marshal failed: %v\n", err)
		return
	}
	path := persistPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Printf("[Demo] tee_registry mkdir failed: %v\n", err)
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		fmt.Printf("[Demo] tee_registry persist failed: %v\n", err)
	}
}

func loadFromDisk() *Registry {
	data, err := os.ReadFile(persistPath())
	if err != nil {
		return nil
	}
	type persisted struct {
		Finalized bool                      `json:"finalized"`
		SeedHex   string                    `json:"seed_hex"`
		ShardNum  uint64                    `json:"shard_num"`
		Records   map[string]*EnclaveRecord `json:"records"`
		Order     []string                  `json:"order"`
		Stakes    map[string]string         `json:"stakes"`
		Slashes   []*SlashRecord            `json:"slashes"`
	}
	var p persisted
	if err := json.Unmarshal(data, &p); err != nil {
		return nil
	}
	r := &Registry{
		finalized:   p.Finalized,
		shardNum:    p.ShardNum,
		records:     p.Records,
		order:       p.Order,
		stakes:      make(map[string]*big.Int, len(p.Stakes)),
		rewards:     make(map[string]*big.Int),
		slashTotals: make(map[string]*big.Int),
		slashes:     p.Slashes,
	}
	if r.records == nil {
		r.records = make(map[string]*EnclaveRecord)
	}
	if seed, err := hex.DecodeString(p.SeedHex); err == nil {
		r.seed = seed
	}
	for id, s := range p.Stakes {
		if v, ok := new(big.Int).SetString(s, 10); ok {
			r.stakes[id] = v
		}
	}
	return r
}

// Reset 清空注册表（demotool 重跑演示用）。
func (r *Registry) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finalized = false
	r.seed = nil
	r.shardNum = 0
	r.records = make(map[string]*EnclaveRecord)
	r.order = nil
	r.stakes = make(map[string]*big.Int)
	r.rewards = make(map[string]*big.Int)
	r.slashTotals = make(map[string]*big.Int)
	r.slashes = nil
	r.persistLocked()
}

// ---- 小工具 ----

func strip0x(s string) string {
	if len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		return s[2:]
	}
	return s
}

func equalHex(a []byte, hexStr string) bool {
	b, err := hex.DecodeString(hexStr)
	return err == nil && common.Bytes2Hex(a) == common.Bytes2Hex(b)
}

// HashCommitment 供 demotool：c = SHA256(r)。
func HashCommitment(nonce []byte) []byte {
	c := sha256.Sum256(nonce)
	return c[:]
}

// KeccakAddressHash 供测试：keccak 包装（防 crypto 依赖扩散）。
func KeccakHash(data []byte) []byte {
	h := crypto.Keccak256(data)
	return h
}
