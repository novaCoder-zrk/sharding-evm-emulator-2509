package statedb

import (
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/ethdb/leveldb"
	"github.com/ethereum/go-ethereum/triedb"

	// "github.com/ethereum/go-ethereum/common"

	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/holiman/uint256"
)

type internalOpenOptions struct {
	Directory        string
	AncientsDirectory string
	EraDirectory      string
	MetricsNamespace  string
	ReadOnly          bool
}

func openKeyValueDatabase(o internalOpenOptions) (ethdb.KeyValueStore, error) {
	return leveldb.New(o.Directory, 128, 512, "", o.ReadOnly)
}


func openDatabase(o internalOpenOptions) (ethdb.Database, error) {
	kvdb, err := openKeyValueDatabase(o)
	if err != nil {
		return nil, err
	}
	opts := rawdb.OpenOptions{
		Ancient:          o.AncientsDirectory,
		Era:              o.EraDirectory,
		MetricsNamespace: o.MetricsNamespace,
		ReadOnly:         o.ReadOnly,
	}
	frdb, err := rawdb.Open(kvdb, opts)
	if err != nil {
		kvdb.Close()
		return nil, err
	}
	return frdb, nil
}

func MakeLevelDBPreState(accounts types.GenesisAlloc) *state.StateDB{
	options := internalOpenOptions{
		Directory:         "/data/chaindb",
		AncientsDirectory: "",  // 如果你没有 ancient 数据可以留空
		EraDirectory:      "",  // 可选
		MetricsNamespace:  "chaindb",
		ReadOnly:          false,
	}
	db, _ := openDatabase(options)
	tdb := triedb.NewDatabase(db, &triedb.Config{Preimages: true})
	sdb := state.NewDatabase(tdb, nil)
	statedb, _ := state.New(types.EmptyRootHash, sdb)
	for addr, a := range accounts {
		statedb.SetCode(addr, a.Code)
		statedb.SetNonce(addr, a.Nonce, tracing.NonceChangeGenesis)
		statedb.SetBalance(addr, uint256.MustFromBig(a.Balance), tracing.BalanceIncreaseGenesisBalance)
		for k, v := range a.Storage {
			statedb.SetState(addr, k, v)
		}
	}
	// Commit and re-open to start with a clean state.
	root, _ := statedb.Commit(0, false, false)
	statedb, _ = state.New(root, sdb)
	
	addressStr := "0x7810ac40B03384290f988bBd20158c192B45757C"
	// 使用 HexToAddress 函数将地址字符串转换为 common.Address 类型
	address := common.HexToAddress(addressStr)
	code := statedb.GetCode(address)
	fmt.Println("Code at address:",addressStr , " : " , common.Bytes2Hex(code))
	return statedb
}


func MakePreState(db ethdb.Database, accounts types.GenesisAlloc) *state.StateDB {
	tdb := triedb.NewDatabase(db, &triedb.Config{Preimages: true})
	sdb := state.NewDatabase(tdb, nil)
	statedb, _ := state.New(types.EmptyRootHash, sdb)
	for addr, a := range accounts {
		statedb.SetCode(addr, a.Code)
		statedb.SetNonce(addr, a.Nonce, tracing.NonceChangeGenesis)
		statedb.SetBalance(addr, uint256.MustFromBig(a.Balance), tracing.BalanceIncreaseGenesisBalance)
		for k, v := range a.Storage {
			statedb.SetState(addr, k, v)
		}
	}
	// Commit and re-open to start with a clean state.
	root, _ := statedb.Commit(0, false, false)
	statedb, _ = state.New(root, sdb)

	// addressStr := "0x9db72644998e3e4060fa07d49fceb34f7c2578b4"
	// // 使用 HexToAddress 函数将地址字符串转换为 common.Address 类型
	// address := common.HexToAddress(addressStr)
	// code := statedb.GetCode(address)
	// fmt.Println("Code at address:",addressStr , " : " , common.Bytes2Hex(code))

	// addressStr = "0xddaad340b0f1ef65169ae5e41a8b10776a75482d"
	// // 使用 HexToAddress 函数将地址字符串转换为 common.Address 类型
	// address = common.HexToAddress(addressStr)
	// code = statedb.GetCode(address)
	// fmt.Println("Code at address:",addressStr , " : " , common.Bytes2Hex(code))
	return statedb
}
