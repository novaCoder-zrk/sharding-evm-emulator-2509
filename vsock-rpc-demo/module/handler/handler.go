package handler

import (
	"context"
	"vsock-rpc/module/pb-go/common"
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
	h.printRequest(ctx, "AddNum", fmt.Sprintf("%+v", req))

	num1 := req.Num1
	num2 := req.Num2
	result := num1 + num2

	// 记录日志
	h.log.Infof("Received AddNum request: num1=%d, num2=%d, result=%d", num1, num2, result)

	// 返回结果
	return &common.AddNumResponse{
		Result: result,
	}, nil
}
