package chain_handler

import (
	"context"
	"tee-host/module/block_pool"
	"tee-host/module/pb-go/common"
	"fmt"
	"net"

	"chainmaker.org/chainmaker/logger/v2"
	"google.golang.org/grpc/peer"
)

// Handler handler结构体
type Handler struct {
	log *logger.CMLogger
}

func NewHandler() *Handler {
	return &Handler{
		log: logger.GetLogger("Handler"),
	}
}

//	@param method
//	@param request
func (h *Handler) printRequest(ctx context.Context, method, request string) {
	pr, ok := peer.FromContext(ctx)
	var addr string
	if !ok || pr.Addr == net.Addr(nil) {
		h.log.Errorf("getClientAddr FromContext failed")
		addr = "unknown"
	} else {
		addr = pr.Addr.String()
	}

	h.log.Infof("[%s]: |%s|%s", method, addr, request)
}

func (h *Handler) AddNum(ctx context.Context, req *common.AddNumRequest) (*common.AddNumResponse, error) {
	h.printRequest(ctx, "AddNum", fmt.Sprintf("%+v", req))

	num1 := req.Num1
	num2 := req.Num2
	result := num1 + num2

	h.log.Infof("Received AddNum request: num1=%d, num2=%d, result=%d", num1, num2, result)

	return &common.AddNumResponse{
		Result: result,
	}, nil
}

// SendTxs 接收一个区块中所有需要 TEE 执行的跨分片合约交易
// 将区块任务提交到 BlockPool 后立即返回，不阻塞调用方。
// RWSetTx 由 BlockPool worker 异步处理完毕后通过 PutRWTx 推回分片。
func (h *Handler) SendTxs(ctx context.Context, req *common.TxsRequest) (*common.TxsResponse, error) {
	h.printRequest(ctx, "SendTxs", fmt.Sprintf("blockNumber=%d, csctxRoot=%x, txCount=%d",
		req.BlockNumber, req.CsctxRoot, len(req.TxsRlp)))

	if len(req.TxsRlp) == 0 {
		return &common.TxsResponse{
			Success:    true,
			ReceiveCnt: 0,
		}, nil
	}

	// 提交到区块池，后台异步处理
	task := &block_pool.BlockTask{
		BlockNumber:   req.BlockNumber,
		CsctxRoot:     req.CsctxRoot,
		TxsRlp:        req.TxsRlp,
		SourceShardID: int(req.ShardId), // 源分片 ID，PutRWTx 据此回推 RWSetTx 到源分片
	}
	block_pool.GlobalBlockPool.Submit(task)

	h.log.Infof("Block %d: %d CSCTxs submitted to block pool",
		req.BlockNumber, len(req.TxsRlp))

	return &common.TxsResponse{
		Success:    true,
		ReceiveCnt: int64(len(req.TxsRlp)),
	}, nil
}
