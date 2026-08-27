package request

// VsockBackend 经 vsock 连接 tee-host 的 enclave_server 读取状态（enclave 环境用）。
import (
	"context"
	"net"

	"github.com/mdlayher/vsock"
	"google.golang.org/grpc"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"tee-host/module/pb-enclave-host-go/api"
	rpc_common "tee-host/module/pb-enclave-host-go/common"
	pbproof "tee-host/module/pb-proof-go"
)

// VsockBackend 经 vsock 连接 tee-host 的 enclave_server。
// CID/Port 指向 host 侧 enclave_server（由 tee-enclave 配置注入）。
type VsockBackend struct {
	CID          uint32
	Port         uint32
	VerifyMerkle bool // true = 走 EnclaveProofRpc 并本地验证 Merkle proof（论文 §IV-B2）
}

// openProofClient 实现 verifiedReads。
func (b *VsockBackend) openProofClient() (pbproof.EnclaveProofRpcClient, func(), error) {
	conn, err := b.conn()
	if err != nil {
		return nil, nil, err
	}
	return pbproof.NewEnclaveProofRpcClient(conn), func() { conn.Close() }, nil
}

func (b *VsockBackend) conn() (*grpc.ClientConn, error) {
	return grpc.Dial("",
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return vsock.Dial(b.CID, b.Port, nil)
		}),
	)
}

func (b *VsockBackend) GetStateAccount(addr string) (*types.StateAccount, error) {
	if b.VerifyMerkle {
		return proofGetAccount(b, addr)
	}
	conn, err := b.conn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	resp, err := api.NewRpcClient(conn).GetAccount(context.Background(), &rpc_common.GetAccountRequest{AddrHex: addr})
	if err != nil {
		return nil, err
	}
	return accountFromResp(resp.GetAccount())
}

func (b *VsockBackend) GetState(addr, key string) (common.Hash, error) {
	if b.VerifyMerkle {
		return proofGetState(b, addr, key)
	}
	conn, err := b.conn()
	if err != nil {
		return common.Hash{}, err
	}
	defer conn.Close()

	resp, err := api.NewRpcClient(conn).GetState(context.Background(), &rpc_common.GetStateRequest{AddrHex: addr, KeyHex: key})
	if err != nil {
		return common.Hash{}, err
	}
	return common.HexToHash(resp.GetStateHex()), nil
}

func (b *VsockBackend) GetCode(addr string) ([]byte, error) {
	if b.VerifyMerkle {
		return proofGetCode(b, addr)
	}
	conn, err := b.conn()
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	resp, err := api.NewRpcClient(conn).GetCode(context.Background(), &rpc_common.GetCodeRequest{AddrHex: addr})
	if err != nil {
		return nil, err
	}
	return resp.GetCode(), nil
}
