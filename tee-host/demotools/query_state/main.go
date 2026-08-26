// query_state demo 收尾工具：向指定分片 node0 的 rpc_server (12886+shardID) 查询
// 合约 slot0 的存储值，验证跨分片交易最终状态确实落到了对应分片。
//
// 用法：cd tee-host && go run ./demotools/query_state -endpoint 127.0.0.1:12887 \
//          -contract 0x00000000000000005eed7fc8b076beef00000001 [-key 0x000...0]
package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"math/big"
	"strings"

	"tee-host/module/pb-to-chain-go/api"
	"tee-host/module/pb-to-chain-go/common"

	"google.golang.org/grpc"
)

func main() {
	endpoint := flag.String("endpoint", "127.0.0.1:12887", "分片 rpc_server 地址")
	contract := flag.String("contract", "", "合约地址 hex")
	key := flag.String("key", strings.Repeat("00", 32), "存储槽 hex（默认 slot0）")
	flag.Parse()

	conn, err := grpc.Dial(*endpoint, grpc.WithInsecure())
	if err != nil {
		panic(err)
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)
	resp, err := client.GetState(context.Background(), &common.GetStateRequest{
		AddrHex: *contract,
		KeyHex:  *key,
	})
	if err != nil {
		fmt.Printf("QUERY FAILED: %v\n", err)
		return
	}
	raw := strings.TrimPrefix(resp.GetStateHex(), "0x")
	valBytes, _ := hex.DecodeString(raw)
	val := new(big.Int).SetBytes(valBytes)
	fmt.Printf("[Demo] state on shard(%s): contract=%s slot=%s -> value=%s (raw=%s)\n",
		*endpoint, *contract, *key, val.String(), resp.GetStateHex())
}
