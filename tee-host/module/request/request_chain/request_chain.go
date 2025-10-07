package request_chain

import (
	"context"
	// "encoding/json"
	// "fmt"
	// "net"
	"tee-host/module/pb-to-chain-go/api"
	"tee-host/module/pb-to-chain-go/common"
	"tee-host/module/partition"

	"google.golang.org/grpc"

	// "github.com/holiman/uint256"
	// "math/big"

	// "tee-host/module/types"
)


func PutRWTx(rwTxBytes []byte) error{

	address := "localhost:12886" // send back to shard, modify this ip to real shard ip

	conn, err := grpc.Dial(address, grpc.WithInsecure())  
	if err != nil {
		return  err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)
	request := &common.PutRWTxRequest{
		RwTxBytes: rwTxBytes,
	}

	_, err = client.PutRWTx(context.Background(), request)
	if err != nil {
		return err
	}
	return  nil
}

func GetState(addr string, key string) (string, error){

	address := partition.GlobalMap.Address2Sahrd[addr] // get shard address from partition map

	conn, err := grpc.Dial(address, grpc.WithInsecure())  
	if err != nil {
		return  "", err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)
	request := &common.GetStateRequest{
		AddrHex: addr,
		KeyHex: key,
	}

	resp, err := client.GetState(context.Background(), request)
	if err != nil {
		return "", err
	}
	value :=  resp.GetStateHex()
	return value, nil
}

func GetAccount(addr string) ( *common.Account, error){

	address := partition.GlobalMap.Address2Sahrd[addr]
	conn, err := grpc.Dial(address, grpc.WithInsecure())  
	if err != nil {
		return  nil, err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)
	request := &common.GetAccountRequest{
		AddrHex: addr,
	}

	resp, err := client.GetAccount(context.Background(), request)
	if err != nil {
		return nil, err
	}
	value :=  resp.GetAccount()
	return value, nil
}


func GetCode(addr string) ([]byte, error){

	address := partition.GlobalMap.Address2Sahrd[addr]
	conn, err := grpc.Dial(address, grpc.WithInsecure())  
	if err != nil {
		return  nil, err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)
	request := &common.GetCodeRequest{
		AddrHex: addr,
	}

	resp, err := client.GetCode(context.Background(), request)
	if err != nil {
		return nil, err
	}
	code :=  resp.GetCode()
	return code, nil
}