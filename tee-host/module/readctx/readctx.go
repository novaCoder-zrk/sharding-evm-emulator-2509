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

// ReadContext 块级读集合：master 捕获、slave 服务。
type ReadContext struct {
	mu           sync.RWMutex
	StateReads   map[string]string      // "addr:key" -> valueHex（冷读初始值）
	AccountReads map[string]AccountData // addr -> 账户冷读初始值
	CodeReads    map[string][]byte      // addr -> 合约代码（冷读）
}

// NewReadContext 创建空的块级 ReadContext。
func NewReadContext() *ReadContext {
	return &ReadContext{
		StateReads:   make(map[string]string),
		AccountReads: make(map[string]AccountData),
		CodeReads:    make(map[string][]byte),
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
	return &ReadContext{
		StateReads:   in.StateReads,
		AccountReads: in.AccountReads,
		CodeReads:    in.CodeReads,
	}, nil
}

// jsonReadContext 是 ReadContext 的可序列化投影（无锁）。
type jsonReadContext struct {
	StateReads   map[string]string      `json:"state_reads"`
	AccountReads map[string]AccountData `json:"account_reads"`
	CodeReads    map[string][]byte      `json:"code_reads"`
}
