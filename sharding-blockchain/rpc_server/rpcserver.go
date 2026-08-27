/*
Copyright (C) BABEC. All rights reserved.
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.

SPDX-License-Identifier: Apache-2.0
*/

package rpc_server

import (
	"context"
	"fmt"
	"net"


	"chainmaker.org/chainmaker/logger/v2"
	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	"google.golang.org/grpc"



	"blockEmulator/rpc_handler"
	apiPb "tee-host/module/pb-to-chain-go/api"

	// 扩展服务：跨分片读取的 Merkle proof 认证 + enclave 注册/质押/Challenge。
	// 两者均按需启用：proof 走 tee-host/enclave 配置开关；Challenge 受
	// params.EnableChallenge 约束。注册本身始终可用（Commit-Reveal 演示用）。
	pbproof "tee-host/module/pb-proof-go"
	pbchallenge "tee-host/module/pb-challenge-go"
)

// RPCServer struct define
type RPCServer struct {
	grpcServer *grpc.Server
	log        *logger.CMLogger
	listenPort int // 分片查询 rpc_server 监听端口（默认 12886 + shardID，由 build.go 传入）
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
// listenPort: 该分片查询 rpc_server 的监听端口（由调用方按 shardID 计算后传入）。
func NewRpcServer(listenPort int) (*RPCServer, error) {
	// 初始化包级 logger：原 rpcLog 从未赋值，Start/middleware 打日志会 nil panic。
	rpcLog = logger.GetLogger("rpc_server")
	grpcServer, err := newGrpc()
	if err != nil {
		return nil, fmt.Errorf("new grpc server failed, %s", err.Error())
	}

	return &RPCServer{
		grpcServer: grpcServer,
		log:        rpcLog,
		listenPort: listenPort,
	}, nil
}

func newGrpc() (*grpc.Server, error) {
	var opts []grpc.ServerOption

	opts = []grpc.ServerOption{
		grpc_middleware.WithUnaryServerChain(
			RecoveryInterceptor,
			// LoggingInterceptor,
		),
	}

	opts = append(opts, grpc.MaxSendMsgSize(10*1024*1024))
	opts = append(opts, grpc.MaxRecvMsgSize(10*1024*1024))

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

	endPoint := fmt.Sprintf("%s:%d", "0.0.0.0", s.listenPort)
	fmt.Println("rpc server listen on ", endPoint)
	listener, err := net.Listen("tcp", endPoint)
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %v", endPoint, err)
	}

	go func() {
		err = s.grpcServer.Serve(listener)
		if err != nil {
			s.log.Errorf("gRPC Serve failed, %s", err.Error())
		}
	}()

	s.log.Infof("gRPC server listen on %s", endPoint)

	return nil
}

// RegisterHandler - register apiservice handler to rpcserver
func (s *RPCServer) RegisterHandler() error {
	apiHandler := rpc_handler.NewHandler()
	apiPb.RegisterRpcServer(s.grpcServer, apiHandler)
	pbproof.RegisterChainProofRpcServer(s.grpcServer, rpc_handler.NewProofHandler())
	pbchallenge.RegisterChallengeApiServer(s.grpcServer, rpc_handler.NewChallengeHandler())
	return nil
}

// Stop - stop RPCServer
func (s *RPCServer) Stop() {
	s.isShutdown = true
	s.cancel()
	s.grpcServer.Stop()
	s.log.Info("RPCServer is stopped!")
}
