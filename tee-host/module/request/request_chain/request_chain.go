package request_chain

import (
	"context"
	"fmt"
	// "encoding/json"
	// "net"
	"tee-host/module/pb-to-chain-go/api"
	"tee-host/module/pb-to-chain-go/common"
	"tee-host/module/partition"

	"google.golang.org/grpc"

	// "github.com/holiman/uint256"
	// "math/big"

	// "tee-host/module/types"
)


// PutRWTx 把 TEE 产出的 RWSetTx 回推到源分片（调用 SendTxs 的分片）的 rpc_server。
// shardID 由 enclave_pool 从 TxsRequest.shard_id 透传而来；越界/未配置端点返回明确错误。
func PutRWTx(rwTxBytes []byte, shardID int) error {

	address := partition.GlobalMap.GetShardEndpointByShardID(shardID)
	if address == "" {
		return fmt.Errorf("PutRWTx: no rpc endpoint for shard %d (shard_num=%d, endpoints=%d)",
			shardID, partition.GlobalMap.ShardNum, len(partition.GlobalMap.ShardEndpoints))
	}

	conn, err := grpc.Dial(address, grpc.WithInsecure())
	if err != nil {
		return err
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
	return nil
}

func GetState(addr string, key string) (string, error){

	address := partition.GlobalMap.GetShardEndpoint(addr) // 按 addr 路由到对应分片 rpc_server
	if address == "" {
		return "", fmt.Errorf("GetState: no rpc endpoint for shard of addr %s (shard_num=%d, endpoints=%d)",
			addr, partition.GlobalMap.ShardNum, len(partition.GlobalMap.ShardEndpoints))
	}
	fmt.Printf("[Demo] Fetching state from shard: addr=%s key=%s -> %s\n", addr, key, address)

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

	address := partition.GlobalMap.GetShardEndpoint(addr)
	if address == "" {
		return nil, fmt.Errorf("GetAccount: no rpc endpoint for shard of addr %s (shard_num=%d, endpoints=%d)",
			addr, partition.GlobalMap.ShardNum, len(partition.GlobalMap.ShardEndpoints))
	}
	fmt.Printf("[Demo] Fetching state from shard (account): addr=%s -> %s\n", addr, address)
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

	address := partition.GlobalMap.GetShardEndpoint(addr)
	if address == "" {
		return nil, fmt.Errorf("GetCode: no rpc endpoint for shard of addr %s (shard_num=%d, endpoints=%d)",
			addr, partition.GlobalMap.ShardNum, len(partition.GlobalMap.ShardEndpoints))
	}
	fmt.Printf("[Demo] Fetching contract code from shard: addr=%s -> %s (code_shard=%d)\n",
		addr, address, partition.Addr2Shard(addr, partition.GlobalMap.ShardNum))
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