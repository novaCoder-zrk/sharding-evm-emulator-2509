package enclave_handler

import (
	"context"
	"fmt"
	"net"
	"sync"

	"chainmaker.org/chainmaker/logger/v2"
	"google.golang.org/grpc/peer"

	"tee-host/module/pb-enclave-host-go/common"
	pbproof "tee-host/module/pb-proof-go"
	chaincommon "tee-host/module/pb-to-chain-go/common"
	"tee-host/module/readctx"
	"tee-host/module/request/request_chain"
)

// Handler 处理 enclave → host 的状态读取请求（GetState/GetAccount/GetCode）。
//
// enclave pool 模式下，同一份 handler 代码承担两种角色（由 PoolExecutor/ReplicaServer 切换）：
//   - master（捕获）：StartCapture 后，转发状态请求到分片、拿到响应后顺手记入 ReadContext；
//     ExecBlock 返回后 StopCapture 取回该块的 ReadContext，广播给 slave。
//   - slave（服务）：AttachReadContext 后，状态请求直接从 ReadContext 取值应答（不转发分片）。
//
// 单节点回退（m=1,c=1）时既不捕获也不服务，纯转发分片 = 原单 enclave 行为。
//
// 详见 ENCLAVE_POOL_DESIGN.md §0 / §5.1。
type Handler struct {
	pbproof.UnimplementedEnclaveProofRpcServer // 带证明读取服务（enclave_handler_proof.go 实现）

	log *logger.CMLogger

	mu sync.Mutex
	// activeReadCtx 当前块级 ReadContext（master 捕获 / slave 服务）；为 nil 表示纯转发分片。
	activeReadCtx *readctx.ReadContext
	// capture=true 表示 master 捕获模式（转发+记录）；false 表示 slave 服务模式（从 ReadContext 取值）。
	capture bool
}

// GlobalHandler 本进程唯一的 enclave_handler 实例（由 enclave_server 注册时设置）。
// PoolExecutor（master）与 ReplicaServer（slave）通过它切换捕获/服务模式。
var GlobalHandler *Handler

func NewHandler() *Handler {
	h := &Handler{
		log: logger.GetLogger("Handler"),
	}
	GlobalHandler = h
	return h
}

func (h *Handler) printRequest(ctx context.Context, method, request string) {
	pr, ok := peer.FromContext(ctx)
	var addr string
	if !ok || pr.Addr == net.Addr(nil) {
		h.log.Errorf("getClientAddr FromContext failed")
		addr = "unknown"
	} else {
		addr = pr.Addr.String()
	}
	h.log.Infof("[%s]: |%s|%s", method, addr, request)
}

// ---- 模式切换（由 PoolExecutor / ReplicaServer 调用） ----

// StartCapture 进入 master 捕获模式：新建块级 ReadContext 并开始记录状态冷读。
// 返回新建的 ReadContext 指针（StopCapture 时取回填充后的同一对象）。
func (h *Handler) StartCapture() *readctx.ReadContext {
	rc := readctx.NewReadContext()
	h.mu.Lock()
	h.activeReadCtx = rc
	h.capture = true
	h.mu.Unlock()
	return rc
}

// StopCapture 结束 master 捕获模式，返回该块的 ReadContext 并清空激活态（恢复纯转发）。
func (h *Handler) StopCapture() *readctx.ReadContext {
	h.mu.Lock()
	rc := h.activeReadCtx
	h.activeReadCtx = nil
	h.capture = false
	h.mu.Unlock()
	return rc
}

// AttachReadContext 进入 slave 服务模式：后续状态请求从 rc 取值应答（不转发分片）。
func (h *Handler) AttachReadContext(rc *readctx.ReadContext) {
	h.mu.Lock()
	h.activeReadCtx = rc
	h.capture = false
	h.mu.Unlock()
}

// DetachReadContext 结束 slave 服务模式，清空激活态（恢复纯转发分片）。
func (h *Handler) DetachReadContext() {
	h.mu.Lock()
	h.activeReadCtx = nil
	h.capture = false
	h.mu.Unlock()
}

// snapshot 取当前激活态的快照（activeReadCtx, capture），供各 RPC 在锁外判断分支。
func (h *Handler) snapshot() (*readctx.ReadContext, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.activeReadCtx, h.capture
}

// ---- 状态读取 RPC（enclave → host） ----

func (h *Handler) GetAccount(ctx context.Context, req *common.GetAccountRequest) (*common.GetAccountResponse, error) {
	h.printRequest(ctx, "GetAccount", fmt.Sprintf("%+v", req))
	addr := req.GetAddrHex()

	rc, capture := h.snapshot()
	// slave 服务模式：直接从 ReadContext 应答，不转发分片
	if rc != nil && !capture {
		a, ok := rc.ServeAccount(addr)
		if !ok {
			// 缺失 key：返回空账户（设计 §5.7：可能导致 hash 分歧，该 slave 不计票）
			return &common.GetAccountResponse{Account: &common.Account{}}, nil
		}
		return &common.GetAccountResponse{Account: accountDataToProto(a)}, nil
	}

	// master / 纯转发：转发到源分片
	resp, err := request_chain.GetAccount(addr)
	if err != nil {
		h.log.Errorf("GetAccount from chain failed, %s", err.Error())
		return nil, err
	}
	// master 捕获：记录初始冷读值
	if rc != nil && capture && resp != nil {
		rc.PutAccount(addr, protoToAccountData(resp))
	}

	account := &common.Account{
		RootHash:  resp.GetRootHash(),
		Balance:   resp.GetBalance(),
		Nonce:     resp.GetNonce(),
		CodeHash:  resp.GetCodeHash(),
	}
	return &common.GetAccountResponse{Account: account}, nil
}

func (h *Handler) GetState(ctx context.Context, req *common.GetStateRequest) (*common.GetStateResponse, error) {
	h.printRequest(ctx, "GetState", fmt.Sprintf("%+v", req))
	addr := req.GetAddrHex()
	key := req.GetKeyHex()

	rc, capture := h.snapshot()
	// slave 服务模式
	if rc != nil && !capture {
		v, ok := rc.ServeState(addr, key)
		if !ok {
			return &common.GetStateResponse{StateHex: ""}, nil
		}
		return &common.GetStateResponse{StateHex: v}, nil
	}

	// master / 纯转发
	state, err := request_chain.GetState(addr, key)
	if err != nil {
		h.log.Errorf("GetState from chain failed, %s", err.Error())
		return nil, err
	}
	if rc != nil && capture {
		rc.PutState(addr, key, state)
	}
	return &common.GetStateResponse{StateHex: state}, nil
}

func (h *Handler) GetCode(ctx context.Context, req *common.GetCodeRequest) (*common.GetCodeResponse, error) {
	h.printRequest(ctx, "GetCode", fmt.Sprintf("%+v", req))
	addr := req.GetAddrHex()

	rc, capture := h.snapshot()
	// slave 服务模式
	if rc != nil && !capture {
		code, ok := rc.ServeCode(addr)
		if !ok {
			return &common.GetCodeResponse{Code: nil}, nil
		}
		return &common.GetCodeResponse{Code: code}, nil
	}

	// master / 纯转发
	code, err := request_chain.GetCode(addr)
	if err != nil {
		h.log.Errorf("GetCode from chain failed, %s", err.Error())
		return nil, err
	}
	if rc != nil && capture {
		rc.PutCode(addr, code)
	}
	return &common.GetCodeResponse{Code: code}, nil
}

// ---- AccountData ↔ proto Account 转换 ----

// protoToAccountData 把 request_chain 返回的分片 Account（pb-to-chain）转为 ReadContext 的 AccountData。
func protoToAccountData(a *chaincommon.Account) readctx.AccountData {
	if a == nil {
		return readctx.AccountData{}
	}
	return readctx.AccountData{
		Nonce:    a.GetNonce(),
		Balance:  a.GetBalance(),
		RootHash: a.GetRootHash(),
		CodeHash: a.GetCodeHash(),
	}
}

func accountDataToProto(a readctx.AccountData) *common.Account {
	return &common.Account{
		Nonce:    a.Nonce,
		Balance:  a.Balance,
		RootHash: a.RootHash,
		CodeHash: a.CodeHash,
	}
}
