package request

// TcpBackend 经普通 TCP 连接 tee-host 的 enclave_server 读取状态（普通环境验证用）。
import (
	"context"

	"google.golang.org/grpc"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"tee-host/module/pb-enclave-host-go/api"
	rpc_common "tee-host/module/pb-enclave-host-go/common"
	pbproof "tee-host/module/pb-proof-go"
)

// TcpBackend 经 TCP 连接 tee-host 的 enclave_server。
// Addr 为 host 侧 enclave_server 地址，如 "127.0.0.1:5005"
// （注意是 tee-host 的 enclave.server_tcp_port，并非 enclave 自身的 50051）。
// VerifyMerkle=true 时改走 EnclaveProofRpc 并本地验证 Merkle proof（论文 §IV-B2）。
type TcpBackend struct {
	Addr         string
	VerifyMerkle bool
}

func (b *TcpBackend) conn() (*grpc.ClientConn, error) {
	return grpc.Dial(b.Addr, grpc.WithInsecure())
}

// openProofClient 实现 verifiedReads。
func (b *TcpBackend) openProofClient() (pbproof.EnclaveProofRpcClient, func(), error) {
	conn, err := b.conn()
	if err != nil {
		return nil, nil, err
	}
	return pbproof.NewEnclaveProofRpcClient(conn), func() { conn.Close() }, nil
}

func (b *TcpBackend) GetStateAccount(addr string) (*types.StateAccount, error) {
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

func (b *TcpBackend) GetState(addr, key string) (common.Hash, error) {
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

func (b *TcpBackend) GetCode(addr string) ([]byte, error) {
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
