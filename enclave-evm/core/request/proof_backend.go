package request

// proof_backend.go —— backend 共用的带证明读取实现（论文 §IV-B2）。
//
// VerifyMerkle=true 时，TcpBackend/VsockBackend 改走 EnclaveProofRpc：
// 值 + Merkle proof 一并取回，先在本地验证再交给 EVM；任何一项验证失败即中止执行
// （防御性 fail-closed）。验证通过的读取打 [Demo] 日志并在块结束时汇总计数。
//
// master 与 guardian 复执共用该路径：guardian 的请求由 tee-host 从 ReadContext
// 应答同一份 proof，因此 guardian 亦逐项验证 read set（论文对复执的要求）。

import (
	"context"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"

	pbproof "tee-host/module/pb-proof-go"
)

// verifiedReads 抽象「打开一条到 host enclave_server 的连接」；
// TcpBackend / VsockBackend 各自实现（TCP 直连 / vsock 拨号）。
type verifiedReads interface {
	openProofClient() (pbproof.EnclaveProofRpcClient, func(), error)
}

// proofGetState 带证明的存储槽读取：取回 → 验证 → 返回值（fail-closed）。
func proofGetState(b verifiedReads, addr, key string) (common.Hash, error) {
	c, done, err := b.openProofClient()
	if err != nil {
		return common.Hash{}, err
	}
	defer done()

	resp, err := c.GetStateWithProof(context.Background(), &pbproof.GetStateWithProofRequest{AddrHex: addr, KeyHex: key})
	if err != nil {
		return common.Hash{}, err
	}
	if !resp.GetSuccess() {
		return common.Hash{}, fmt.Errorf("GetStateWithProof rejected")
	}
	height := uint64(resp.GetHeight())
	root := common.HexToHash(resp.GetStorageRootHex())
	if err := VerifyStorageProof(root, key, resp.GetValueHex(), height, resp.GetProof()); err != nil {
		return common.Hash{}, fmt.Errorf("state read verify failed for %s/%s: %w", addr, key, err)
	}
	fmt.Printf("[Demo] Merkle proof verified (kind=state, addr=%s key=%s height=%d nodes=%d)\n",
		addr, key, height, len(resp.GetProof()))
	return common.HexToHash(resp.GetValueHex()), nil
}

// proofGetAccount 带证明的账户读取：账户 proof + code_hash→代码认证。
func proofGetAccount(b verifiedReads, addr string) (*types.StateAccount, error) {
	c, done, err := b.openProofClient()
	if err != nil {
		return nil, err
	}
	defer done()

	resp, err := c.GetAccountWithProof(context.Background(), &pbproof.GetAccountWithProofRequest{AddrHex: addr})
	if err != nil {
		return nil, err
	}
	if !resp.GetSuccess() {
		return nil, fmt.Errorf("GetAccountWithProof rejected")
	}
	facts, err := accountFactsFromPb(resp.GetAccount())
	if err != nil {
		return nil, err
	}
	height := uint64(resp.GetHeight())
	stateRoot := common.HexToHash(resp.GetStateRootHex())
	if err := VerifyAccountProof(stateRoot, addr, facts, height, resp.GetAccountProof()); err != nil {
		return nil, fmt.Errorf("account read verify failed for %s: %w", addr, err)
	}
	fmt.Printf("[Demo] Merkle proof verified (kind=account, addr=%s height=%d nodes=%d)\n",
		addr, height, len(resp.GetAccountProof()))

	acct := &types.StateAccount{
		Nonce:    facts.Nonce,
		Balance:  new(uint256.Int),
		Root:     facts.StorageRoot,
		CodeHash: facts.CodeHash,
	}
	acct.Balance.SetFromBig(facts.Balance)
	if len(acct.CodeHash) == 0 {
		acct.CodeHash = types.EmptyCodeHash[:]
	}
	// 随行代码若存在则一并按已证 code_hash 认证
	if code := resp.GetCode(); len(code) > 0 {
		if err := VerifyCodeAgainstProvenHash(acct.CodeHash, code); err != nil {
			return nil, err
		}
		fmt.Printf("[Demo] Merkle proof verified (kind=code-with-account, addr=%s bytes=%d)\n", addr, len(code))
	}
	return acct, nil
}

// proofGetCode 带证明的合约代码读取：account proof 认证 code_hash，再比对 keccak(code)。
func proofGetCode(b verifiedReads, addr string) ([]byte, error) {
	c, done, err := b.openProofClient()
	if err != nil {
		return nil, err
	}
	defer done()

	resp, err := c.GetCodeWithProof(context.Background(), &pbproof.GetCodeWithProofRequest{AddrHex: addr})
	if err != nil {
		return nil, err
	}
	if !resp.GetSuccess() {
		return nil, fmt.Errorf("GetCodeWithProof rejected")
	}
	facts, err := accountFactsFromPb(resp.GetAccount())
	if err != nil {
		return nil, err
	}
	height := uint64(resp.GetHeight())
	if err := VerifyAccountProof(common.HexToHash(resp.GetStateRootHex()), addr, facts, height, resp.GetAccountProof()); err != nil {
		return nil, fmt.Errorf("code ownership verify failed for %s: %w", addr, err)
	}
	code := resp.GetCode()
	codeHash := facts.CodeHash
	if len(codeHash) == 0 {
		codeHash = types.EmptyCodeHash[:]
	}
	if err := VerifyCodeAgainstProvenHash(codeHash, code); err != nil {
		return nil, err
	}
	fmt.Printf("[Demo] Merkle proof verified (kind=code, addr=%s bytes=%d height=%d)\n", addr, len(code), height)
	return code, nil
}

// accountFactsFromPb 把 pb-proof 的账户投影转为可比字段（balance 为十进制字符串）。
func accountFactsFromPb(a *pbproof.ProofAccount) (AccountFacts, error) {
	if a == nil {
		return AccountFacts{Balance: new(big.Int)}, nil
	}
	bal, ok := new(big.Int).SetString(a.GetBalance(), 10)
	if !ok {
		return AccountFacts{}, fmt.Errorf("invalid balance %q", a.GetBalance())
	}
	return AccountFacts{
		Nonce:       uint64(a.GetNonce()),
		Balance:     bal,
		CodeHash:    a.GetCodeHash(),
		StorageRoot: common.HexToHash(a.GetRootHash()),
	}, nil
}
