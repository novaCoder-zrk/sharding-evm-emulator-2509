package rwset

import (
	"fmt"
	"sync"

	tee_type "tee-host/module/types"
)

// State 表示一个简单的状态结构，包含地址、键和值

// RWSet 模拟一个状态数据库，用于存储和读取状态
type RWSet struct {
	ReadStore    map[string]tee_type.State // 存储从远程数据库读取的状态
	WriteStore   map[string]tee_type.State // 存储本地修改后的状态
	AccountAddrs []string
	accountSeen  map[string]bool // AccountAddrs 去重（读+写都可能加同一 addr）
}

var GlobalRWset *RWSet

// NewRWSet 创建一个新的 RWSet 实例
func NewRWSet() *RWSet {
	return &RWSet{
		ReadStore:    make(map[string]tee_type.State),
		WriteStore:   make(map[string]tee_type.State),
		AccountAddrs: []string{},
		accountSeen:  make(map[string]bool),
	}
}

// init 确保 GlobalRWset 在包加载时即非 nil，避免状态读取路径 nil 解引用。
// 块级执行时由 BeginTx 每笔 tx 重置为新的 RWSet。
func init() {
	GlobalRWset = NewRWSet()
}

// Read
func (rw *RWSet) AddReadState(addr, key, value string) {
	stateKey := fmt.Sprintf("%s:%s", addr, key)

	state := tee_type.State{
		Addr:  addr,
		Key:   key,
		Value: value,
	}
	rw.ReadStore[stateKey] = state
}

// Write
func (rw *RWSet) AddWriteState(addr, key, value string) {

	stateKey := fmt.Sprintf("%s:%s", addr, key)
	// 块内 lastWriter：即便下面 dedup 不记 WriteSet，geth 的 dirtyStorage 已被写入，
	// 后续 tx 读到该 dirty 值时应依赖本 tx，故无条件更新 lastWriter。
	if GlobalBlock != nil {
		GlobalBlock.markWrite(stateKey)
	}
	if _, exists := rw.ReadStore[stateKey]; exists {
		readState := rw.ReadStore[stateKey]
		if readState.Value == value {
			// no need write back
			delete(rw.WriteStore, stateKey)
			return
		}
	}
	state := tee_type.State{
		Addr:  addr,
		Key:   key,
		Value: value,
	}
	rw.WriteStore[stateKey] = state
}

func (rw *RWSet) AddAccountAddr(addr string) {
	if rw.accountSeen[addr] {
		return
	}
	rw.accountSeen[addr] = true
	rw.AccountAddrs = append(rw.AccountAddrs, addr)
}

// ───────────────────────── 块级依赖追踪 ─────────────────────────
//
// BlockRWSet 跨整块 tx 累加：lastWriter 记每个 state key 最后被哪个 tx 写入；
// deps 记 tx 间依赖——tx_j 读到 tx_i（i<j）写过的 key（命中 enclave 持久 StateDB
// 的 dirtyStorage）时，记 tx_j -> tx_i。EndBlock 输出依赖图，由 handler 回填到
// 各 RWSetTx.Deps，供链上级联回滚（Phase 2）。
//
// GlobalRWset 在 BeginTx 时被设为一个新的 RWSet（代表当前 tx 的读写集），
// 故 request/statedb 既有调用无需改动。
type BlockRWSet struct {
	mu         sync.Mutex
	curIdx     int                    // 当前 tx 在块内的序号
	lastWriter map[string]int         // addr:key -> 最后写入它的 tx 序号
	txHashes   map[int][]byte         // tx 序号 -> tx hash（EndTx 填）
	deps       map[int]map[int]bool   // tx 序号 -> 依赖的 tx 序号集合
}

var GlobalBlock *BlockRWSet

// BeginBlock 开启一块的依赖追踪。
func BeginBlock() {
	GlobalBlock = &BlockRWSet{
		lastWriter: make(map[string]int),
		txHashes:   make(map[int][]byte),
		deps:       make(map[int]map[int]bool),
	}
}

// BeginTx 进入第 i 笔 tx：重置 GlobalRWset 为该 tx 的独立读写集。
func BeginTx(i int) {
	if GlobalBlock == nil {
		GlobalRWset = NewRWSet()
		return
	}
	GlobalBlock.mu.Lock()
	GlobalBlock.curIdx = i
	GlobalBlock.mu.Unlock()
	GlobalRWset = NewRWSet()
}

// EndTx 结束第 i 笔 tx，记录其 tx hash（供后续把依赖序号映射成 tx hash）。
func EndTx(i int, txHash []byte) {
	if GlobalBlock == nil {
		return
	}
	GlobalBlock.mu.Lock()
	GlobalBlock.txHashes[i] = txHash
	GlobalBlock.mu.Unlock()
}

// markWrite 由 AddWriteState 调用：记 lastWriter[stateKey] = curIdx。
func (b *BlockRWSet) markWrite(stateKey string) {
	b.mu.Lock()
	b.lastWriter[stateKey] = b.curIdx
	b.mu.Unlock()
}

// RecordReadDep 在 state_object.getState 命中 dirtyStorage（读到本块先前 tx 写入的值）
// 时调用。若该 key 的 lastWriter 是某个先前 tx（< curIdx），记依赖 curIdx -> lastWriter。
func RecordReadDep(addr, key string) {
	b := GlobalBlock
	if b == nil {
		return
	}
	stateKey := fmt.Sprintf("%s:%s", addr, key)
	b.mu.Lock()
	defer b.mu.Unlock()
	lw, ok := b.lastWriter[stateKey]
	if ok && lw < b.curIdx {
		if b.deps[b.curIdx] == nil {
			b.deps[b.curIdx] = make(map[int]bool)
		}
		b.deps[b.curIdx][lw] = true
	}
}

// EndBlock 返回 {txIdx -> []depTxIdx}，并清理 GlobalBlock/GlobalRWset。
// 调用方（handler）据此把依赖序号映射成 tx hash，回填各 RWSetTx.Deps。
func EndBlock() map[int][]int {
	b := GlobalBlock
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	res := make(map[int][]int, len(b.deps))
	for txIdx, depSet := range b.deps {
		for dep := range depSet {
			res[txIdx] = append(res[txIdx], dep)
		}
	}
	GlobalBlock = nil
	GlobalRWset = NewRWSet() // 恢复非块默认态
	return res
}
