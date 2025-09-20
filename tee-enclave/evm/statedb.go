package evm

import (
	"fmt"

	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/tests"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/common"
	"math/big"

)

func MakePreState(db ethdb.Database) *state.StateDB {
	tdb := triedb.NewDatabase(db, &triedb.Config{Preimages: true})
	sdb := state.NewDatabase(tdb, nil)
	statedb, _ := state.New(types.EmptyRootHash, sdb)
	// Commit and re-open to start with a clean state.
	root, _ := statedb.Commit(0, false, false)
	statedb, _ = state.New(root, sdb)
	return statedb
}


func BuilEVM() (*vm.EVM, error){
	statedb := MakePreState(rawdb.NewMemoryDatabase())
	vmConfig := vm.Config{}
	var chainConfig *params.ChainConfig
	if cConf, extraEips, err := tests.GetChainConfig("Shanghai"); err != nil {
		return nil, fmt.Errorf("failed constructing chain configuration: %v", err)
	} else {
		chainConfig = cConf
		vmConfig.ExtraEips = extraEips
	}

	getHash := func(num uint64) common.Hash {
			return common.Hash{}
	}
	vmContext := vm.BlockContext{
		CanTransfer: core.CanTransfer,
		Transfer:    core.Transfer,
		Coinbase:    common.HexToAddress("0x0000000000000000000000000000000000000000"),
		BlockNumber: new(big.Int).SetUint64(0),
		Time:        0x5f5e111,
		Difficulty:  big.NewInt(1),
		GasLimit:    10000000,
		GetHash:     getHash,
	}

	evm := vm.NewEVM(vmContext, statedb, chainConfig, vmConfig)
	return evm, nil
	
}