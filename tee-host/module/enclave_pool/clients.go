package enclave_pool

// pool 内 master↔slave 的 gRPC 客户端（ReplicateExec / Vote）。
// pool 内传输固定走 tcp（pool_rpc 为 "ip:port"）；vsock 模式的 pool 内通信为未来增强。

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"

	pbpool "tee-host/module/pb-pool-go"
)

// poolMsgSizeMB pool 内单条消息上限（ReadContext 含全块冷读 + 合约代码，可能较大）。
const poolMsgSizeMB = 100

// dialPool 建立到 pool_rpc 地址的 gRPC 连接（tcp, insecure, 大消息）。
func dialPool(addr string) (*grpc.ClientConn, error) {
	conn, err := grpc.Dial(addr,
		grpc.WithInsecure(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(poolMsgSizeMB*1024*1024),
			grpc.MaxCallSendMsgSize(poolMsgSizeMB*1024*1024),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("dial pool rpc %s: %w", addr, err)
	}
	return conn, nil
}

// replicateExec master→slave：广播待复执的块。超时由调用方 ctx 控制。
func replicateExec(addr string, req *pbpool.ReplicateExecRequest, timeout time.Duration) (*pbpool.ReplicateExecAck, error) {
	conn, err := dialPool(addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return pbpool.NewPoolRpcClient(conn).ReplicateExec(ctx, req)
}

// vote slave→master：投票。超时由调用方控制。
func vote(addr string, req *pbpool.VoteRequest, timeout time.Duration) (*pbpool.VoteAck, error) {
	conn, err := dialPool(addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return pbpool.NewPoolRpcClient(conn).Vote(ctx, req)
}
