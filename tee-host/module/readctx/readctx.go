// Package readctx 定义 enclave pool 复执所需的块级 ReadContext。
//
// master 执行块时，tee-host 的 enclave_handler 在把状态请求转发分片、拿到响应后，
// 顺手把响应记入 ReadContext（捕获初始冷读值）。slave 复执时，enclave_handler 直接从
// ReadContext 取值应答（不转发分片），使 slave 看到与 master 相同的初始状态 -> 复执路径一致。
//
// 详见 ENCLAVE_POOL_DESIGN.md §0 / §5.1 / §5.2。
package readctx

import (
	"encoding/json"
	"fmt"
	"sync"
)

// AccountData 与 pb-enclave-host 的 Account 字段一致（冷读初始值）。
// master 代理 GetAccount 时拿到的是首次冷读响应 = 初始值（后续访问命中 enclave 内 StateDB，
// 不再过 host），故 host sniff 天然捕获初始值，避开 RWSetTx.Accounts 是终值的问题。
type AccountData struct {
	Nonce    int64  `json:"nonce"`
	Balance  string `json:"balance"`   // 十进制字符串（与 proto Account.balance 一致）
	RootHash string `json:"root_hash"` // 账户存储根 hex
	CodeHash []byte `json:"code_hash"` // 代码 hash（base64 in JSON）
}

// ProofMeta 一次读取的 Merkle 凭据（论文 §IV-B2；tee-host sharding.verify_merkle=true
// 时由 master 从分片 ChainProofRpc 捕获，随 ReadContext 广播给 guardian，
// guardian 复执前逐项验证）。
//
//   - State 读：Proof = storage-trie proof，Anchor = 该账户存储根。
//   - Account 读：Proof = state-trie proof，Anchor = 全局 state root。
//   - Code 读：Proof = 同账户的 state-trie proof（enclave 校验 keccak(code)==code_hash）。
type ProofMeta struct {
	Proof     [][]byte `json:"proof,omitempty"`      // trie proof 节点（RLP，可空 = 空树缺席情形）
	Anchor    string   `json:"anchor,omitempty"`     // proof 锚点根 hex（storage_root / state_root）
	StateRoot string   `json:"state_root,omitempty"` // 全局 state root（一致性参考 / stale 检查输入）
	Height    uint64   `json:"height,omitempty"`     // 生成证明时的分片高度（stale 检查输入）
}

// ProofSet 按 (类别, key) 组织的凭据集合；verify_merkle 关闭时始终为空集。
type ProofSet struct {
	States   map[string]ProofMeta // "addr:key" -> 存储证明
	Accounts map[string]ProofMeta // addr -> 账户证明
	Codes    map[string]ProofMeta // addr -> 代码证明
}

func newProofSet() *ProofSet {
	return &ProofSet{
		States:   make(map[string]ProofMeta),
		Accounts: make(map[string]ProofMeta),
		Codes:    make(map[string]ProofMeta),
	}
}

// Count 收集到的凭据总数。
func (ps *ProofSet) Count() int {
	return len(ps.States) + len(ps.Accounts) + len(ps.Codes)
}

// ReadContext 块级读集合：master 捕获、slave 服务。
type ReadContext struct {
	mu           sync.RWMutex
	StateReads   map[string]string      // "addr:key" -> valueHex（冷读初始值）
	AccountReads map[string]AccountData // addr -> 账户冷读初始值
	CodeReads    map[string][]byte      // addr -> 合约代码（冷读）

	Proofs *ProofSet // Merkle 凭据（与上面三组读取一一对应；可为空集）
}

// NewReadContext 创建空的块级 ReadContext。
func NewReadContext() *ReadContext {
	return &ReadContext{
		StateReads:   make(map[string]string),
		AccountReads: make(map[string]AccountData),
		CodeReads:    make(map[string][]byte),
		Proofs:       newProofSet(),
	}
}

func stateKey(addr, key string) string { return addr + ":" + key }

// ---- master 捕获（写） ----

// PutState 记录一次状态冷读（master 转发分片后调用）。
func (rc *ReadContext) PutState(addr, key, valueHex string) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	// 仅记首次冷读：若已存在则不覆盖（enclave 每块每 (addr,key) 只冷读一次，正常不会重复）。
	if _, ok := rc.StateReads[stateKey(addr, key)]; !ok {
		rc.StateReads[stateKey(addr, key)] = valueHex
	}
}

// PutAccount 记录一次账户冷读（master 转发分片后调用）。
func (rc *ReadContext) PutAccount(addr string, a AccountData) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if _, ok := rc.AccountReads[addr]; !ok {
		rc.AccountReads[addr] = a
	}
}

// PutCode 记录一次合约代码冷读（master 转发分片后调用）。
func (rc *ReadContext) PutCode(addr string, code []byte) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if _, ok := rc.CodeReads[addr]; !ok {
		rc.CodeReads[addr] = code
	}
}

// ---- Merkle 凭据捕获（写；verify_merkle=true 时 master 调用） ----

// PutStateProof 记录一次存储读取的凭据（仅首次生效，与 PutState 对应）。
func (rc *ReadContext) PutStateProof(addr, key string, m ProofMeta) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	k := stateKey(addr, key)
	if _, ok := rc.Proofs.States[k]; !ok {
		rc.Proofs.States[k] = m
	}
}

// PutAccountProof 记录一次账户读取的凭据。
func (rc *ReadContext) PutAccountProof(addr string, m ProofMeta) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if _, ok := rc.Proofs.Accounts[addr]; !ok {
		rc.Proofs.Accounts[addr] = m
	}
}

// PutCodeProof 记录一次代码读取的凭据。
func (rc *ReadContext) PutCodeProof(addr string, m ProofMeta) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if _, ok := rc.Proofs.Codes[addr]; !ok {
		rc.Proofs.Codes[addr] = m
	}
}

// ---- slave 服务（读） ----

// ServeState 从 ReadContext 取状态值；缺失返回 ("", false)，由调用方按"分歧/空值"处理。
func (rc *ReadContext) ServeState(addr, key string) (string, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	v, ok := rc.StateReads[stateKey(addr, key)]
	return v, ok
}

// ServeAccount 从 ReadContext 取账户；缺失返回 false。
func (rc *ReadContext) ServeAccount(addr string) (AccountData, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	a, ok := rc.AccountReads[addr]
	return a, ok
}

// ServeCode 从 ReadContext 取合约代码；缺失返回 false。
func (rc *ReadContext) ServeCode(addr string) ([]byte, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	c, ok := rc.CodeReads[addr]
	return c, ok
}

// ---- Merkle 凭据服务（读；guardian 校验用） ----

// ServeStateProof 取一次存储读取的凭据；缺失返回 ("", ProofMeta{}, false)。
func (rc *ReadContext) ServeStateProof(addr, key string) (string, ProofMeta, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	k := stateKey(addr, key)
	v, ok := rc.StateReads[k]
	m := rc.Proofs.States[k]
	// 值缺失但凭据存在：按缺失处理（缺值即分歧）；仅凭据存在时才返回
	if !ok {
		return "", ProofMeta{}, false
	}
	return v, m, true
}

// ServeAccountProof 取账户与其凭据。返回 accountData + 全局 state root。
func (rc *ReadContext) ServeAccountWithRoot(addr string) (AccountData, string, uint64, [][]byte, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	a, ok := rc.AccountReads[addr]
	if !ok {
		return AccountData{}, "", 0, nil, false
	}
	m := rc.Proofs.Accounts[addr]
	return a, m.Anchor, m.Height, m.Proof, true
}

// ServeCodeProof 取代码与其凭据。
func (rc *ReadContext) ServeCodeProof(addr string) ([]byte, string, uint64, [][]byte, bool) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	c, ok := rc.CodeReads[addr]
	if !ok {
		return nil, "", 0, nil, false
	}
	m := rc.Proofs.Codes[addr]
	return c, m.Anchor, m.Height, m.Proof, true
}

// MaxClaimedHeight 读集中声称的最大块高（guardian stale 检查输入）。
func (rc *ReadContext) MaxClaimedHeight() uint64 {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	maxH := uint64(0)
	for _, m := range rc.Proofs.States {
		if m.Height > maxH {
			maxH = m.Height
		}
	}
	for _, m := range rc.Proofs.Accounts {
		if m.Height > maxH {
			maxH = m.Height
		}
	}
	for _, m := range rc.Proofs.Codes {
		if m.Height > maxH {
			maxH = m.Height
		}
	}
	return maxH
}

// ---- 序列化（master → slave 传输） ----

// Marshal 序列化为 JSON（state/account/code 冷读全量；code/account.code_hash 为 base64）。
func (rc *ReadContext) Marshal() ([]byte, error) {
	rc.mu.RLock()
	defer rc.mu.RUnlock()
	// 拷贝到无锁的普通结构再 marshal，避免锁内调用 json.Marshal（其会反射读 map，无写竞争但保持简单）。
	out := &jsonReadContext{
		StateReads:   rc.StateReads,
		AccountReads: rc.AccountReads,
		CodeReads:    rc.CodeReads,
		Proofs:       rc.Proofs,
	}
	return json.Marshal(out)
}

// UnmarshalReadContext 从 JSON 反序列化出 ReadContext（slave 收到 ReplicateExec 后调用）。
func UnmarshalReadContext(data []byte) (*ReadContext, error) {
	var in jsonReadContext
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, fmt.Errorf("unmarshal read context: %w", err)
	}
	if in.StateReads == nil {
		in.StateReads = make(map[string]string)
	}
	if in.AccountReads == nil {
		in.AccountReads = make(map[string]AccountData)
	}
	if in.CodeReads == nil {
		in.CodeReads = make(map[string][]byte)
	}
	if in.Proofs == nil {
		in.Proofs = newProofSet()
	}
	return &ReadContext{
		StateReads:   in.StateReads,
		AccountReads: in.AccountReads,
		CodeReads:    in.CodeReads,
		Proofs:       in.Proofs,
	}, nil
}

// jsonReadContext 是 ReadContext 的可序列化投影（无锁）。
type jsonReadContext struct {
	StateReads   map[string]string      `json:"state_reads"`
	AccountReads map[string]AccountData `json:"account_reads"`
	CodeReads    map[string][]byte      `json:"code_reads"`
	Proofs       *ProofSet              `json:"proofs,omitempty"` // verify_merkle 开启时随行
}
