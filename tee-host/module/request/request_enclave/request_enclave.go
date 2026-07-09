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
