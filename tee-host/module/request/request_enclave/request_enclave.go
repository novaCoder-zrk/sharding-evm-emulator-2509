package requst_enclave

// send Tx to enclave (supports both vsock and TCP, switchable via config)
import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/mdlayher/vsock"
	"tee-host/module/conf"
	"tee-host/module/pb-to-enclave-go/api"
	"tee-host/module/pb-to-enclave-go/common"
	"google.golang.org/grpc"
)

// PutTX is the unified entry point: sends tx to enclave and returns RWSetTx bytes.
// 传输方式（tcp/vsock）与地址/端口由 tee-host 配置文件 config.yml 的 enclave 段决定。
func PutTX(txData []byte) ([]byte, error) {
	ec := conf.Config.EnclaveConfig
	switch ec.Mode {
	case "vsock":
		return putTXVsock(txData, ec.VsockCID, ec.VsockPort)
	case "tcp", "":
		return putTXTcp(txData, ec.TcpHost, ec.TcpPort)
	default:
		return nil, fmt.Errorf("unknown enclave transport mode: %s", ec.Mode)
	}
}

// putTXVsock sends tx to enclave via vsock (for enclave environment / Nitro Enclave)
func putTXVsock(txData []byte, cid uint32, port uint32) ([]byte, error) {
	conn, err := grpc.Dial(
		"",
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return vsock.Dial(cid, port, nil)
		}),
	)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	request := &common.PutTxRequest{
		TxsRlp: txData,
	}

	resp, err := client.PutTx(context.Background(), request)
	if err != nil {
		return nil, err
	}

	if resp == nil || len(resp.RwTxBytes) == 0 {
		return nil, errors.New("empty response from enclave")
	}

	return resp.RwTxBytes, nil
}

// ExecBlock 整块执行入口：把块内所有 txs 一次性送 enclave，enclave 用一个持久
// StateDB 顺序执行，返回每笔 tx 的 RWSetTx 字节（含块内依赖 Deps）。
// 传输方式（tcp/vsock）与 PutTX 一致，由 config.yml 的 enclave 段决定。
func ExecBlock(txsRlp [][]byte) ([][]byte, error) {
	ec := conf.Config.EnclaveConfig
	switch ec.Mode {
	case "vsock":
		return execBlockVsock(txsRlp, ec.VsockCID, ec.VsockPort)
	case "tcp", "":
		return execBlockTcp(txsRlp, ec.TcpHost, ec.TcpPort)
	default:
		return nil, fmt.Errorf("unknown enclave transport mode: %s", ec.Mode)
	}
}

// ExecBlockOn 按指定 enclave 端点执行整块（供 enclave pool 的 master/slave 调用本节点 enclave）。
// 与 ExecBlock 的区别：显式传入端点（来自 enclave_pools 配置中本节点的 Enclave），
// 使 master/slave 各自连到自己的 tee-enclave。mode 取自 enclave_pools.mode。
func ExecBlockOn(mode string, ep *conf.PoolEnclave, txsRlp [][]byte) ([][]byte, error) {
	switch mode {
	case "vsock":
		return execBlockVsock(txsRlp, ep.VsockCID, ep.VsockPort)
	case "tcp", "":
		return execBlockTcp(txsRlp, ep.TcpHost, ep.TcpPort)
	default:
		return nil, fmt.Errorf("unknown enclave transport mode: %s", mode)
	}
}

func execBlockVsock(txsRlp [][]byte, cid uint32, port uint32) ([][]byte, error) {
	conn, err := grpc.Dial(
		"",
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return vsock.Dial(cid, port, nil)
		}),
	)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	resp, err := api.NewRpcClient(conn).ExecBlock(context.Background(), &common.ExecBlockRequest{TxsRlp: txsRlp})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("empty response from enclave")
	}
	return resp.RwTxBytes, nil
}

func execBlockTcp(txsRlp [][]byte, host, port string) ([][]byte, error) {
	conn, err := grpc.Dial(net.JoinHostPort(host, port), grpc.WithInsecure())
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	resp, err := api.NewRpcClient(conn).ExecBlock(context.Background(), &common.ExecBlockRequest{TxsRlp: txsRlp})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("empty response from enclave")
	}
	return resp.RwTxBytes, nil
}

// putTXTcp sends tx to enclave via TCP (for local development / normal environment without TEE)
func putTXTcp(txData []byte, host, port string) ([]byte, error) {
	address := net.JoinHostPort(host, port)

	conn, err := grpc.Dial(address, grpc.WithInsecure())
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	request := &common.PutTxRequest{
		TxsRlp: txData,
	}

	resp, err := client.PutTx(context.Background(), request)
	if err != nil {
		return nil, err
	}

	if resp == nil || len(resp.RwTxBytes) == 0 {
		return nil, errors.New("empty response from enclave")
	}

	return resp.RwTxBytes, nil
}
