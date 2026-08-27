package request_chain

// request_chain_proof.go —— 带证明读取的分片客户端（ChainProofRpc）。
// tee-host 配置 sharding.verify_merkle=true 时由 enclave_handler 调用，
// master 将值 + proof 捕获进 ReadContext，guardian 复执时逐项验证（论文 §IV-B2）。

import (
	"context"
	"fmt"

	pbproof "tee-host/module/pb-proof-go"
	"tee-host/module/partition"
	"tee-host/module/readctx"

	"google.golang.org/grpc"
)

func proofClient(endpoint string) (pbproof.ChainProofRpcClient, *grpc.ClientConn, error) {
	conn, err := grpc.Dial(endpoint, grpc.WithInsecure())
	if err != nil {
		return nil, nil, err
	}
	return pbproof.NewChainProofRpcClient(conn), conn, nil
}

func endpointFor(addr string) (string, error) {
	address := partition.GlobalMap.GetShardEndpoint(addr)
	if address == "" {
		return "", fmt.Errorf("no rpc endpoint for shard of addr %s (shard_num=%d, endpoints=%d)",
			addr, partition.GlobalMap.ShardNum, len(partition.GlobalMap.ShardEndpoints))
	}
	return address, nil
}

// GetStateWithProof 取存储槽值 + storage-trie proof。
func GetStateWithProof(addr, key string) (string, readctx.ProofMeta, error) {
	address, err := endpointFor(addr)
	if err != nil {
		return "", readctx.ProofMeta{}, err
	}
	fmt.Printf("[Demo] Fetching state from shard (with merkle proof): addr=%s key=%s -> %s\n", addr, key, address)

	c, conn, err := proofClient(address)
	if err != nil {
		return "", readctx.ProofMeta{}, err
	}
	defer conn.Close()
	resp, err := c.GetStateWithProof(context.Background(), &pbproof.GetStateWithProofRequest{AddrHex: addr, KeyHex: key})
	if err != nil {
		return "", readctx.ProofMeta{}, err
	}
	if !resp.GetSuccess() {
		return "", readctx.ProofMeta{}, fmt.Errorf("GetStateWithProof rejected by shard")
	}
	return resp.GetValueHex(), readctx.ProofMeta{
		Proof:     resp.GetProof(),
		Anchor:    resp.GetStorageRootHex(),
		StateRoot: resp.GetStateRootHex(),
		Height:    uint64(resp.GetHeight()),
	}, nil
}

// GetAccountWithProof 取账户 + state-trie proof（+ 代码）。
func GetAccountWithProof(addr string) (*pbproof.ProofAccount, readctx.ProofMeta, []byte, error) {
	address, err := endpointFor(addr)
	if err != nil {
		return nil, readctx.ProofMeta{}, nil, err
	}
	fmt.Printf("[Demo] Fetching account from shard (with merkle proof): addr=%s -> %s\n", addr, address)

	c, conn, err := proofClient(address)
	if err != nil {
		return nil, readctx.ProofMeta{}, nil, err
	}
	defer conn.Close()
	resp, err := c.GetAccountWithProof(context.Background(), &pbproof.GetAccountWithProofRequest{AddrHex: addr})
	if err != nil {
		return nil, readctx.ProofMeta{}, nil, err
	}
	if !resp.GetSuccess() {
		return nil, readctx.ProofMeta{}, nil, fmt.Errorf("GetAccountWithProof rejected by shard")
	}
	return resp.GetAccount(), readctx.ProofMeta{
		Proof:     resp.GetAccountProof(),
		Anchor:    resp.GetStateRootHex(),
		StateRoot: resp.GetStateRootHex(),
		Height:    uint64(resp.GetHeight()),
	}, resp.GetCode(), nil
}

// GetCodeWithProof 取合约代码 + 归属账户（code_hash 经 proof 认证）+ state-trie proof。
// 账户必须随行返回：enclave 侧以「已证账户」的 code_hash 认证代码。
func GetCodeWithProof(addr string) (*pbproof.ProofAccount, []byte, readctx.ProofMeta, error) {
	address, err := endpointFor(addr)
	if err != nil {
		return nil, nil, readctx.ProofMeta{}, err
	}
	fmt.Printf("[Demo] Fetching contract code from shard (with merkle proof): addr=%s -> %s\n", addr, address)

	c, conn, err := proofClient(address)
	if err != nil {
		return nil, nil, readctx.ProofMeta{}, err
	}
	defer conn.Close()
	resp, err := c.GetCodeWithProof(context.Background(), &pbproof.GetCodeWithProofRequest{AddrHex: addr})
	if err != nil {
		return nil, nil, readctx.ProofMeta{}, err
	}
	if !resp.GetSuccess() {
		return nil, nil, readctx.ProofMeta{}, fmt.Errorf("GetCodeWithProof rejected by shard")
	}
	return resp.GetAccount(), resp.GetCode(), readctx.ProofMeta{
		Proof:     resp.GetAccountProof(),
		Anchor:    resp.GetStateRootHex(),
		StateRoot: resp.GetStateRootHex(),
		Height:    uint64(resp.GetHeight()),
	}, nil
}
