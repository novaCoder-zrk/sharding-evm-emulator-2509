package enclave_pool

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"

	"chainmaker.org/chainmaker/logger/v2"
	"google.golang.org/grpc"

	"tee-host/module/challenge"
	"tee-host/module/conf"
	"tee-host/module/handler/enclave_handler"
	pbpool "tee-host/module/pb-pool-go"
	"tee-host/module/request/request_chain"
	requst_enclave "tee-host/module/request/request_enclave"
	"tee-host/module/types"

	"google.golang.org/grpc/peer"
)

// GlobalExecutor 本进程的 master 执行器（master 进程启动时设置，slave 进程为 nil）。
// chain_handler.SendTxs 通过 Submit 提交区块任务。
var GlobalExecutor *PoolExecutor

// Submit 向本进程 master 执行器提交一个区块任务。返回 false 表示本进程非 master（slave）。
func Submit(task *BlockTask) bool {
	if GlobalExecutor == nil {
		return false
	}
	GlobalExecutor.Submit(task)
	return true
}

// PoolExecutor master 侧执行器：执行块 + 捕获 ReadContext + 广播复执 + 收投票 + 达法定人数回推。
type PoolExecutor struct {
	pbpool.UnimplementedPoolRpcServer
	log    *logger.CMLogger
	mode   string
	self   conf.PoolNode // 本节点（master）
	slaves []conf.PoolNode
	m      int // pool 节点数
	c      int // 法定人数
	timeout time.Duration

	queue chan *BlockTask
	stop  chan struct{}
	wg    sync.WaitGroup

	grpcServer *grpc.Server

	// pending blocks：Vote RPC 据 block_id 路由到对应 pendingBlock。
	voteMu  sync.Mutex
	pending map[string]*pendingBlock
}

// pendingBlock 一个待投票的块。
type pendingBlock struct {
	blockID    string
	masterHash string
	agreed     int // 一致票数（含 master 自身 =1）
	disagreed  int // 不一致/abstain 票数
	voteCh     chan voteResult
	votes      []challenge.VoteRecord // 已收投票存证（Voting challenge 提交用）
}

type voteResult struct {
	slaveHash string
	ok        bool
	voter     string // 投票方 pool_rpc 地址（存证；演示级身份标识）
}

// NewPoolExecutor 创建 master 执行器。
func NewPoolExecutor(cfg *conf.EnclavePoolsConfig, self conf.PoolNode, slaves []conf.PoolNode) *PoolExecutor {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &PoolExecutor{
		log:     logger.GetLogger("PoolExecutor"),
		mode:    cfg.Mode,
		self:    self,
		slaves:  slaves,
		m:       1 + len(slaves),
		c:       cfg.Quorum,
		timeout: timeout,
		queue:   make(chan *BlockTask, 64),
		stop:    make(chan struct{}),
		pending: make(map[string]*pendingBlock),
	}
}

// Submit 入队一个区块任务（队列满则阻塞 = 背压）。
func (e *PoolExecutor) Submit(task *BlockTask) {
	e.queue <- task
}

// Start 启动 worker 与 pool_rpc（Vote）gRPC 服务。
func (e *PoolExecutor) Start() error {
	// 1. pool_rpc gRPC server（收 slave 投票）
	e.grpcServer = grpc.NewServer(
		grpc.MaxSendMsgSize(poolMsgSizeMB*1024*1024),
		grpc.MaxRecvMsgSize(poolMsgSizeMB*1024*1024),
	)
	pbpool.RegisterPoolRpcServer(e.grpcServer, e)

	addr := e.self.PoolRpc
	if addr == "" {
		return fmt.Errorf("master pool_rpc address empty")
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("master listen pool_rpc %s: %w", addr, err)
	}
	go func() {
		if err := e.grpcServer.Serve(lis); err != nil {
			e.log.Errorf("pool_rpc Serve failed: %v", err)
		}
	}()
	e.log.Infof("master pool_rpc listening on %s (m=%d, c=%d, slaves=%d, timeout=%v)",
		addr, e.m, e.c, len(e.slaves), e.timeout)

	// 2. worker（串行处理块，保证 sniff 的 ReadContext 不串块）
	e.wg.Add(1)
	go e.worker()
	return nil
}

// Stop 停止 worker 与 pool_rpc。
func (e *PoolExecutor) Stop() {
	close(e.stop)
	e.wg.Wait()
	if e.grpcServer != nil {
		e.grpcServer.GracefulStop()
	}
	e.log.Info("PoolExecutor stopped")
}

func (e *PoolExecutor) worker() {
	defer e.wg.Done()
	for {
		select {
		case <-e.stop:
			return
		case task := <-e.queue:
			e.processBlock(task)
		}
	}
}

// processBlock 处理一个块：执行→（捕获 ReadContext→广播→收票→达 c 票回推 | 单节点直接回推）。
func (e *PoolExecutor) processBlock(task *BlockTask) {
	if len(task.TxsRlp) == 0 {
		return
	}
	e.log.Infof("[master] block %d: %d CSCTxs, sourceShard=%d", task.BlockNumber, len(task.TxsRlp), task.SourceShardID)

	// 单节点回退（m==1）：不捕获、不投票，直接 ExecBlock + PutRWTx = 单 enclave 行为
	if e.m <= 1 || len(e.slaves) == 0 {
		e.execAndPushback(task)
		return
	}

	// master 捕获模式：开 sniff → 执行 → 关 sniff 得 ReadContext
	h := enclave_handler.GlobalHandler
	if h == nil {
		e.log.Errorf("[master] enclave_handler not initialized, fallback to direct exec")
		e.execAndPushback(task)
		return
	}
	h.StartCapture()
	rwList, err := requst_enclave.ExecBlockOn(e.mode, &e.self.Enclave, task.TxsRlp)
	readCtx := h.StopCapture() // 恢复纯转发，取回填充后的 ReadContext
	if err != nil {
		e.log.Errorf("[master] block %d: ExecBlock failed: %v", task.BlockNumber, err)
		return
	}

	// H_m + blockID
	hm, err := rwsetHash(rwList)
	if err != nil {
		e.log.Errorf("[master] block %d: hash failed: %v", task.BlockNumber, err)
		return
	}

	blockID := extractBlockID(rwList, task.BlockNumber)
	e.log.Infof("[master] block %d: exec done, blockID=%s, H_m=%s, readctx(state=%d,acct=%d,code=%d)",
		task.BlockNumber, blockID, shortHash(hm),
		len(readCtx.StateReads), len(readCtx.AccountReads), len(readCtx.CodeReads))
	fmt.Printf("[Demo] Enclave pool master: executed block %d (source_shard=%d, pool m=%d c=%d), captured %d state reads, broadcasting to %d guardians for replay verification\n",
		task.BlockNumber, task.SourceShardID, e.m, e.c, len(readCtx.StateReads)+len(readCtx.AccountReads), len(e.slaves))

	// 注册 pending，收投票
	pb := &pendingBlock{
		blockID:    blockID,
		masterHash: hm,
		agreed:     1, // master 自身 1 票
		voteCh:     make(chan voteResult, len(e.slaves)),
	}
	e.registerPending(pb)
	defer e.unregisterPending(pb)

	// 序列化 ReadContext，并发广播给 slave
	rcBytes, err := readCtx.Marshal()
	if err != nil {
		e.log.Errorf("[master] block %d: marshal readctx failed: %v", task.BlockNumber, err)
		return
	}
	req := &pbpool.ReplicateExecRequest{
		BlockId:      blockID,
		TxsRlp:       task.TxsRlp,
		ReadContext:  rcBytes,
		MasterHash:   hm,
		SourceShardId: int64(task.SourceShardID),
	}
	// 每 slave 一个 goroutine 发 ReplicateExec；slave 复执后通过 Vote 回投
	broadcastTimeout := e.timeout
	if broadcastTimeout < 10*time.Second {
		broadcastTimeout = 10 * time.Second // 广播+复执可能较慢，给足时间
	}
	var bwg sync.WaitGroup
	for _, sl := range e.slaves {
		bwg.Add(1)
		go func(slave conf.PoolNode) {
			defer bwg.Done()
			ack, err := replicateExec(slave.PoolRpc, req, broadcastTimeout)
			if err != nil {
				e.log.Warnf("[master] block %d: ReplicateExec to %s failed: %v", task.BlockNumber, slave.PoolRpc, err)
				return
			}
			e.log.Infof("[master] block %d: ReplicateExec -> %s accepted=%v", task.BlockNumber, slave.PoolRpc, ack.GetAccepted())
		}(sl)
	}

	// 等投票 / 超时
	committed := e.collectVotes(pb, task, rwList)

	// 等所有广播 goroutine 结束（避免下一块复用连接时仍有在途）
	bwg.Wait()

	if committed {
		fmt.Printf("[Demo] Enclave pool: block %d quorum reached (%d/%d votes), pushing RWSetTx back to shard %d\n",
			task.BlockNumber, pb.agreed, e.c, task.SourceShardID)
		e.pushback(rwList, task)
	} else {
		e.log.Warnf("[master] block %d: NOT committed (agreed=%d/%d, disagreed=%d), no pushback",
			task.BlockNumber, pb.agreed, e.c, pb.disagreed)
	}
}

// collectVotes 等待投票直到达法定人数 / 不可能达成 / 超时。返回是否达法定人数。
// rwList 为 master 的 <Te>（Correctness challenge 证据）。
func (e *PoolExecutor) collectVotes(pb *pendingBlock, task *BlockTask, rwList [][]byte) bool {
	needDisagree := e.m - e.c + 1 // 分歧达此数即不可能达 c 票
	timer := time.NewTimer(e.timeout)
	defer timer.Stop()
	for {
		if pb.agreed >= e.c {
			return true
		}
		if pb.disagreed >= needDisagree {
			return false
		}
		select {
		case v := <-pb.voteCh:
			pb.votes = append(pb.votes, challenge.VoteRecord{Voter: v.voter, OK: v.ok, Hash: shortHash(v.slaveHash)})
			if v.ok && v.slaveHash == pb.masterHash {
				pb.agreed++
				e.log.Infof("[master] block %d: agree vote (agreed=%d/%d)", task.BlockNumber, pb.agreed, e.c)
			} else {
				pb.disagreed++
				e.log.Warnf("[master] block %d: disagree/abstain vote (disagreed=%d, hash=%s)",
					task.BlockNumber, pb.disagreed, shortHash(v.slaveHash))
				// Correctness challenge 检测点：复执结果与 <Te> 矛盾（开关关闭时空操作）
				challenge.OnHashMismatch(task.SourceShardID, pb.blockID, rwList)
			}
		case <-timer.C:
			e.log.Warnf("[master] block %d: vote timeout (agreed=%d/%d)", task.BlockNumber, pb.agreed, e.c)
			// Voting challenge 检测点：δ_off 超时，提交已收集签名（开关关闭时空操作）
			challenge.OnVoteTimeout(task.SourceShardID, pb.blockID, pb.votes)
			return false
		case <-e.stop:
			return false
		}
	}
}

// execAndPushback 单节点路径：直接 ExecBlock（不捕获）+ PutRWTx。
func (e *PoolExecutor) execAndPushback(task *BlockTask) {
	rwList, err := requst_enclave.ExecBlockOn(e.mode, &e.self.Enclave, task.TxsRlp)
	if err != nil {
		e.log.Errorf("[master] block %d: ExecBlock failed: %v", task.BlockNumber, err)
		return
	}
	e.pushback(rwList, task)
}

// pushback 逐笔把 RWSetTx 回推源分片（沿用原 block_pool 逻辑）。
func (e *PoolExecutor) pushback(rwList [][]byte, task *BlockTask) {
	pushed := 0
	for i, rwBytes := range rwList {
		if len(rwBytes) == 0 {
			e.log.Warnf("[master] block %d tx %s: empty rwset (exec failed in enclave)",
				task.BlockNumber, txLabel(extractTxHash(rwBytes), i))
			continue
		}
		if err := request_chain.PutRWTx(rwBytes, task.SourceShardID); err != nil {
			e.log.Errorf("[master] block %d tx %s: PutRWTx failed: %v",
				task.BlockNumber, txLabel(extractTxHash(rwBytes), i), err)
			continue
		}
		pushed++
	}
	e.log.Infof("[master] block %d done: rwset pushed %d/%d", task.BlockNumber, pushed, len(rwList))
}

// ---- pending 注册 / Vote RPC ----

func (e *PoolExecutor) registerPending(pb *pendingBlock) {
	e.voteMu.Lock()
	e.pending[pb.blockID] = pb
	e.voteMu.Unlock()
}

func (e *PoolExecutor) unregisterPending(pb *pendingBlock) {
	e.voteMu.Lock()
	delete(e.pending, pb.blockID)
	e.voteMu.Unlock()
}

// Vote master 侧实现：收 slave 投票，路由到对应 pendingBlock。
func (e *PoolExecutor) Vote(ctx context.Context, req *pbpool.VoteRequest) (*pbpool.VoteAck, error) {
	e.voteMu.Lock()
	pb := e.pending[req.GetBlockId()]
	e.voteMu.Unlock()
	if pb == nil {
		// 无对应 pending（已结束或未知块）-> 丢弃
		return &pbpool.VoteAck{Received: false}, nil
	}
	select {
	case pb.voteCh <- voteResult{slaveHash: req.GetSlaveHash(), ok: req.GetOk(), voter: voterLabel(ctx)}:
	default:
		// pending 已 done 或通道满，丢弃迟到投票
	}
	return &pbpool.VoteAck{Received: true}, nil
}

// ReplicateExec master 不服务此 RPC（仅 slave 服务）。保留 Unimplemented 行为。
func (e *PoolExecutor) ReplicateExec(ctx context.Context, req *pbpool.ReplicateExecRequest) (*pbpool.ReplicateExecAck, error) {
	return nil, fmt.Errorf("master node does not serve ReplicateExec")
}

// ---- 日志辅助（从原 block_pool 迁移） ----

// voterLabel 从 gRPC 上下文取投票方地址（演示级身份存证，不构成认证）。
func voterLabel(ctx context.Context) string {
	if pr, ok := peer.FromContext(ctx); ok && pr.Addr != nil {
		return pr.Addr.String()
	}
	return "unknown"
}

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

func txLabel(txHash string, index int) string {
	if txHash != "" {
		if len(txHash) > 16 {
			return "0x" + txHash[:16] + "…"
		}
		return "0x" + txHash
	}
	return fmt.Sprintf("#%d", index)
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12] + "…"
	}
	return h
}
