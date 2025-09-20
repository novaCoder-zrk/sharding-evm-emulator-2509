package main

import (
	"context"
	"fmt"
	"log"
	"google.golang.org/grpc"
	"tee-host/module/pb-go/api"
	"tee-host/module/pb-go/common"  // 引入 rpc_node.proto 中的定义
)

func main() {
	// 设置 gRPC 服务器地址
	address := "localhost:9938" // 修改为你服务器的地址和端口

	// 连接到 gRPC 服务器
	conn, err := grpc.Dial(address, grpc.WithInsecure())  // 使用 Insecure() 进行无安全连接（根据需要修改）
	if err != nil {
		log.Fatalf("Failed to connect: %v", err)
	}
	defer conn.Close()

	// 创建 gRPC 客户端
	client := api.NewRpcClient(conn)

	// 构造请求数据
	request := &common.AddNumRequest{
		Num1: 5,
		Num2: 3,
	}

	// 调用 gRPC 服务
	resp, err := client.AddNum(context.Background(), request)
	if err != nil {
		log.Fatalf("Error calling AddNum: %v", err)
	}

	// 输出响应
	fmt.Printf("Response from AddNum: %v\n", resp)
}
