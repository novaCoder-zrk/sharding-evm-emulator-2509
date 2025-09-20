package request


import (
	"context"
	"fmt"
	"tee-host/module/pb-enclave-host-go/api"
	rpc_common "tee-host/module/pb-enclave-host-go/common" 
	"github.com/ethereum/go-ethereum/core/types"
	"google.golang.org/grpc"
	"github.com/holiman/uint256"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
)


func GetStateAccountTcp(addr string) (*types.StateAccount, error){

	address := "localhost:50051" // connect with enclave server

	conn, err := grpc.Dial(address, grpc.WithInsecure())  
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

	return stateAccount, nil
}