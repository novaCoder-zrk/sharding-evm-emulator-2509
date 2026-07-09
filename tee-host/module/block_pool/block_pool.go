package block_pool

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"tee-host/module/request/request_chain"
	"tee-host/module/request/request_enclave"
	"tee-host/module/types"
)

// BlockTask 表示一个待处理的区块（包含所有 CSCTxs）
type BlockTask struct {
	BlockNumber   uint64
	CsctxRoot     []byte
	TxsRlp        [][]byte
	SourceShardID int // 源分片 ID（来自 TxsRequest.shard_id），PutRWTx 据此回推到源分片
}

// BlockPool 区块级任务池，缓冲多个区块的 CSCTxs
type BlockPool struct {
	queue chan *BlockTask
	stop  chan struct{}
	wg    sync.WaitGroup
}

var GlobalBlockPool *BlockPool

// NewBlockPool 创建区块池并启动后台 worker
// workerCount: 并发处理区块的 worker 数量
// queueSize: 缓冲队列大小
func NewBlockPool(workerCount, queueSize int) *BlockPool {
	bp := &BlockPool{
		queue: make(chan *BlockTask, queueSize),
		stop:  make(chan struct{}),
	}
	for i := 0; i < workerCount; i++ {
		bp.wg.Add(1)
		go bp.worker(i)
	}
	fmt.Printf("BlockPool started with %d workers, queue size %d\n", workerCount, queueSize)
	return bp
}

// Submit 提交一个区块任务，非阻塞（队列满时阻塞）
func (bp *BlockPool) Submit(task *BlockTask) {
	bp.queue <- task
}

// Stop 停止所有 worker
func (bp *BlockPool) Stop() {
	close(bp.stop)
	bp.wg.Wait()
	fmt.Println("BlockPool stopped")
}

// worker 后台处理区块任务
func (bp *BlockPool) worker(id int) {
	defer bp.wg.Done()
	for {
		select {
		case <-bp.stop:
			fmt.Printf("BlockPool worker %d stopped\n", id)
			return
		case task := <-bp.queue:
			bp.processBlock(id, task)
		}
	}
}

// processBlock 处理一个区块中的所有 CSCTxs
// 一次 ExecBlock 让 enclave 用持久 StateDB 顺序执行整块（tx2 可见 tx1 的写，且记录块内依赖），
// 再将各 RWSetTx（已含 Deps）逐笔推回源分片。
func (bp *BlockPool) processBlock(workerID int, task *BlockTask) {
	fmt.Printf("[Worker %d] Processing block %d with %d CSCTxs\n",
		workerID, task.BlockNumber, len(task.TxsRlp))

	if len(task.TxsRlp) == 0 {
		return
	}

	// 一次 ExecBlock：enclave 顺序执行整块，返回每笔 tx 的 RWSetTx 字节（含块内依赖 Deps）
	rwTxBytesList, err := requst_enclave.ExecBlock(task.TxsRlp)
	if err != nil {
		fmt.Printf("[Worker %d] Block %d: ExecBlock failed: %v\n", workerID, task.BlockNumber, err)
		return
	}

	// 逐笔回推到源分片（Deps 已内嵌各 RWSetTx，PutRWTx 流程不变）
	pushedCnt := 0
	for i, rwBytes := range rwTxBytesList {
		if len(rwBytes) == 0 {
			fmt.Printf("[Worker %d] Block %d tx %s: empty rwset (exec failed in enclave)\n",
				workerID, task.BlockNumber, txLabel("", i))
			continue
		}
		if err := request_chain.PutRWTx(rwBytes, task.SourceShardID); err != nil {
			fmt.Printf("[Worker %d] Block %d tx %s: PutRWTx failed: %v\n",
				workerID, task.BlockNumber, txLabel(extractTxHash(rwBytes), i), err)
			continue
		}
		pushedCnt++
	}

	fmt.Printf("[Worker %d] Block %d done: rwset pushed %d/%d\n",
		workerID, task.BlockNumber, pushedCnt, len(task.TxsRlp))
}

// extractTxHash 从 RWSetTx 字节中 best-effort 解析出原始交易 hash（hex）。
// 仅用于日志标识；解析失败返回空串，不影响主流程。
// 注意：返回的 rwBytes 仍为 TEE 签名后的原始字节，不重 marshal，签名不被破坏。
func extractTxHash(rwBytes []byte) string {
	var rw types.RWSetTx
	if err := json.Unmarshal(rwBytes, &rw); err != nil {
		return ""
	}
	if len(rw.TxHash) == 0 {
		return ""
	}
	return hex.EncodeToString(rw.TxHash)
}

// txLabel 返回用于日志的交易标识：优先用 tx hash（截断 hex），否则用数组下标
func txLabel(txHash string, index int) string {
	if txHash != "" {
		if len(txHash) > 16 {
			return "0x" + txHash[:16] + "…"
		}
		return "0x" + txHash
	}
	return fmt.Sprintf("#%d", index)
}
