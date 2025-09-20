package enclave_handler

import (
	"context"
	"tee-host/module/pb-enclave-host-go/common"
	"fmt"
	"net"
	"tee-host/module/request/request_chain"
	// "tee-host/txpool"

	"chainmaker.org/chainmaker/logger/v2"
	"google.golang.org/grpc/peer"
)


// Handler handler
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



func (h *Handler) GetAccount(ctx context.Context, req *common.GetAccountRequest) (*common.GetAccountResponse, error) {
	h.printRequest(ctx, "GetAccount", fmt.Sprintf("%+v", req))
	addr := req.GetAddrHex()

	resp, err := request_chain.GetAccount(addr)
	if err != nil {
		h.log.Errorf("GetAccount from chain failed, %s", err.Error())
		return nil, err
	}
	account := &common.Account{
		RootHash: resp.RootHash,
		Balance: resp.Balance,
		Nonce:   resp.Nonce,
		CodeHash: resp.CodeHash,
	}

	return &common.GetAccountResponse{
		Account: account,
	}, nil
}

func (h *Handler) GetState(ctx context.Context, req *common.GetStateRequest) (*common.GetStateResponse, error) {
	// for debug and test
	h.printRequest(ctx, "GetState", fmt.Sprintf("%+v", req))
	state, err := request_chain.GetState(req.GetAddrHex(), req.GetKeyHex())
	if err != nil {
		h.log.Errorf("GetState from chain failed, %s", err.Error())
		return nil, err
	}
	return &common.GetStateResponse{
		StateHex: state,
	}, nil
}


func (h *Handler) GetCode(ctx context.Context, req *common.GetCodeRequest) (*common.GetCodeResponse, error) {
	h.printRequest(ctx, "GetCode", fmt.Sprintf("%+v", req))
	code, err := request_chain.GetCode(req.GetAddrHex())
	if err != nil {
		h.log.Errorf("GetCode from chain failed, %s", err.Error())
		return nil, err
	}
	return &common.GetCodeResponse{
		Code: code,
	}, nil
}