package rpc_handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"tee-host/module/pb-to-chain-go/common"
	"tee-host/module/types"
	"crypto/sha256"

	"chainmaker.org/chainmaker/logger/v2"
	"google.golang.org/grpc/peer"

	"blockEmulator/core"
	"blockEmulator/chain"

	geth_common "github.com/ethereum/go-ethereum/common"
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




// func (h *Handler) SendTxs(ctx context.Context, req *common.TxsRequest) (*common.TxsResponse, error) {
// 	h.printRequest(ctx, "SendTxs", fmt.Sprintf("%+v", req))

// 	//var transactions []*types.Transaction
// 	receiveCnt := 0
//     for _, txData := range req.GetTxsRlp() {
// 		tx := txpool.TxData{Data: txData}
// 		err := txpool.GlobalTxPool.Enqueue(tx)
// 		if err != nil {
// 			h.log.Errorf("Enqueue tx failed: %v", err)
// 			return &common.TxsResponse{
// 				Success: false,
// 				ReceiveCnt: int64(receiveCnt),
// 			}, nil
// 		}
// 		receiveCnt++
// 		h.log.Infof("Enqueued tx %d: %x", receiveCnt, txData)
//     }

// 	return &common.TxsResponse{
// 		Success: true,
// 		ReceiveCnt: int64(receiveCnt),
// 	}, nil
// }

func (h *Handler) PutRWTx(ctx context.Context, req *common.PutRWTxRequest) (*common.PutRWTxResponse, error) {
	h.printRequest(ctx, "PutRWTx", fmt.Sprintf("%+v", req))

	tx_bytes := req.GetRwTxBytes()
	rwTx := &types.RWSetTx{}
	err := json.Unmarshal(tx_bytes, rwTx)


	if err != nil {
		h.log.Errorf("Unmarshal rwTx failed: %v", err)
		return &common.PutRWTxResponse{
			Success: false,
		}, nil
	}

	core_tx := &core.Transaction{
		RWSetTx: rwTx,
		Relayed: false,
		RelayedRW: false,
		SendTee: false,
		Locked: false,
		CommitRw: false,
	}
	// 以 TEE 返回的原始交易 hash 作为索引；为空（旧版 rwset 兼容）时回退到 sha256(encode)
	if len(rwTx.TxHash) > 0 {
		core_tx.TxHash = rwTx.TxHash
	} else {
		hash := sha256.Sum256(core_tx.Encode())
		core_tx.TxHash = hash[:]
	}

	chain.GlobalChain.Txpool.AddTx2Pool(core_tx)
	return &common.PutRWTxResponse{
		Success: true,
	}, nil
}



func (h *Handler) GetState(ctx context.Context, req *common.GetStateRequest) (*common.GetStateResponse, error) {
	h.printRequest(ctx, "GetState", fmt.Sprintf("%+v", req))
	
	addr_hex := req.GetAddrHex()
	key_hex := req.GetKeyHex()
	addr := geth_common.HexToAddress(addr_hex)
	key := geth_common.HexToHash(key_hex)
	value:= chain.GlobalChain.Statedb.GetState(addr, key)
	return &common.GetStateResponse{
		StateHex: value.Hex(),
	}, nil

}

func (h *Handler) GetCode(ctx context.Context, req *common.GetCodeRequest) (*common.GetCodeResponse, error) {
		h.printRequest(ctx, "GetCode", fmt.Sprintf("%+v", req))
	
	addr_hex := req.GetAddrHex()
	addr := geth_common.HexToAddress(addr_hex)
	code_bytes := chain.GlobalChain.Statedb.GetCode(addr)
	return &common.GetCodeResponse{
		Code: code_bytes,
	}, nil
}


func (h *Handler) GetAccount(ctx context.Context, req *common.GetAccountRequest) (*common.GetAccountResponse, error) {
	h.printRequest(ctx, "GetAccount", fmt.Sprintf("%+v", req))

	addr_hex := req.GetAddrHex()
	addr := geth_common.HexToAddress(addr_hex)
	balance := chain.GlobalChain.Statedb.GetBalance(addr)
	nonce := chain.GlobalChain.Statedb.GetNonce(addr)
	codeHash := chain.GlobalChain.Statedb.GetCodeHash(addr)
	rootHash := chain.GlobalChain.Statedb.GetStorageRoot(addr)

	account := &common.Account{
		Nonce: int64(nonce),
		Balance: balance.String(),
		CodeHash: codeHash.Bytes(),
		RootHash: rootHash.String(),
	}

	return &common.GetAccountResponse{
		Account: account,
	}, nil
}