/*
Copyright (C) BABEC. All rights reserved.
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.

SPDX-License-Identifier: Apache-2.0
*/

package enclave_server

import (
	"context"
	"fmt"
	"net"
	"github.com/mdlayher/vsock"

	"chainmaker.org/chainmaker/logger/v2"
	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	"google.golang.org/grpc"

	"tee-host/module/conf"
	"tee-host/module/handler/enclave_handler"
	apiPb "tee-host/module/pb-enclave-host-go/api"
	pbproof "tee-host/module/pb-proof-go"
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
		return nil, fmt.Errorf("new grpc server failed: %s", err.Error())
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
// 监听方式由配置文件 config.yml 的 enclave 段决定：tcp（普通环境）| vsock（enclave 环境）。
func (s *RPCServer) Start() error {
	var (
		err error
	)
	s.ctx, s.cancel = context.WithCancel(context.Background())

	s.isShutdown = false

	if err = s.RegisterHandler(); err != nil {
		return fmt.Errorf("register handler failed: %s", err.Error())
	}

	ec := conf.Config.EnclaveConfig
	var listener net.Listener
	switch ec.Mode {
	case "vsock":
		listener, err = vsock.Listen(ec.ServerVsockPort, nil)
		if err != nil {
			return fmt.Errorf("failed to listen on vsock port %d: %v", ec.ServerVsockPort, err)
		}
		fmt.Println("enclave_server starting listen on vsock port", ec.ServerVsockPort)
		s.log.Infof("gRPC server listening on vsock port %d", ec.ServerVsockPort)
	default: // tcp
		endPoint := fmt.Sprintf("%s:%d", ec.ServerTcpHost, ec.ServerTcpPort)
		listener, err = net.Listen("tcp", endPoint)
		if err != nil {
			return fmt.Errorf("failed to listen on tcp %s: %v", endPoint, err)
		}
		fmt.Println("enclave_server starting listen on tcp", endPoint)
		s.log.Infof("gRPC server listening on tcp %s", endPoint)
	}

	go func() {
		err = s.grpcServer.Serve(listener)
		if err != nil {
			s.log.Errorf("gRPC Serve failed: %s", err.Error())
		}
	}()

	return nil
}

// RegisterHandler - register apiservice handler to rpcserver
func (s *RPCServer) RegisterHandler() error {
	apiHandler := enclave_handler.NewHandler()
	apiPb.RegisterRpcServer(s.grpcServer, apiHandler)
	// 带证明读取服务（论文 §IV-B2）：同一 GlobalHandler 双重角色注册。
	// 仅当 sharding.verify_merkle=true 时 enclave 侧才会拨此服务。
	pbproof.RegisterEnclaveProofRpcServer(s.grpcServer, apiHandler)
	return nil
}

// Stop - stop RPCServer
func (s *RPCServer) Stop() {
	s.isShutdown = true
	s.cancel()
	s.grpcServer.Stop()
	s.log.Info("RPCServer is stopped!")
}
