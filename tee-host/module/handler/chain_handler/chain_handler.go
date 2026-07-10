package chain_handler

import (
	"context"
	"tee-host/module/enclave_pool"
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
// 将区块任务提交到本节点的 enclave pool 执行器后立即返回，不阻塞调用方。
// RWSetTx 由 pool（master 收齐 c 票后）通过 PutRWTx 推回分片。
// 本进程为 slave 时 Submit 返回 false（slave 不接收 shard 的 SendTxs，属部署误路由）。
func (h *Handler) SendTxs(ctx context.Context, req *common.TxsRequest) (*common.TxsResponse, error) {
	h.printRequest(ctx, "SendTxs", fmt.Sprintf("blockNumber=%d, csctxRoot=%x, txCount=%d",
		req.BlockNumber, req.CsctxRoot, len(req.TxsRlp)))

	if len(req.TxsRlp) == 0 {
		return &common.TxsResponse{
			Success:    true,
			ReceiveCnt: 0,
		}, nil
	}

	// 提交到 enclave pool 执行器（master 进程），后台异步处理
	task := &enclave_pool.BlockTask{
		BlockNumber:   req.BlockNumber,
		CsctxRoot:     req.CsctxRoot,
		TxsRlp:        req.TxsRlp,
		SourceShardID: int(req.ShardId), // 源分片 ID，PutRWTx 据此回推 RWSetTx 到源分片
	}
	if !enclave_pool.Submit(task) {
		h.log.Errorf("Block %d: this node is not a master (no executor), SendTxs rejected", req.BlockNumber)
		return &common.TxsResponse{
			Success:    false,
			ReceiveCnt: 0,
		}, nil
	}

	h.log.Infof("Block %d: %d CSCTxs submitted to enclave pool",
		req.BlockNumber, len(req.TxsRlp))

	return &common.TxsResponse{
		Success:    true,
		ReceiveCnt: int64(len(req.TxsRlp)),
	}, nil
}
