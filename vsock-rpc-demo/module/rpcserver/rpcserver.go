/*
Copyright (C) BABEC. All rights reserved.
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.

SPDX-License-Identifier: Apache-2.0
*/

package rpcserver

import (
	"context"
	"fmt"
	// "net"
	"github.com/mdlayher/vsock"

	"chainmaker.org/chainmaker/logger/v2"
	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	"google.golang.org/grpc"


	"vsock-rpc/module/conf"
	"vsock-rpc/module/handler"
	apiPb "vsock-rpc/module/pb-go/api"
)

// RPCServer struct define
type RPCServer struct {
	grpcServer *grpc.Server
	config     *conf.RpcConfig
	log        *logger.CMLogger
	ctx        context.Context
	cancel     context.CancelFunc
	isShutdown bool
}

// TLS Mode
const (
	TLS_MODE_DISABLE = "disable"
	TLS_MODE_TWOWAY  = "twoway"
)

var (
	rpcLog *logger.CMLogger
)

// NewRPCServer - new RPCServer object
func NewRpcServer() (*RPCServer, error) {
	rpcLog = logger.GetLogger("tee-host")
	rpcConfig := conf.Config.RpcConfig
	grpcServer, err := newGrpc(rpcConfig)
	if err != nil {
		return nil, fmt.Errorf("new grpc server failed, %s", err.Error())
	}

	return &RPCServer{
		grpcServer: grpcServer,
		config:     rpcConfig,
		log:        rpcLog,
	}, nil
}

func newGrpc(rpcConfig *conf.RpcConfig) (*grpc.Server, error) {
	var opts []grpc.ServerOption

	opts = []grpc.ServerOption{
		grpc_middleware.WithUnaryServerChain(
			RecoveryInterceptor,
			// LoggingInterceptor,
			BlackListInterceptor(),
		),
	}

	opts = append(opts, grpc.MaxSendMsgSize(rpcConfig.MaxSendMsgSize*1024*1024))
	opts = append(opts, grpc.MaxRecvMsgSize(rpcConfig.MaxRecvMsgSize*1024*1024))

	server := grpc.NewServer(opts...)

	return server, nil
}

// Start - start RPCServer
func (s *RPCServer) Start() error {
	var (
		err error
	)
	s.ctx, s.cancel = context.WithCancel(context.Background())

	s.isShutdown = false

	if err = s.RegisterHandler(); err != nil {
		return fmt.Errorf("register handler failed, %s", err.Error())
	}

	// endPoint := fmt.Sprintf("%s:%d", "0.0.0.0",conf.Config.RpcConfig.Port)
	// fmt.Println("rpc server listen on ", endPoint)
	// listener, err := net.Listen("tcp", endPoint)
	listener, err := vsock.Listen(5000, nil)
	fmt.Println("rpc server starting listen on vsock port", 5000)
	if err != nil {
		return fmt.Errorf("failed to listen on vsock port %d: %v", 5000, err)
	}

	// 启动一个新的 goroutine 来运行 gRPC 服务
	go func() {
		// 调用 gRPC 的 Serve 方法启动服务器
		err = s.grpcServer.Serve(listener)
		if err != nil {
			// 如果 gRPC 启动失败，记录错误日志
			s.log.Errorf("gRPC Serve failed, %s", err.Error())
		}
	}()

	s.log.Infof("gRPC server listening on vsock port %d", 5000)

	return nil
}

// RegisterHandler - register apiservice handler to rpcserver
func (s *RPCServer) RegisterHandler() error {
	apiHandler := handler.NewHandler()
	apiPb.RegisterRpcServer(s.grpcServer, apiHandler)
	return nil
}

// Stop - stop RPCServer
func (s *RPCServer) Stop() {
	s.isShutdown = true
	s.cancel()
	s.grpcServer.Stop()
	s.log.Info("RPCServer is stopped!")
}
