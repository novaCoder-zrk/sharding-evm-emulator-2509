package enclave_pool

import (
	"context"
	"fmt"
	"net"
	"time"

	"chainmaker.org/chainmaker/logger/v2"
	"google.golang.org/grpc"

	"tee-host/module/conf"
	"tee-host/module/handler/enclave_handler"
	pbpool "tee-host/module/pb-pool-go"
	"tee-host/module/readctx"
	requst_enclave "tee-host/module/request/request_enclave"
)

// ReplicaServer slave 侧服务：收 master 的 ReplicateExec，从 ReadContext 复执，Vote 回 master。
type ReplicaServer struct {
	pbpool.UnimplementedPoolRpcServer
	log        *logger.CMLogger
	mode       string
	self       conf.PoolNode // 本节点（slave）
	masterAddr string        // master 的 pool_rpc（投票目标）
	timeout    time.Duration

	grpcServer *grpc.Server
}

// NewReplicaServer 创建 slave 服务。masterAddr 为本 pool master 的 pool_rpc 地址。
func NewReplicaServer(cfg *conf.EnclavePoolsConfig, self conf.PoolNode, masterAddr string) *ReplicaServer {
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &ReplicaServer{
		log:        logger.GetLogger("ReplicaServer"),
		mode:       cfg.Mode,
		self:       self,
		masterAddr: masterAddr,
		timeout:    timeout,
	}
}

// Start 启动 pool_rpc（ReplicateExec）gRPC 服务。
func (s *ReplicaServer) Start() error {
	s.grpcServer = grpc.NewServer(
		grpc.MaxSendMsgSize(poolMsgSizeMB*1024*1024),
		grpc.MaxRecvMsgSize(poolMsgSizeMB*1024*1024),
	)
	pbpool.RegisterPoolRpcServer(s.grpcServer, s)

	addr := s.self.PoolRpc
	if addr == "" {
		return fmt.Errorf("slave pool_rpc address empty")
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("slave listen pool_rpc %s: %w", addr, err)
	}
	go func() {
		if err := s.grpcServer.Serve(lis); err != nil {
			s.log.Errorf("pool_rpc Serve failed: %v", err)
		}
	}()
	s.log.Infof("slave pool_rpc listening on %s, master=%s, enclave=%s:%s",
		addr, s.masterAddr, s.self.Enclave.TcpHost, s.self.Enclave.TcpPort)
	return nil
}

// Stop 停止 pool_rpc。
func (s *ReplicaServer) Stop() {
	if s.grpcServer != nil {
		s.grpcServer.GracefulStop()
	}
	s.log.Info("ReplicaServer stopped")
}

// ReplicateExec slave 侧实现：收 master 广播的块 → 挂 ReadContext → 复执 → Vote 回 master。
func (s *ReplicaServer) ReplicateExec(ctx context.Context, req *pbpool.ReplicateExecRequest) (*pbpool.ReplicateExecAck, error) {
	blockID := req.GetBlockId()
	s.log.Infof("[slave] recv ReplicateExec: blockID=%s, txs=%d, sourceShard=%d, H_m=%s",
		blockID, len(req.GetTxsRlp()), req.GetSourceShardId(), shortHash(req.GetMasterHash()))

	if len(req.GetTxsRlp()) == 0 {
		s.vote(blockID, "", false)
		return &pbpool.ReplicateExecAck{Accepted: true}, nil
	}

	// 反序列化 ReadContext
	rc, err := readctx.UnmarshalReadContext(req.GetReadContext())
	if err != nil {
		s.log.Errorf("[slave] block %s: unmarshal readctx failed: %v", blockID, err)
		s.vote(blockID, "", false)
		return &pbpool.ReplicateExecAck{Accepted: true}, nil
	}

	// 挂 ReadContext → 复执（enclave 的状态请求由 host 从 ReadContext 应答，不转发分片）
	h := enclave_handler.GlobalHandler
	if h == nil {
		s.log.Errorf("[slave] enclave_handler not initialized")
		s.vote(blockID, "", false)
		return &pbpool.ReplicateExecAck{Accepted: true}, nil
	}
	h.AttachReadContext(rc)
	rwList, err := requst_enclave.ExecBlockOn(s.mode, &s.self.Enclave, req.GetTxsRlp())
	h.DetachReadContext()

	if err != nil {
		s.log.Errorf("[slave] block %s: ExecBlock failed: %v", blockID, err)
		s.vote(blockID, "", false)
		return &pbpool.ReplicateExecAck{Accepted: true}, nil
	}

	// H_s（去 Sign）并 Vote
	hs, err := rwsetHash(rwList)
	if err != nil {
		s.log.Errorf("[slave] block %s: hash failed: %v", blockID, err)
		s.vote(blockID, "", false)
		return &pbpool.ReplicateExecAck{Accepted: true}, nil
	}
	match := hs == req.GetMasterHash()
	s.log.Infof("[slave] block %s: exec done, H_s=%s, match=%v", blockID, shortHash(hs), match)
	fmt.Printf("[Demo] Enclave pool guardian: re-executed block %s (source_shard=%d), rwset hash match=%v, voting agree\n",
		blockID[:16], req.GetSourceShardId(), match)
	s.vote(blockID, hs, true)

	return &pbpool.ReplicateExecAck{Accepted: true}, nil
}

// vote 把投票发回 master。
func (s *ReplicaServer) vote(blockID, slaveHash string, ok bool) {
	req := &pbpool.VoteRequest{
		BlockId:   blockID,
		SlaveHash: slaveHash,
		Ok:        ok,
	}
	voteTimeout := s.timeout
	if voteTimeout < 10*time.Second {
		voteTimeout = 10 * time.Second
	}
	ack, err := vote(s.masterAddr, req, voteTimeout)
	if err != nil {
		s.log.Warnf("[slave] block %s: Vote to %s failed: %v", blockID, s.masterAddr, err)
		return
	}
	s.log.Infof("[slave] block %s: Vote sent, received=%v", blockID, ack.GetReceived())
}

// Vote slave 不服务此 RPC（仅 master 服务）。
func (s *ReplicaServer) Vote(ctx context.Context, req *pbpool.VoteRequest) (*pbpool.VoteAck, error) {
	return nil, fmt.Errorf("slave node does not serve Vote")
}
