package requst_enclave

// send Tx to enclave
import (
	"context"
	// "fmt"
	"net"
	"github.com/mdlayher/vsock"
	"tee-host/module/pb-to-enclave-go/api"
	"tee-host/module/pb-to-enclave-go/common" 
	"google.golang.org/grpc"
	// "github.com/holiman/uint256"
	// "math/big"

	// "tee-host/module/types"


)



func PutTXVsock(txData []byte) ([]byte, error){

	const cid = 4
    const port = 50051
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

	tx_bytes := resp.GetRwTxBytes()

	return tx_bytes, nil
}


