package server

import (
	"context"
	"fmt"
	"net"
	"os"	
	"strings"

	"google.golang.org/grpc/peer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"runtime/debug"
	"tee-host/module/conf"
)


const (
	//UNKNOWN unknown string
	UNKNOWN = "unknown"
)

// RecoveryInterceptor - set recovery interceptor
//  @return unc
func RecoveryInterceptor(ctx context.Context, req interface{},
	_ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {

	defer func() {
		if e := recover(); e != nil {
			stack := debug.Stack()
			os.Stderr.Write(stack)
			rpcLog.Errorf("panic stack: %s", string(stack))
			err = status.Errorf(codes.Internal, "Panic err: %v", e)
		}
	}()

	return handler(ctx, req)
}


func LoggingInterceptor(ctx context.Context, req interface{},
	info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {

	addr := GetClientAddr(ctx)

	rpcLog.Debugf("[%s] call gRPC method: %s", addr, info.FullMethod)
	str := fmt.Sprintf("req detail: %+v", req)
	if len(str) > 1024 {
		str = str[:1024] + " ......"
	}
	rpcLog.Info(str)
	resp, err := handler(ctx, req)
	// rpcLog.Debugf("[%s] call gRPC method: %s, resp detail: %+v", addr, info.FullMethod, resp)
	return resp, err
}


// GetClientAddr 
//  @param ctx
//  @return string
func GetClientAddr(ctx context.Context) string {
	pr, ok := peer.FromContext(ctx)
	if !ok {
		rpcLog.Errorf("getClientAddr FromContext failed")
		return UNKNOWN
	}

	if pr.Addr == net.Addr(nil) {
		rpcLog.Errorf("getClientAddr failed, peer.Addr is nil")
		return UNKNOWN
	}

	return pr.Addr.String()
}


// BlackListInterceptor - set ip blacklist interceptor
//  @return grpc.UnaryServerInterceptor
func BlackListInterceptor() grpc.UnaryServerInterceptor {

	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (
		interface{}, error) {

		// tee-host/module/conf.Config 只在 tee-host 进程内初始化；
		// 本拦截器也被 tee-enclave 复用（其进程不加载该全局配置），
		// 因此每次请求时惰性读取并做 nil 防护，避免启动期空指针 panic。
		var blackIps []string
		if c := conf.Config; c != nil && c.RpcConfig != nil {
			blackIps = c.RpcConfig.BlackList
		}

		ipAddr := getClientIp(ctx)
		for _, blackIp := range blackIps {
			if ipAddr == blackIp {
				errMsg := fmt.Sprintf("%s is rejected by black list [%s]", info.FullMethod, ipAddr)
				rpcLog.Warn(errMsg)
				return nil, status.Error(codes.ResourceExhausted, errMsg)
			}
		}

		return handler(ctx, req)
	}
}

func getClientIp(ctx context.Context) string {
	addr := GetClientAddr(ctx)
	return strings.Split(addr, ":")[0]
}
