/*
Copyright (C) BABEC. All rights reserved.
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.

SPDX-License-Identifier: Apache-2.0
*/

package server

import (
	"context"
	"fmt"
	"net"
	"github.com/mdlayher/vsock"
	"tee-enclave/conf"
	"tee-enclave/handler"

	"chainmaker.org/chainmaker/logger/v2"
	grpc_middleware "github.com/grpc-ecosystem/go-grpc-middleware"
	"google.golang.org/grpc"

	apiPb "tee-host/module/pb-to-enclave-go/api"
)

// RPCServer struct define
type RPCServer struct {
	grpcServer *grpc.Server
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
	grpcServer, err := newGrpc()
	if err != nil {
		return nil, fmt.Errorf("new grpc server failed: %s", err.Error())
	}

	return &RPCServer{
		grpcServer: grpcServer,
		log:        rpcLog,
	}, nil
}

func newGrpc() (*grpc.Server, error) {
	var opts []grpc.ServerOption

	opts = []grpc.ServerOption{
		grpc_middleware.WithUnaryServerChain(
			RecoveryInterceptor,
			// LoggingInterceptor,
			BlackListInterceptor(),
		),
	}

	opts = append(opts, grpc.MaxSendMsgSize(100*1024*1024))
	opts = append(opts, grpc.MaxRecvMsgSize(100*1024*1024))

	server := grpc.NewServer(opts...)

	return server, nil
}

// Start - start RPCServer
// 监听方式由配置文件 config/config.yml 决定：tcp（普通环境）| vsock（enclave 环境）。
func (s *RPCServer) Start() error {
	var (
		err error
	)
	s.ctx, s.cancel = context.WithCancel(context.Background())

	s.isShutdown = false

	if err = s.RegisterHandler(); err != nil {
		return fmt.Errorf("register handler failed: %s", err.Error())
	}

	c := conf.Config
	var listener net.Listener
	switch c.Mode {
	case "vsock":
		listener, err = vsock.Listen(c.VsockPort, nil)
		if err != nil {
			return fmt.Errorf("failed to listen on vsock port %d: %v", c.VsockPort, err)
		}
		fmt.Println("rpc server starting listen on vsock port", c.VsockPort)
		s.log.Infof("gRPC server listening on vsock port %d", c.VsockPort)
	default: // tcp
		listener, err = net.Listen("tcp", c.TcpListen)
		if err != nil {
			return fmt.Errorf("failed to listen on tcp %s: %v", c.TcpListen, err)
		}
		fmt.Println("rpc server starting listen on tcp", c.TcpListen)
		s.log.Infof("gRPC server listening on tcp %s", c.TcpListen)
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
