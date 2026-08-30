package rpc_handler

// proof_challenge_handler.go —— 分片侧两个扩展 gRPC 服务：
//   - ChainProofRpc：跨分片状态读取的 Merkle proof 认证（tee-host sharding.verify_merkle=true 时启用）。
//   - ChallengeApi：enclave 注册 / 质押 / Commit-Reveal（论文 §IV-C1）+ 四种 Challenge 裁决
//     （§IV-C2，受 params.EnableChallenge 开关控制）。
//
// 注册入口见 rpc_server.RPCServer.RegisterHandler。

import (
	"context"
	"fmt"
	"net"
	"strings"

	"chainmaker.org/chainmaker/logger/v2"
	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/grpc/peer"

	"blockEmulator/chain"
	"blockEmulator/params"
	"blockEmulator/tee_attestation"
	"blockEmulator/tee_registry"

	pbproof "tee-host/module/pb-proof-go"
	pbchallenge "tee-host/module/pb-challenge-go"
)

// ---- stateReadView：Challenge 裁决的状态读取视图 ----

type stateReadView struct{}

func (stateReadView) GetStateHex(addrHex, keyHex string) string {
	if chain.GlobalChain == nil || chain.GlobalChain.Statedb == nil {
		return ""
	}
	return chain.GlobalChain.Statedb.GetState(common.HexToAddress(addrHex), common.HexToHash(keyHex)).Hex()
}

func currentHeight() uint64 {
	if chain.GlobalChain == nil || chain.GlobalChain.CurrentBlock == nil {
		return 0
	}
	return chain.GlobalChain.CurrentBlock.Header.Number
}

// ---- ChainProofRpc（Merkle proof 读取） ----

// ProofHandler 实现 pbproof.ChainProofRpcServer。
type ProofHandler struct {
	pbproof.UnimplementedChainProofRpcServer
	log *logger.CMLogger
}

func NewProofHandler() *ProofHandler {
	return &ProofHandler{log: logger.GetLogger("ProofHandler")}
}

// printRequest 打印请求来源（与 Handler.printRequest 同型，避免耦合其结构体）。
func (h *ProofHandler) printRequest(ctx context.Context, method, request string) {
	pr, ok := peer.FromContext(ctx)
	var addr string
	if !ok || pr.Addr == net.Addr(nil) {
		addr = "unknown"
	} else {
		addr = pr.Addr.String()
	}
	h.log.Infof("[%s]: |%s|%s", method, addr, request)
}

// accountToProto 复用与 GetAccount 相同的字段投影。
func accountToProto(a *chain.AccountReadProof) *pbproof.ProofAccount {
	if a == nil {
		return nil
	}
	return &pbproof.ProofAccount{
		Nonce:    int64(a.Nonce),
		Balance:  a.Balance,
		RootHash: a.StorageRoot.Hex(),
		CodeHash: a.CodeHash,
	}
}

func (h *ProofHandler) GetStateWithProof(ctx context.Context, req *pbproof.GetStateWithProofRequest) (*pbproof.GetStateWithProofResponse, error) {
	h.printRequest(ctx, "GetStateWithProof", fmt.Sprintf("%s/%s", req.GetAddrHex(), req.GetKeyHex()))
	rp, err := chain.GlobalChain.ProveState(req.GetAddrHex(), req.GetKeyHex())
	if err != nil {
		h.log.Errorf("ProveState failed: %v", err)
		return &pbproof.GetStateWithProofResponse{Success: false}, nil
	}
	fmt.Printf("[Demo] Merkle proof generated (kind=state, addr=%s key=%s height=%d proof_nodes=%d)\n",
		req.GetAddrHex(), req.GetKeyHex(), rp.Height, len(rp.Proof))
	return &pbproof.GetStateWithProofResponse{
		Success:        true,
		ValueHex:       rp.Value.Hex(),
		Proof:          rp.Proof,
		StorageRootHex: rp.StorageRoot.Hex(),
		StateRootHex:   rp.StateRoot.Hex(),
		Height:         rp.Height,
	}, nil
}

func (h *ProofHandler) GetAccountWithProof(ctx context.Context, req *pbproof.GetAccountWithProofRequest) (*pbproof.GetAccountWithProofResponse, error) {
	h.printRequest(ctx, "GetAccountWithProof", req.GetAddrHex())
	rp, err := chain.GlobalChain.ProveAccount(req.GetAddrHex())
	if err != nil {
		h.log.Errorf("ProveAccount failed: %v", err)
		return &pbproof.GetAccountWithProofResponse{Success: false}, nil
	}
	fmt.Printf("[Demo] Merkle proof generated (kind=account, addr=%s height=%d proof_nodes=%d exists=%v)\n",
		req.GetAddrHex(), rp.Height, len(rp.AccountProof), rp.Exists)
	return &pbproof.GetAccountWithProofResponse{
		Success:       true,
		Account:       accountToProto(rp),
		AccountProof:  rp.AccountProof,
		Code:          rp.Code,
		StateRootHex:  rp.StateRoot.Hex(),
		Height:        rp.Height,
	}, nil
}

func (h *ProofHandler) GetCodeWithProof(ctx context.Context, req *pbproof.GetCodeWithProofRequest) (*pbproof.GetCodeWithProofResponse, error) {
	h.printRequest(ctx, "GetCodeWithProof", req.GetAddrHex())
	rp, err := chain.GlobalChain.ProveCode(req.GetAddrHex())
	if err != nil {
		h.log.Errorf("ProveCode failed: %v", err)
		return &pbproof.GetCodeWithProofResponse{Success: false}, nil
	}
	fmt.Printf("[Demo] Merkle proof generated (kind=code, addr=%s height=%d code_bytes=%d)\n",
		req.GetAddrHex(), rp.Height, len(rp.Code))
	return &pbproof.GetCodeWithProofResponse{
		Success:      true,
		Code:         rp.Code,
		Account:      accountToProto(rp),
		AccountProof: rp.AccountProof,
		StateRootHex: rp.StateRoot.Hex(),
		Height:       rp.Height,
	}, nil
}

// ---- ChallengeApi（注册 / 质押 / Commit-Reveal + 四种 Challenge） ----

// ChallengeHandler 实现 pbchallenge.ChallengeApiServer。
type ChallengeHandler struct {
	pbchallenge.UnimplementedChallengeApiServer
}

func NewChallengeHandler() *ChallengeHandler {
	tee_registry.SetHeightGetter(currentHeight)
	// 注入链上远程认证验证器：非占位证明（hex 编码的 DCAP v3 quote）经
	// AutomataDcapV3Attestation 合约 verifyAndAttestOnChain 在链上验证。
	// 闭包在调用时读取 chain.GlobalChain，规避启动时序问题。
	tee_registry.SetAttestationVerifier(func(attestation, publicKey string) (bool, string) {
		if chain.GlobalChain == nil || chain.GlobalChain.Statedb == nil ||
			chain.GlobalChain.Env == nil || chain.GlobalChain.EVM == nil {
			return false, "chain not initialized"
		}
		view := tee_attestation.ChainView{
			Statedb:     chain.GlobalChain.Statedb,
			Env:         chain.GlobalChain.Env,
			ChainConfig: chain.GlobalChain.EVM.ChainConfig(),
			ShardNum:    params.ShardNum,
		}
		return tee_attestation.VerifyRegistrationAttestation(attestation, publicKey, view)
	})
	return &ChallengeHandler{}
}

func (h *ChallengeHandler) RegisterEnclave(ctx context.Context, req *pbchallenge.RegisterEnclaveRequest) (*pbchallenge.RegisterEnclaveResponse, error) {
	ok, reason := tee_registry.Global().Register(
		req.GetEnclaveId(), req.GetPublicKey(), req.GetCommitmentHex(),
		req.GetAttestation(), req.GetStake())
	return &pbchallenge.RegisterEnclaveResponse{Success: ok, Reason: reason}, nil
}

func (h *ChallengeHandler) RevealEnclave(ctx context.Context, req *pbchallenge.RevealEnclaveRequest) (*pbchallenge.RevealEnclaveResponse, error) {
	ok, reason := tee_registry.Global().Reveal(req.GetEnclaveId(), req.GetNonceHex())
	return &pbchallenge.RevealEnclaveResponse{Success: ok, Reason: reason}, nil
}

func (h *ChallengeHandler) FinalizeEpoch(ctx context.Context, req *pbchallenge.FinalizeEpochRequest) (*pbchallenge.FinalizeEpochResponse, error) {
	k := req.GetShardNum()
	if k == 0 {
		k = uint64(params.ShardNum)
	}
	ok, msg := tee_registry.Global().FinalizeEpoch(k)
	recs, seed, finalized := tee_registry.Global().Snapshot()
	resp := &pbchallenge.FinalizeEpochResponse{Success: ok, SeedHex: common.Bytes2Hex(seed)}
	if ok && finalized {
		for _, rec := range recs {
			if rec.ScoreHex == "" {
				continue
			}
			resp.Members = append(resp.Members, &pbchallenge.PoolMember{
				EnclaveId: rec.EnclaveID,
				PublicKey: rec.PublicKey,
				ShardId:   rec.ShardID,
				IsMajor:   rec.IsMajor,
				ScoreHex:  rec.ScoreHex,
			})
		}
	}
	if !ok {
		resp.Members = nil
	}
	fmt.Printf("[Demo] Epoch finalize: success=%v %s\n", ok, msg)
	return resp, nil
}

func (h *ChallengeHandler) GetPoolAssignment(ctx context.Context, req *pbchallenge.GetPoolAssignmentRequest) (*pbchallenge.GetPoolAssignmentResponse, error) {
	recs, seed, finalized := tee_registry.Global().Snapshot()
	resp := &pbchallenge.GetPoolAssignmentResponse{
		Finalized: finalized,
		SeedHex:   common.Bytes2Hex(seed),
	}
	for _, rec := range recs {
		resp.Members = append(resp.Members, &pbchallenge.PoolMember{
			EnclaveId: rec.EnclaveID,
			PublicKey: rec.PublicKey,
			ShardId:   rec.ShardID,
			IsMajor:   rec.IsMajor,
			ScoreHex:  rec.ScoreHex,
		})
	}
	return resp, nil
}

func (h *ChallengeHandler) GetStakeLedger(ctx context.Context, req *pbchallenge.GetStakeLedgerRequest) (*pbchallenge.GetStakeLedgerResponse, error) {
	resp := &pbchallenge.GetStakeLedgerResponse{}
	for _, e := range tee_registry.Global().Ledger() {
		resp.Entries = append(resp.Entries, &pbchallenge.StakeEntry{
			EnclaveId:     e.EnclaveID,
			Staked:        e.Staked.String(),
			SlashedTotal:  e.SlashedTotal.String(),
			RewardedTotal: e.RewardedTotal.String(),
			Status:        e.Status,
		})
	}
	return resp, nil
}

func (h *ChallengeHandler) SubmitChallenge(ctx context.Context, req *pbchallenge.SubmitChallengeRequest) (*pbchallenge.SubmitChallengeResponse, error) {
	typ := strings.ToLower(req.GetType())
	fmt.Printf("[Demo] Challenge submitted (type=%s challenger=%s accused=%s claimed_height=%d)\n",
		typ, req.GetChallengerEnclaveId(), req.GetAccusedEnclaveId(), req.GetClaimedHeight())

	if params.EnableChallenge == 0 {
		return &pbchallenge.SubmitChallengeResponse{
			Received: false,
			Successful: false,
			Reason: "challenge flow disabled (paramsConfig.json EnableChallenge=0)",
		}, nil
	}

	cReq := tee_registry.ChallengeRequest{
		Type:             typ,
		ChallengerID:     req.GetChallengerEnclaveId(),
		AccusedID:        req.GetAccusedEnclaveId(),
		MasterRwsetBytes: req.GetMasterRwsetBytes(),
		CollectedVotes:   req.GetCollectedVotes(),
		ClaimedHeight:    req.GetClaimedHeight(),
		Threshold:        req.GetThreshold(),
	}
	res := tee_registry.Global().Adjudicate(cReq, currentHeight(), stateReadView{})
	return &pbchallenge.SubmitChallengeResponse{
		Received:   true,
		Successful: res.Successful,
		Reason:     res.Reason,
	}, nil
}

func (h *ChallengeHandler) GetShardHeight(ctx context.Context, req *pbchallenge.GetShardHeightRequest) (*pbchallenge.GetShardHeightResponse, error) {
	return &pbchallenge.GetShardHeightResponse{Height: currentHeight()}, nil
}
