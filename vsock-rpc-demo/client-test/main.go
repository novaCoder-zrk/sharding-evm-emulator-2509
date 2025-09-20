package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"google.golang.org/grpc"
	"vsock-rpc/module/pb-go/api"
	"vsock-rpc/module/pb-go/common"  // 引入 rpc_node.proto 中的定义
	"github.com/mdlayher/vsock"
)

func main() {
	// 设置 gRPC 服务器地址
	// address := "localhost:9938" // 修改为你服务器的地址和端口

	// // 连接到 gRPC 服务器
	// conn, err := grpc.Dial(address, grpc.WithInsecure())  // 使用 Insecure() 进行无安全连接（根据需要修改）

	const cid = 4
    const port = 5000

    // conn, err := vsock.Dial(cid, port, nil)
	// if err != nil {
	// 	log.Fatalf("Failed to connect: %v", err)
	// }

	conn, err := grpc.Dial(
		"", // target 字符串留空
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return vsock.Dial(cid, port, nil)
		}),
	)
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
