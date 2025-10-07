package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"tee-host/module/pb-to-enclave-go/common"

	"chainmaker.org/chainmaker/logger/v2"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"google.golang.org/grpc/peer"

	// gethCommon "github.com/ethereum/go-ethereum/common"

	"math/big"
	"tee-enclave/evm"
	tee_signer "tee-enclave/signer"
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

func (h *Handler) PutTx(ctx context.Context, req *common.PutTxRequest) (*common.PutTxResponse, error) {
	h.printRequest(ctx, "PutTx", fmt.Sprintf("%v", req))

	var tx types.Transaction
	data := req.GetTxsRlp()
	err := tx.UnmarshalBinary(data)
	if err != nil {
		fmt.Printf("failed to unmarshal tx: %v", err)
		return nil, err
	}

	fmt.Printf("Processing tx %s in enclave", tx.Hash().Hex())
	evm_engine, err := evm.BuilEVM()
	if err != nil {
		fmt.Printf("failed to build EVM: %v", err)
		return nil, err
	}

	var (
		gaspool     = new(core.GasPool)
		signer      = new(types.Signer)
	)
	gaspool.AddGas(10000000)
	one := new(big.Int)
	one.SetInt64(1)
	msg, err := core.TransactionToMessage(&tx, *signer, one, true, true)

	_, rwTx, err :=  core.ApplyMessage(evm_engine, msg, gaspool)

	// buid the read and write set tx
	rwTxBytes, err := json.Marshal(rwTx)
	if err != nil {
		fmt.Printf("failed to marshal rwTx: %v", err)
		return nil, err
	}

	sign_data, err := tee_signer.SignData(tee_signer.GlobalKeyPair.PrivateKey, rwTxBytes)

	if err != nil {
		fmt.Printf("failed to sign rwTx: %v", err)
		return nil, err
	}

	rwTx.Sign = sign_data

	rwTxBytes, err = json.Marshal(rwTx)
	if err != nil {
		fmt.Printf("failed to marshal rwTx: %v", err)
		return nil, err
	}
	resp := &common.PutTxResponse{
		RwTxBytes: rwTxBytes,
	}
	return resp, nil
}





