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


func SendTxsToTee(txs []*types.Transaction) {
	if len(txs) == 0 {
		return
	}

	address := params.RpcEndPoint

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
		TxsRlp: txrlp,
	}

	resp, err := client.SendTxs(context.Background(), request)
	if err != nil {
		log.Fatalf("Error calling SendTxs: %v", err)
	}

	fmt.Printf("Response from SendTxs: %v\n", resp)
}