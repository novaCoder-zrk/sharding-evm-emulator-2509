package rpcmodule


import (
	"blockEmulator/params"
	"context"
	"fmt"
	"log"
	"tee-host/module/pb-go/api"
	"tee-host/module/pb-go/common" 
	"github.com/ethereum/go-ethereum/core/types"
	"google.golang.org/grpc"
)

func TestRpc() {

	address := params.RpcEndPoint 
	conn, err := grpc.Dial(address, grpc.WithInsecure()) 
	if err != nil {
		log.Fatalf("Failed to connect: %v", err)
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	request := &common.AddNumRequest{
		Num1: 5,
		Num2: 3,
	}

	resp, err := client.AddNum(context.Background(), request)
	if err != nil {
		log.Fatalf("Error calling AddNum: %v", err)
	}

	fmt.Printf("Response from AddNum: %v\n", resp)
}

// SendBlockTxsToTee 将整个区块中需要跨分片执行的交易（CSCTxs）发送到 TEE Host
// blockNumber: 区块高度
// csctxRoot: CSCTx Merkle Root
// txs: 需要发送到 TEE 执行的跨分片合约交易
// 提交后立即返回（异步处理），RWSetTx 由 tee-host 通过 PutRWTx 推回分片
func SendBlockTxsToTee(blockNumber uint64, csctxRoot []byte, txs []*types.Transaction) {
	if len(txs) == 0 {
		return
	}

	address := params.TeeEndPointForShard(params.ShardID) // 本分片 enclave pool 的 major 入口

	conn, err := grpc.Dial(address, grpc.WithInsecure())
	if err != nil {
		log.Fatalf("Failed to connect: %v", err)
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	txrlp := make([][]byte, 0)
	for _, tx := range txs {
		tx_bytes, err := tx.MarshalBinary()
		if err != nil {
			fmt.Printf("Error marshalling tx: %v", err)
			continue
		}
		txrlp = append(txrlp, tx_bytes)
	}

	request := &common.TxsRequest{
		TxsRlp:      txrlp,
		BlockNumber: blockNumber,
		CsctxRoot:   csctxRoot,
		ShardId:     int64(params.ShardID), // 源分片 ID，tee-host 据此把 RWSetTx 经 PutRWTx 回推到本分片
	}

	fmt.Printf("[Demo] Forward transaction request to enclave: source_shard=%d block=%d cnt=%d endpoint=%s\n",
		params.ShardID, blockNumber, len(txrlp), address)

	resp, err := client.SendTxs(context.Background(), request)
	if err != nil {
		log.Fatalf("Error calling SendTxs: %v", err)
	}

	fmt.Printf("Block %d: %d CSCTxs submitted to tee-host, accepted=%v\n",
		blockNumber, len(txs), resp.Success)
}