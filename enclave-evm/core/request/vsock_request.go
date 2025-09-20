package request
import (
	"context"
	"fmt"
	"net"
	"github.com/mdlayher/vsock"
	"tee-host/module/pb-enclave-host-go/api"
	rpc_common "tee-host/module/pb-enclave-host-go/common" 
	"github.com/ethereum/go-ethereum/core/types"
	"google.golang.org/grpc"
	"github.com/holiman/uint256"
	"math/big"
	"github.com/ethereum/go-ethereum/core/rwset"

	"github.com/ethereum/go-ethereum/common"

)

func GetStateAccountVsock(addr string) (*types.StateAccount, error){

	const cid = 4
    const port = 5005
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


	request := &rpc_common.GetAccountRequest{
		AddrHex: addr,
	}

	resp, err := client.GetAccount(context.Background(), request)
	if err != nil {
		return nil, err
	}
	respAccount := resp.GetAccount()

	balStr := respAccount.GetBalance() // string
	bigBal, ok := new(big.Int).SetString(balStr, 10)
	if !ok {
		return nil, fmt.Errorf("SetString: error")
	}

	bal256 := new(uint256.Int)
	bal256.SetFromBig(bigBal)
	// common.HexToHash(respAccount.GetRootHash())
	stateAccount := &types.StateAccount{
			Nonce:    uint64(respAccount.GetNonce()),
			Balance:  bal256,
			Root:     common.HexToHash(respAccount.GetRootHash()),
			CodeHash: respAccount.GetCodeHash(),
	}

	// record the read account
	rwset.GlobalRWset.AddAccountAddr(addr)
	return stateAccount, nil
}



func GetStateVsock(addr string, key string) (common.Hash, error){

	const cid = 4
    const port = 5005
	conn, err := grpc.Dial(
		"", 
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return vsock.Dial(cid, port, nil)
		}),
	)
	if err != nil {
		return common.Hash{}, err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	request := &rpc_common.GetStateRequest{
		AddrHex: addr,
		KeyHex: key,
	}
	resp, err := client.GetState(context.Background(), request)
	if err != nil {
		return common.Hash{}, err
	}
	stateHex := resp.GetStateHex()
	state := common.HexToHash(stateHex)

	// record the read state
	rwset.GlobalRWset.AddReadState(addr, key, state.Hex())
	return state, nil
}

func GetCodeVsock(addr string) ([]byte, error){
	const cid = 4
    const port = 5005
	conn, err := grpc.Dial(
		"", 
		grpc.WithInsecure(),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return vsock.Dial(cid, port, nil)
		}),
	)
	if err != nil {
		return []byte{}, err
	}
	defer conn.Close()

	client := api.NewRpcClient(conn)

	request := &rpc_common.GetCodeRequest{
		AddrHex: addr,
	}
	resp, err := client.GetCode(context.Background(), request)
	if err != nil {
		return []byte{}, err
	}
	code := resp.GetCode()
	return code, nil
}