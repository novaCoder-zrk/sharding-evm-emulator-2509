package enclave_handler

// enclave_handler_proof.go —— EnclaveProofRpc（enclave ↔ host 带证明读取）实现。
//
// 与无证明路径（enclave_handler.go）同构的两种角色：
//   - master（捕获）：转发到分片 ChainProofRpc，把「值 + proof」一并记入 ReadContext；
//   - guardian（服务）：从 ReadContext 应答同一份 proof，供复执侧逐项验证
//     （论文 §IV-B2：guardian 验证 read set 中每一项的 Merkle proof）。
//
// 校验本体在 enclave-evm/core/request/verify.go（tee-host 不依赖 go-ethereum）。

import (
	"context"
	"fmt"

	"tee-host/module/conf"
	pbproof "tee-host/module/pb-proof-go"
	"tee-host/module/readctx"
	"tee-host/module/request/request_chain"
)

// VerifyMerkleEnabled 读取 sharding.verify_merkle 开关。
func VerifyMerkleEnabled() bool {
	return conf.Config != nil && conf.Config.ShardingConfig != nil && conf.Config.ShardingConfig.VerifyMerkle
}

func (h *Handler) printProofRequest(ctx context.Context, method, request string) {
	h.printRequest(ctx, method, request)
}

// proofAccountToData pbproof.ProofAccount -> readctx.AccountData。
func proofAccountToData(a *pbproof.ProofAccount) readctx.AccountData {
	if a == nil {
		return readctx.AccountData{}
	}
	return readctx.AccountData{
		Nonce:    a.GetNonce(),
		Balance:  a.GetBalance(),
		RootHash: a.GetRootHash(),
		CodeHash: a.GetCodeHash(),
	}
}

// GetStateWithProof 实现 pbproof.EnclaveProofRpcServer。
func (h *Handler) GetStateWithProof(ctx context.Context, req *pbproof.GetStateWithProofRequest) (*pbproof.GetStateWithProofResponse, error) {
	h.printProofRequest(ctx, "GetStateWithProof", fmt.Sprintf("%s/%s", req.GetAddrHex(), req.GetKeyHex()))
	addr, key := req.GetAddrHex(), req.GetKeyHex()

	rc, capture := h.snapshot()
	if rc != nil && !capture {
		v, meta, ok := rc.ServeStateProof(addr, key)
		if !ok {
			return &pbproof.GetStateWithProofResponse{Success: true, ValueHex: ""}, nil
		}
		return &pbproof.GetStateWithProofResponse{
			Success:        true,
			ValueHex:       v,
			Proof:          meta.Proof,
			StorageRootHex: meta.Anchor,
			StateRootHex:   meta.StateRoot,
			Height:         meta.Height,
		}, nil
	}

	value, meta, err := request_chain.GetStateWithProof(addr, key)
	if err != nil {
		h.log.Errorf("GetStateWithProof from chain failed: %v", err)
		return nil, err
	}
	if rc != nil && capture {
		rc.PutState(addr, key, value)
		rc.PutStateProof(addr, key, meta)
	}
	return &pbproof.GetStateWithProofResponse{
		Success:        true,
		ValueHex:       value,
		Proof:          meta.Proof,
		StorageRootHex: meta.Anchor,
		StateRootHex:   meta.StateRoot,
		Height:         meta.Height,
	}, nil
}

// GetAccountWithProof 实现 pbproof.EnclaveProofRpcServer。
func (h *Handler) GetAccountWithProof(ctx context.Context, req *pbproof.GetAccountWithProofRequest) (*pbproof.GetAccountWithProofResponse, error) {
	h.printProofRequest(ctx, "GetAccountWithProof", req.GetAddrHex())
	addr := req.GetAddrHex()

	rc, capture := h.snapshot()
	if rc != nil && !capture {
		a, root, height, proof, ok := rc.ServeAccountWithRoot(addr)
		if !ok {
			return &pbproof.GetAccountWithProofResponse{Success: true, Account: &pbproof.ProofAccount{}}, nil
		}
		code, _ := rc.ServeCode(addr) // 代码可能已被先前的 code 冷读捕获；可缺省
		return &pbproof.GetAccountWithProofResponse{
			Success:      true,
			Account:      accountDataToPbProof(a),
			AccountProof: proof,
			Code:         code,
			StateRootHex: root,
			Height:       height,
		}, nil
	}

	acct, meta, code, err := request_chain.GetAccountWithProof(addr)
	if err != nil {
		h.log.Errorf("GetAccountWithProof from chain failed: %v", err)
		return nil, err
	}
	if rc != nil && capture {
		rc.PutAccount(addr, proofAccountToData(acct))
		rc.PutAccountProof(addr, meta)
		if len(code) > 0 {
			rc.PutCode(addr, code)
			rc.PutCodeProof(addr, meta)
		}
	}
	return &pbproof.GetAccountWithProofResponse{
		Success:      true,
		Account:      acct,
		AccountProof: meta.Proof,
		Code:         code,
		StateRootHex: meta.StateRoot,
		Height:       meta.Height,
	}, nil
}

// GetCodeWithProof 实现 pbproof.EnclaveProofRpcServer。
func (h *Handler) GetCodeWithProof(ctx context.Context, req *pbproof.GetCodeWithProofRequest) (*pbproof.GetCodeWithProofResponse, error) {
	h.printProofRequest(ctx, "GetCodeWithProof", req.GetAddrHex())
	addr := req.GetAddrHex()

	rc, capture := h.snapshot()
	if rc != nil && !capture {
		code, root, height, proof, ok := rc.ServeCodeProof(addr)
		if !ok {
			return &pbproof.GetCodeWithProofResponse{Success: true}, nil
		}
		a, root2, _, _, acctOK := rc.ServeAccountWithRoot(addr)
		respAcct := &pbproof.ProofAccount{}
		if acctOK {
			respAcct = accountDataToPbProof(a)
		}
		if root == "" {
			root = root2
		}
		return &pbproof.GetCodeWithProofResponse{
			Success:      true,
			Code:         code,
			Account:      respAcct,
			AccountProof: proof,
			StateRootHex: root,
			Height:       height,
		}, nil
	}

	acct, code, meta, err := request_chain.GetCodeWithProof(addr)
	if err != nil {
		h.log.Errorf("GetCodeWithProof from chain failed: %v", err)
		return nil, err
	}
	if rc != nil && capture {
		rc.PutCode(addr, code)
		rc.PutCodeProof(addr, meta)
	}
	return &pbproof.GetCodeWithProofResponse{
		Success:      true,
		Code:         code,
		Account:      acct, // 必须随行：enclave 依赖已证 code_hash 认证代码
		AccountProof: meta.Proof,
		StateRootHex: meta.StateRoot,
		Height:       meta.Height,
	}, nil
}

// accountDataToPbProof readctx.AccountData -> pbproof.ProofAccount。
func accountDataToPbProof(a readctx.AccountData) *pbproof.ProofAccount {
	return &pbproof.ProofAccount{
		Nonce:    a.Nonce,
		Balance:  a.Balance,
		RootHash: a.RootHash,
		CodeHash: a.CodeHash,
	}
}
