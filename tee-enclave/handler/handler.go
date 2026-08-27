package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"tee-host/module/pb-to-enclave-go/common"
	tee_type "tee-host/module/types"

	"chainmaker.org/chainmaker/logger/v2"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/request"
	"github.com/ethereum/go-ethereum/core/rwset"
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

	// 每笔交易重置读写集，避免跨交易串台
	rwset.GlobalRWset = rwset.NewRWSet()

	_, rwTx, err :=  core.ApplyMessage(evm_engine, msg, gaspool)

	// 以原始交易 hash 作为 rwset 的唯一索引；在签名前写入，使其纳入 TEE 签名数据
	if rwTx != nil {
		rwTx.TxHash = tx.Hash().Bytes()
	}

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

// ExecBlock 整块执行：用一个持久 StateDB 顺序执行块内所有 tx，使 tx2 可见 tx1 的写；
// 记录块内交易依赖（tx_j 读到 tx_i 写过的 state），随各 RWSetTx.Deps 回传。
// 依赖在全部 tx 执行完后由 rwset.EndBlock 汇总，再回填到各 rwTx.Deps，最后逐笔签名。
func (h *Handler) ExecBlock(ctx context.Context, req *common.ExecBlockRequest) (*common.ExecBlockResponse, error) {
	h.printRequest(ctx, "ExecBlock", fmt.Sprintf("txCount=%d", len(req.GetTxsRlp())))
	fmt.Printf("[Demo] Enclave received request: ExecBlock txCount=%d\n", len(req.GetTxsRlp()))
	if len(req.GetTxsRlp()) == 0 {
		return &common.ExecBlockResponse{}, nil
	}

	// 整块共用一个 EVM/StateDB（关键：跨 tx 持久，tx2 命中 tx1 的 dirtyStorage/stateObjects）
	evm_engine, err := evm.BuilEVM()
	if err != nil {
		fmt.Printf("ExecBlock: build evm failed: %v\n", err)
		return nil, err
	}

	rwset.BeginBlock()
	rwTxs := make([]*tee_type.RWSetTx, 0, len(req.GetTxsRlp()))

	gaspool := new(core.GasPool)
	signer := new(types.Signer)
	one := new(big.Int)
	one.SetInt64(1)

	for i, txRlp := range req.GetTxsRlp() {
		rwset.BeginTx(i) // curIdx=i，GlobalRWset 重置为本 tx 的独立读写集

		var tx types.Transaction
		if err := tx.UnmarshalBinary(txRlp); err != nil {
			fmt.Printf("ExecBlock: tx %d unmarshal failed: %v\n", i, err)
			rwTxs = append(rwTxs, nil)
			rwset.EndTx(i, nil)
			continue
		}
		gaspool.AddGas(10000000)
		msg, err := core.TransactionToMessage(&tx, *signer, one, true, true)
		if err != nil {
			fmt.Printf("ExecBlock: tx %d toMessage failed: %v\n", i, err)
			rwTxs = append(rwTxs, nil)
			rwset.EndTx(i, nil)
			continue
		}
		// 复用同一 evm_engine/StateDB；ApplyMessage 间不 Finalize，dirty state 跨 tx 持久
		_, rwTx, _ := core.ApplyMessage(evm_engine, msg, gaspool)
		if rwTx != nil {
			rwTx.TxHash = tx.Hash().Bytes()
			rwTx.TxIdx = i // 执行序，供目标分片 lastApplied 跳过用
		}
		rwset.EndTx(i, tx.Hash().Bytes())
		rwTxs = append(rwTxs, rwTx)
	}

	// 汇总依赖 {txIdx -> []depTxIdx}，回填各 rwTx.Deps（用依赖 tx 的 TxHash）
	deps := rwset.EndBlock()
	for i, rw := range rwTxs {
		if rw == nil {
			continue
		}
		for _, di := range deps[i] {
			if di >= 0 && di < len(rwTxs) && rwTxs[di] != nil {
				rw.Deps = append(rw.Deps, rwTxs[di].TxHash)
			}
		}
	}

	// 生成本批 BlockID：本批所有非空 rwTx 的 TxHash 顺序拼接后 sha256。同源块共享、全局唯一，
	// 目标分片据此做 block-aware 共享锁。在签名前写入，纳入签名数据。
	hasher := sha256.New()
	for _, rw := range rwTxs {
		if rw != nil {
			hasher.Write(rw.TxHash)
		}
	}
	blockID := hex.EncodeToString(hasher.Sum(nil))
	for _, rw := range rwTxs {
		if rw != nil {
			rw.BlockID = blockID
		}
	}

	// 逐笔签名 + marshal（同 PutTx 的签名方式：签名覆盖含 TxHash/ReadSet/WriteSet/Accounts/Deps 的 JSON）
	out := make([][]byte, 0, len(rwTxs))
	okCnt := 0
	for _, rw := range rwTxs {
		if rw == nil {
			out = append(out, nil)
			continue
		}
		okCnt++
		b, err := json.Marshal(rw)
		if err != nil {
			return nil, err
		}
		sign, err := tee_signer.SignData(tee_signer.GlobalKeyPair.PrivateKey, b)
		if err != nil {
			return nil, err
		}
		rw.Sign = sign
		b, err = json.Marshal(rw)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	fmt.Printf("[Demo] TEE execution completed: ExecBlock txCount=%d rwsetCount=%d blockID=%s\n",
		len(req.GetTxsRlp()), okCnt, blockID[:16])
	// Merkle 验证汇总（verify_merkle=false 时计数恒为 0）：本块经 proof 认证的读取数。
	if vStates, vAccounts, vCodes := request.TakeVerifiedCounts(); vStates+vAccounts+vCodes > 0 {
		fmt.Printf("[Demo] Merkle proofs verified during execution: states=%d accounts=%d codes=%d\n",
			vStates, vAccounts, vCodes)
	}
	return &common.ExecBlockResponse{RwTxBytes: out}, nil
}





