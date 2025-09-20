package chain_handler

import (
	"context"
	"tee-host/module/pb-go/common"
	"fmt"
	"net"
	"tee-host/txpool"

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


// 修改 GetEncryptedFile 函数
// func (h *Handler) GetEncryptedFile(ctx context.Context, req *common.GetEncryptedFileRequest) (*common.GetEncryptedFileResponse, error) {
// 	h.printRequest(ctx, "GetEncryptedFile", fmt.Sprintf("%+v", req))


// 	return &common.GetEncryptedFileResponse{
// 		GetResult:    true,
// 		FileData:     []byte("This is a dummy encrypted file content."),
// 		EncryptedKey: []byte("DummyEncryptedKey"),
// 	}, nil
// }

func (h *Handler) AddNum(ctx context.Context, req *common.AddNumRequest) (*common.AddNumResponse, error) {
	// for debug and test
	h.printRequest(ctx, "AddNum", fmt.Sprintf("%+v", req))

	num1 := req.Num1
	num2 := req.Num2
	result := num1 + num2

	h.log.Infof("Received AddNum request: num1=%d, num2=%d, result=%d", num1, num2, result)

	return &common.AddNumResponse{
		Result: result,
	}, nil
}

func (h *Handler) SendTxs(ctx context.Context, req *common.TxsRequest) (*common.TxsResponse, error) {
	h.printRequest(ctx, "SendTxs", fmt.Sprintf("%+v", req))

	//var transactions []*types.Transaction
	receiveCnt := 0
    for _, txData := range req.GetTxsRlp() {
		tx := txpool.TxData{Data: txData}
		err := txpool.GlobalTxPool.Enqueue(tx)
		if err != nil {
			h.log.Errorf("Enqueue tx failed: %v", err)
			return &common.TxsResponse{
				Success: false,
				ReceiveCnt: int64(receiveCnt),
			}, nil
		}
		receiveCnt++
		h.log.Infof("Enqueued tx %d: %x", receiveCnt, txData)
    }

	return &common.TxsResponse{
		Success: true,
		ReceiveCnt: int64(receiveCnt),
	}, nil
}