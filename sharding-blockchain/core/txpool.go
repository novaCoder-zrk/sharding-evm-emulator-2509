// the define and some operation of txpool

package core

import (
	"blockEmulator/utils"
	"sync"
	"time"
	"unsafe"

	// "chainmaker.org/chainmaker/pb-go/v2/txpool"
)

type TxPool struct {
	TxQueue   []*Transaction            // transaction Queue
	RelayPool map[uint64][]*Transaction //designed for sharded blockchain, from Monoxide
	lock      sync.Mutex
	// The pending list is ignored
	Locked    map[string]map[uint64]bool  // locked[txhash][shardid] = true/false
	CrossStatus map[string]string     // crossStatus[txhash] = ""(waiting) | "commited" | "reverted"
	// 机制3（Deps 级联）：RWTxRegistry 登记本分片收到的每笔 RWSetTx（按 txHash），供 TryCommit 查其 Deps；
	// DepReverse 反向索引：被依赖 txHash -> 依赖它的 txHash 集合，供前序提交/回滚时唤醒后续。
	RWTxRegistry map[string]*Transaction
	DepReverse   map[string]map[string]bool

}

func NewTxPool() *TxPool {
	return &TxPool{
		TxQueue:   make([]*Transaction, 0),
		RelayPool: make(map[uint64][]*Transaction),
		Locked : make(map[string]map[uint64]bool),  // locked[txhash][shardid] = true/false
		CrossStatus : make(map[string]string),      // crossStatus[txhash] = "waiting" | "commited" | "failed"
		RWTxRegistry: make(map[string]*Transaction),
		DepReverse:   make(map[string]map[string]bool),
	}
}

// Add a transaction to the pool (consider the queue only)
func (txpool *TxPool) AddTx2Pool(tx *Transaction) {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	if tx.Time.IsZero() {
		tx.Time = time.Now()
	}
	txpool.TxQueue = append(txpool.TxQueue, tx)
}

// Add a list of transactions to the pool
func (txpool *TxPool) AddTxs2Pool(txs []*Transaction) {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	for _, tx := range txs {
		if tx.Time.IsZero() {
			tx.Time = time.Now()
		}
		txpool.TxQueue = append(txpool.TxQueue, tx)
	}
}

// add transactions into the pool head
func (txpool *TxPool) AddTxs2Pool_Head(tx []*Transaction) {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	txpool.TxQueue = append(tx, txpool.TxQueue...)
}

// Pack transactions for a proposal
func (txpool *TxPool) PackTxs(max_txs uint64) []*Transaction {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	txNum := max_txs
	if uint64(len(txpool.TxQueue)) < txNum {
		txNum = uint64(len(txpool.TxQueue))
	}
	txs_Packed := txpool.TxQueue[:txNum]
	txpool.TxQueue = txpool.TxQueue[txNum:]
	return txs_Packed
}

// Pack transaction for a proposal (use 'BlocksizeInBytes' to control)
func (txpool *TxPool) PackTxsWithBytes(max_bytes int) []*Transaction {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()

	txNum := len(txpool.TxQueue)
	currentSize := 0
	for tx_idx, tx := range txpool.TxQueue {
		currentSize += int(unsafe.Sizeof(*tx))
		if currentSize > max_bytes {
			txNum = tx_idx
			break
		}
	}

	txs_Packed := txpool.TxQueue[:txNum]
	txpool.TxQueue = txpool.TxQueue[txNum:]
	return txs_Packed
}

// Relay transactions
func (txpool *TxPool) AddRelayTx(tx *Transaction, shardID uint64) {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	_, ok := txpool.RelayPool[shardID]
	if !ok {
		txpool.RelayPool[shardID] = make([]*Transaction, 0)
	}
	txpool.RelayPool[shardID] = append(txpool.RelayPool[shardID], tx)
}

// txpool get locked
func (txpool *TxPool) GetLocked() {
	txpool.lock.Lock()
}

// txpool get unlocked
func (txpool *TxPool) GetUnlocked() {
	txpool.lock.Unlock()
}

// get the length of tx queue
func (txpool *TxPool) GetTxQueueLen() int {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	return len(txpool.TxQueue)
}

// get the length of ClearRelayPool
func (txpool *TxPool) ClearRelayPool() {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	txpool.RelayPool = nil
}

// abort ! Pack relay transactions from relay pool
func (txpool *TxPool) PackRelayTxs(shardID, minRelaySize, maxRelaySize uint64) ([]*Transaction, bool) {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	if _, ok := txpool.RelayPool[shardID]; !ok {
		return nil, false
	}
	if len(txpool.RelayPool[shardID]) < int(minRelaySize) {
		return nil, false
	}
	txNum := maxRelaySize
	if uint64(len(txpool.RelayPool[shardID])) < txNum {
		txNum = uint64(len(txpool.RelayPool[shardID]))
	}
	relayTxPacked := txpool.RelayPool[shardID][:txNum]
	txpool.RelayPool[shardID] = txpool.RelayPool[shardID][txNum:]
	return relayTxPacked, true
}

// abort ! Transfer transactions when re-sharding
func (txpool *TxPool) TransferTxs(addr utils.Address) []*Transaction {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	txTransfered := make([]*Transaction, 0)
	newTxQueue := make([]*Transaction, 0)
	for _, tx := range txpool.TxQueue {
		if tx.Sender == addr {
			txTransfered = append(txTransfered, tx)
		} else {
			newTxQueue = append(newTxQueue, tx)
		}
	}
	newRelayPool := make(map[uint64][]*Transaction)
	for shardID, shardPool := range txpool.RelayPool {
		for _, tx := range shardPool {
			if tx.Sender == addr {
				txTransfered = append(txTransfered, tx)
			} else {
				if _, ok := newRelayPool[shardID]; !ok {
					newRelayPool[shardID] = make([]*Transaction, 0)
				}
				newRelayPool[shardID] = append(newRelayPool[shardID], tx)
			}
		}
	}
	txpool.TxQueue = newTxQueue
	txpool.RelayPool = newRelayPool
	return txTransfered
}

// try to commit a cross-shard transaction -> waiting | commited | reverted
// 机制3：在"自身锁全齐"基础上增加读依赖门控：
//   - 任一读依赖 reverted -> 本 tx reverted（级联回滚）
//   - 任一读依赖未 commited -> waiting（提交等待：后续须等前序提交）
//   - 全部读依赖 commited 且自身锁全齐 -> commited
// 终态（commited/reverted）单调：迟到的回复不翻转终态。
func (txpool *TxPool) TryCommit(txHash string, shardid uint64, lockResult string) string {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	// 已终态：迟到回复不翻转
	if v, ok := txpool.CrossStatus[txHash]; ok && (v == "commited" || v == "reverted") {
		return v
	}
	if lockResult == "failed" {
		txpool.CrossStatus[txHash] = "reverted"
		return "reverted"
	}
	if _, ok := txpool.Locked[txHash]; !ok {
		txpool.Locked[txHash] = make(map[uint64]bool)
	}
	txpool.Locked[txHash][shardid] = true
	return txpool.recheckLocked(txHash)
}

// RecheckCommit 不带新锁结果地重评（供 wakeDependents 在前序提交/回滚后唤醒后续）。
func (txpool *TxPool) RecheckCommit(txHash string) string {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	return txpool.recheckLocked(txHash)
}

// recheckLocked 假设已持锁。重评读依赖 + 自身锁，必要时置终态。返回当前状态。
func (txpool *TxPool) recheckLocked(txHash string) string {
	if v, ok := txpool.CrossStatus[txHash]; ok {
		if v == "reverted" {
			return "reverted"
		}
		if v == "commited" {
			return "commited"
		}
	}
	// 读依赖门控
	if rw, hasRw := txpool.RWTxRegistry[txHash]; hasRw && rw != nil && rw.RWSetTx != nil {
		for _, dep := range rw.RWSetTx.Deps {
			switch txpool.CrossStatus[string(dep)] {
			case "reverted":
				txpool.CrossStatus[txHash] = "reverted"
				return "reverted"
			case "commited":
				// 该依赖已提交，继续
			default:
				// 依赖未提交（""/waiting）-> 等待
				return "waiting"
			}
		}
	}
	// 全部读依赖已提交；查自身锁
	locks, ok := txpool.Locked[txHash]
	if !ok {
		return "waiting"
	}
	for _, locked := range locks {
		if !locked {
			return "waiting"
		}
	}
	txpool.CrossStatus[txHash] = "commited"
	return "commited"
}

// GetCrossStatus 返回 txHash 当前状态（"" 表示 waiting/未定）。
func (txpool *TxPool) GetCrossStatus(txHash string) string {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	return txpool.CrossStatus[txHash]
}

// DependentsOf 返回依赖 txHash 的 txHash 列表（拷贝，调用方可安全遍历）。
func (txpool *TxPool) DependentsOf(txHash string) []string {
	txpool.lock.Lock()
	defer txpool.lock.Unlock()
	res := make([]string, 0)
	if deps, ok := txpool.DepReverse[txHash]; ok {
		for d := range deps {
			res = append(res, d)
		}
	}
	return res
}