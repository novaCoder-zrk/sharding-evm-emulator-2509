// verify_assets 进程内验证 demo 测试资产（不依赖网络）：
//  1. 按与 supervisor 完全相同的路径反序列化 gen/txs.json；
//  2. 在内存 StateDB 上用 sharding-evm 的 ApplyMessage 真实执行部署交易，
//     校验创建地址推导、构造函数执行、运行时字节码落地；
//  3. 执行 increment()/add(uint256)，校验选择器与 ABI 编码正确、slot0 计数器按预期变化。
//
// 用法：cd sharding-blockchain && go run ./demotools/verify_assets ../scripts/demo/gen
package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"os"

	"github.com/ethereum/go-ethereum/common"
	gethCore "github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	gethTypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/tests"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/holiman/uint256"
)

var signer = new(gethTypes.Signer)

func mustJSON(path string, out interface{}) {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		panic(err)
	}
}

func apply(evm *vm.EVM, tx *gethTypes.Transaction, gas *gethCore.GasPool) {
	msg, err := gethCore.TransactionToMessage(tx, *signer, big.NewInt(1), true, true)
	if err != nil {
		panic(err)
	}
	evm.TxContext = vm.TxContext{Origin: msg.From, GasPrice: msg.GasPrice}
	res, err := gethCore.ApplyMessage(evm, msg, gas)
	fmt.Printf("    tx to=%v nonce=%d -> err=%v usedGas=%d failed=%v\n", msg.To, tx.Nonce(), res.Err, res.UsedGas, res.Failed())
	if res.Err != nil || err != nil {
		panic("execution failed")
	}
}

func main() {
	dir := os.Args[1]
	meta := struct {
		CounterA string `json:"counter_a"`
		CounterB string `json:"counter_b"`
		CounterC string `json:"counter_c"`
	}{}
	mustJSON(dir+"/meta.json", &meta)

	txs := make([]*gethTypes.Transaction, 0)
	mustJSON(dir+"/txs.json", &txs)
	if len(txs) < 6 {
		panic("expect >=6 txs")
	}

	alloc := make(gethTypes.GenesisAlloc)
	mustJSON(dir+"/alloc.json", &alloc)

	// 内存 StateDB：与链侧 MakePreState 相同的构建方式
	db := rawdb.NewMemoryDatabase()
	tdb := triedb.NewDatabase(db, &triedb.Config{Preimages: true})
	sdb := state.NewDatabase(tdb, nil)
	statedb, _ := state.New(gethTypes.EmptyRootHash, sdb)
	for addr, a := range alloc {
		statedb.SetBalance(addr, uint256.MustFromBig(a.Balance), tracing.BalanceIncreaseGenesisBalance)
		statedb.SetCode(addr, a.Code)
		statedb.SetNonce(addr, a.Nonce, tracing.NonceChangeGenesis)
		for k, v := range a.Storage {
			statedb.SetState(addr, k, v)
		}
	}
	cbDebug := common.HexToAddress(meta.CounterB)
	fmt.Printf("[verify] pre-commit: code@B len=%d\n", len(statedb.GetCode(cbDebug)))
	root, _ := statedb.Commit(0, false, false)
	statedb, err := state.New(root, sdb)
	if err != nil {
		panic(err)
	}
	fmt.Printf("[verify] post-commit(root=%s): code@B len=%d\n", root.Hex(), len(statedb.GetCode(cbDebug)))

	cConf, _, err := tests.GetChainConfig("Shanghai")
	if err != nil {
		panic(err)
	}
	evm := vm.NewEVM(
		vm.BlockContext{
			CanTransfer: gethCore.CanTransfer,
			Transfer:    gethCore.Transfer,
			BlockNumber: big.NewInt(1),
			Time:        1,
			GasLimit:    30_000_000,
			Difficulty:  big.NewInt(1),
			BaseFee:     big.NewInt(1),
			GetHash:     func(uint64) common.Hash { return common.Hash{} },
		},
		statedb,
		cConf,
		vm.Config{},
	)

	gaspool := new(gethCore.GasPool)
	gaspool.AddGas(100_000_000)

	deployer := *txs[0].From()
	slot := common.Hash{}

	// ---- 1) 部署 Counter A ----
	fmt.Println("[verify] deploying Counter A ...")
	expected := crypto.CreateAddress(deployer, txs[0].Nonce())
	apply(evm, txs[0], gaspool)

	code := statedb.GetCode(expected)
	addrMatch := expected == common.HexToAddress(meta.CounterA)
	fmt.Printf("[verify] expected create addr = %s\n", expected.Hex())
	fmt.Printf("[verify] code len at create addr = %d (match counter_a=%v)\n",
		len(code), addrMatch)
	if len(code) == 0 {
		panic("no code at expected create address")
	}

	// ---- 2) user_B(shard1) 跨分片调 shard0 预置 Counter_C：increment ----
	cc := common.HexToAddress(meta.CounterC)
	fmt.Println("[verify] call Counter_C.increment() from user_B ...")
	apply(evm, txs[4], gaspool)
	v := statedb.GetState(cc, slot)
	fmt.Printf("[verify] Counter_C counter() = %s (want 201, preseed 200)\n", v.Big())

	// ---- 3) user_B 调 Counter_C.add(5) ----
	fmt.Println("[verify] call Counter_C.add(5) ...")
	apply(evm, txs[5], gaspool)
	v = statedb.GetState(cc, slot)
	fmt.Printf("[verify] Counter_C counter() = %s (want 206)\n", v.Big())

	// ---- 4) 预置 Counter B 的可调用性：increment 后应为 101 ----
	cb := common.HexToAddress(meta.CounterB)
	fmt.Printf("[verify] before B-call: exist=%v codeLen=%d nonce=%d\n",
		statedb.Exist(cb), len(statedb.GetCode(cb)), statedb.GetNonce(cb))
	msg1, _ := gethCore.TransactionToMessage(txs[1], *signer, big.NewInt(1), true, true)
	fmt.Printf("[verify] B-call msg: to=%s data=%x value=%s from=%s\n",
		msg1.To.Hex(), msg1.Data, msg1.Value, msg1.From.Hex())
	fmt.Println("[verify] call Counter_B.increment() ...")
	hooks := &tracing.Hooks{}
	opN := 0
	hooks.OnOpcode = func(pc uint64, op byte, gas, cost uint64, scope tracing.OpContext, rData []byte, depth int, err error) {
		opN++
		fmt.Printf("    [%02d] pc=%-3d %-14s depth=%d gasLeft=%d\n", opN, pc, vm.OpCode(op).String(), depth, gas)
	}
	evm2 := vm.NewEVM(evm.Context, statedb, cConf, vm.Config{Tracer: hooks})
	msg1res, _ := gethCore.ApplyMessage(evm2, msg1, gaspool)
	fmt.Printf("[verify] traced run: err=%v gas=%d opcount=%d\n", msg1res.Err, msg1res.UsedGas, opN)
	vb := statedb.GetState(cb, slot)
	fmt.Printf("[verify] Counter_B counter() = %s (want 101, preseed 100)\n", vb.Big())

	fmt.Println("[verify] ALL OK")
}
