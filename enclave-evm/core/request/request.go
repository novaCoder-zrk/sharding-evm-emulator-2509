package request

// enclave → tee-host(enclave_server) 的状态读取通道。
// 传输方式（tcp/vsock）由 tee-enclave 启动时按配置选择具体实现并经 SetBackend 注入，
// enclave-evm 本身不感知配置（避免 enclave-evm → tee-enclave 的循环依赖）。
import (
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rwset"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"

	rpc_common "tee-host/module/pb-enclave-host-go/common"
)

// StateBackend 抽象 enclave → host 的状态读取，由具体传输（tcp/vsock）实现。
type StateBackend interface {
	GetStateAccount(addr string) (*types.StateAccount, error)
	GetState(addr, key string) (common.Hash, error)
	GetCode(addr string) ([]byte, error)
}

var backend StateBackend

// SetBackend 由 tee-enclave 启动时调用，注入按配置选择的具体传输实现。
func SetBackend(b StateBackend) { backend = b }

// accountFromResp 把 host 返回的 Account 转成 geth 的 StateAccount。
// account 为 nil（账户不存在）时返回 (nil, nil)，交由调用方按“未找到”处理。
func accountFromResp(a *rpc_common.Account) (*types.StateAccount, error) {
	if a == nil {
		return nil, nil
	}
	bigBal, ok := new(big.Int).SetString(a.GetBalance(), 10)
	if !ok {
		return nil, fmt.Errorf("accountFromResp: invalid balance %q", a.GetBalance())
	}
	bal256 := new(uint256.Int)
	bal256.SetFromBig(bigBal)
	return &types.StateAccount{
		Nonce:    uint64(a.GetNonce()),
		Balance:  bal256,
		Root:     common.HexToHash(a.GetRootHash()),
		CodeHash: a.GetCodeHash(),
	}, nil
}

// 以下包级转发函数供 core/state 调用，与传输无关；
// 成功后统一把读集合记录到 rwset.GlobalRWset（由 PutTx 每笔交易前重置）。

func GetStateAccount(addr string) (*types.StateAccount, error) {
	if backend == nil {
		return nil, fmt.Errorf("request backend not initialized, call SetBackend at startup")
	}
	acct, err := backend.GetStateAccount(addr)
	if err != nil {
		return nil, err
	}
	if rwset.GlobalRWset != nil {
		rwset.GlobalRWset.AddAccountAddr(addr)
	}
	return acct, nil
}

func GetState(addr, key string) (common.Hash, error) {
	if backend == nil {
		return common.Hash{}, fmt.Errorf("request backend not initialized, call SetBackend at startup")
	}
	val, err := backend.GetState(addr, key)
	if err != nil {
		return common.Hash{}, err
	}
	if rwset.GlobalRWset != nil {
		rwset.GlobalRWset.AddReadState(addr, key, val.Hex())
	}
	return val, nil
}

// GetStateNoRecord 同 GetState 但不把读记入 rwset.ReadStore。
// 供 state_object.getState 在 dirtyStorage 命中时取 origin（journal 用）：该读实际
// 使用的是本块先前 tx 的写值（由依赖 Deps 处理），不应作为独立 remote 读记入 ReadSet，
// 否则链侧会用 origin 值去校验而误判失败。
func GetStateNoRecord(addr, key string) (common.Hash, error) {
	if backend == nil {
		return common.Hash{}, fmt.Errorf("request backend not initialized, call SetBackend at startup")
	}
	return backend.GetState(addr, key)
}

func GetCode(addr string) ([]byte, error) {
	if backend == nil {
		return nil, fmt.Errorf("request backend not initialized, call SetBackend at startup")
	}
	return backend.GetCode(addr)
}
