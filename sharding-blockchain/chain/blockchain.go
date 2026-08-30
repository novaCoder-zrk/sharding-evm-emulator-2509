// Here the blockchain structrue is defined
// each node in this system will maintain a blockchain object.

package chain

import (
	"blockEmulator/core"
	"blockEmulator/params"
	"blockEmulator/storage"
	"blockEmulator/tee_attestation"
	"blockEmulator/utils"
	"blockEmulator/statedb"
	"bytes"
	"errors"
	"fmt"
	"log"
	// gethLog "github.com/ethereum/go-ethereum/log"
	"math/big"
	"sync"
	"time"

	"github.com/holiman/uint256"

	//"github.com/bits-and-blooms/bitset"
	"github.com/ethereum/go-ethereum/tests"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	gethCore "github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/ethdb"
	gethParams "github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/ethereum/go-ethereum/core/tracing"
)

type BlockChain struct {
	db           ethdb.Database      // the leveldb database to store in the disk, for status trie
	//triedb       *trie.Database      // the trie database which helps to store the status trie
	ChainConfig  *params.ChainConfig // the chain configuration, which can help to identify the chain
	CurrentBlock *core.Block         // the top block in this blockchain
	Storage      *storage.Storage    // Storage is the bolt-db to store the blocks
	Txpool       *core.TxPool        // the transaction pool
	PartitionMap map[string]uint64   // the partition map which is defined by some algorithm can help account parition
	pmlock       sync.RWMutex
	Statedb  	*state.StateDB // statedb is used to maintain the account states
	EVM 		*vm.EVM        // evm 用来执行智能合约
	Env 		*core.StEnv    // evm 执行智能合约需要的环境变量
}

var GlobalChain *BlockChain

// Get the transaction root, this root can be used to check the transactions
func GetTxTreeRoot(txs []*core.Transaction) []byte {

	rawTxs := make(types.Transactions, 0)
	for _, tx := range txs {
		if tx.RawTx == nil {
			// RWSetTx 伪交易（PutRWTx 注入，仅携带读写集）没有原始 geth 交易，
			// 不参与普通 TxRoot 计算；其身份由 TxHash 索引进入 OCC 流程。
			continue
		}
		rawTxs = append(rawTxs, tx.RawTx)
	}
	hash := types.DeriveSha(rawTxs, trie.NewStackTrie(nil))
	return hash.Bytes()
}

// GetCSCTxTreeRoot computes the Merkle root of cross-shard contract transactions
// (those marked SendTee=true, i.e., will be sent to TEE for execution)
func GetCSCTxTreeRoot(txs []*core.Transaction) []byte {
	csctxs := make(types.Transactions, 0)
	for _, tx := range txs {
		if tx.SendTee {
			csctxs = append(csctxs, tx.RawTx)
		}
	}
	if len(csctxs) == 0 {
		return types.EmptyRootHash.Bytes()
	}
	hash := types.DeriveSha(csctxs, trie.NewStackTrie(nil))
	return hash.Bytes()
}

// // Get bloom filter
func GetBloomFilter(receipts types.Receipts) types.Bloom {
	return types.MergeBloom(receipts)
}

// Write Partition Map
func (bc *BlockChain) Update_PartitionMap(key string, val uint64) {
	bc.pmlock.Lock()
	defer bc.pmlock.Unlock()
	bc.PartitionMap[key] = val
}

// Get parition (if not exist, return default)
func (bc *BlockChain) Get_PartitionMap(key string) uint64 {
	bc.pmlock.RLock()
	defer bc.pmlock.RUnlock()
	if _, ok := bc.PartitionMap[key]; !ok {
		return uint64(utils.Addr2Shard(key))
	}
	return bc.PartitionMap[key]
}

// Send a transaction to the pool (need to decide which pool should be sended)
func (bc *BlockChain) SendTx2Pool(txs []*core.Transaction) {
	bc.Txpool.AddTxs2Pool(txs)
}

// generate (mine) a block, this function return a block
func (bc *BlockChain) GenerateBlock(miner int32) *core.Block {
	
	var txs []*core.Transaction
	// pack the transactions from the txpool

	txs = bc.Txpool.PackTxs(bc.ChainConfig.BlockSize)
	

	bh := &core.BlockHeader{
		ParentBlockHash: bc.CurrentBlock.Hash,
		Number:          bc.CurrentBlock.Header.Number + 1,
		Time:            time.Now(),
	}
	fmt.Println("Generating a new block, height = ", bh.Number, " with ", len(txs), " txs")
	// handle transactions to build root
	//rt := bc.GetUpdateStatusTrie(txs)
	execRs, err := bc.ApplyTransaction(txs, bh.Number)
	if err != nil {
		log.Panic(err)
	}
	
	bh.StateRoot = execRs.StateRoot
	bh.TxRoot = GetTxTreeRoot(txs)
	bh.CSCTxRoot = GetCSCTxTreeRoot(txs)
	bh.Bloom = execRs.Bloom
	bh.Miner = miner
	b := core.NewBlock(bh, txs)

	b.Hash = b.Header.Hash()

	fmt.Println("Generated a new block, height = ", bh.Number, " with hash ", b.Hash, " tx root ", bh.TxRoot, " csctx root ", bh.CSCTxRoot, " state root ", bh.StateRoot, " bloom ", bh.Bloom)
	return b
}

// new a genisis block, this func will be invoked only once for a blockchain object
func (bc *BlockChain) NewGenisisBlock() *core.Block {
	body := make([]*core.Transaction, 0)
	receipts    := make(types.Receipts, 0)
	bh := &core.BlockHeader{
		Number: 0,
	}
	// build an block
	fmt.Println("Generating the genisis block")
	bh.StateRoot = bc.Statedb.IntermediateRoot(false)
	fmt.Println("genesis state root", bh.StateRoot.Hex())
	bh.TxRoot = GetTxTreeRoot(body)
	bh.CSCTxRoot = GetCSCTxTreeRoot(body)
	bh.Bloom =  GetBloomFilter(receipts)
	b := core.NewBlock(bh, body)
	b.Hash = b.Header.Hash()
	fmt.Println("Generated the genisis block, height = ", bh.Number, " with hash ", b.Hash, " tx root ", bh.TxRoot, " csctx root ", bh.CSCTxRoot, " state root ", bh.StateRoot, " bloom ", bh.Bloom)
	return b
}

// add the genisis block in a blockchain
func (bc *BlockChain) AddGenisisBlock(gb *core.Block) {
	bc.Storage.AddBlock(gb)
	newestHash, err := bc.Storage.GetNewestBlockHash()
	if err != nil {
		log.Panic()
	}
	curb, err := bc.Storage.GetBlock(newestHash)
	if err != nil {
		log.Panic()
	}
	bc.CurrentBlock = curb
}

// 这里在区块PBFT阶段会被调用，收到一个区块
// add a block
func (bc *BlockChain) AddBlock(b *core.Block) {
	if b.Header.Number != bc.CurrentBlock.Header.Number+1 {
		fmt.Println("the block height is not correct")
		return
	}

	if !bytes.Equal(b.Header.ParentBlockHash, bc.CurrentBlock.Hash) {
		fmt.Println("err parent block hash")
		return
	}

	bc.CurrentBlock = b
	bc.Storage.AddBlock(b)
}

// new a blockchain.
// the ChainConfig is pre-defined to identify the blockchain; the db is the status trie database in disk
func NewBlockChain(cc *params.ChainConfig) (*BlockChain, error) {
	chainDBfp := params.DatabaseWrite_path + fmt.Sprintf("chainDB/S%d_N%d", cc.ShardID, cc.NodeID)

	vmConfig := vm.Config{}
	// Construct the chainconfig
	var ethConfig *gethParams.ChainConfig
	// 固定采用上海分支
	if cConf, extraEips, err := tests.GetChainConfig("Shanghai"); err != nil {
		return nil, fmt.Errorf("failed constructing chain configuration: %v", err)
	} else {
		ethConfig = cConf
		vmConfig.ExtraEips = extraEips
	}

	alloc, err := core.PreDataLoader(params.AllocFilePath) // 加载 env 和 alloc

	if err != nil {
		fmt.Println("failed loading pre data")
		fmt.Printf("%v\n", err)
		return nil, fmt.Errorf("failed loading pre data: %v", err)
	}

	// statedb := statedb.MakeLevelDBPreState(*alloc) 
	statedb := statedb.MakePreState(rawdb.NewMemoryDatabase(), *alloc)
	
	env := &core.StEnv{
		Coinbase:         common.HexToAddress("0x0000000000000000000000000000000000000000"),
		Difficulty:       big.NewInt(1),
		Random:           big.NewInt(1),
		ParentDifficulty: big.NewInt(1),
		ParentBaseFee:    big.NewInt(1),
		ParentGasUsed:    0,
		ParentGasLimit:   10000000,
		GasLimit:         1111111111111111111,
		Number:           0,
		Timestamp:        0x5f5e111,
		BaseFee:          big.NewInt(1),
	}

	evm := core.BuildEvm(*env, statedb, ethConfig, vmConfig, params.ShardNum)

	// TEE 远程认证：配置了 params.AttestationContractBin 时，在创世状态上
	// 确定性部署 AutomataDcapV3Attestation 合约（所有节点执行相同部署，
	// 合约地址 = crypto.CreateAddress(固定 deployer, 0)，全网一致）；
	// 未配置则 no-op，注册流程保持 "sim-attest-" 占位校验（原行为）。
	if addr, ok, err := tee_attestation.MaybeDeployAttestationContract(statedb, env, ethConfig, vmConfig, params.ShardNum); err != nil {
		return nil, fmt.Errorf("deploy attestation contract: %v", err)
	} else if ok {
		fmt.Printf("[Demo] Automata DCAP v3 attestation contract deployed at %s\n", addr.Hex())
	}

	bc := &BlockChain{
		ChainConfig:  cc,
		Txpool:       core.NewTxPool(),
		Storage:      storage.NewStorage(chainDBfp, cc),
		PartitionMap: make(map[string]uint64),
		Env:          env,
		EVM:          evm,
		Statedb:      statedb,
	}
	curHash, err := bc.Storage.GetNewestBlockHash()
	if err != nil {
		fmt.Println("There is no existed blockchain in the database. ")
		// if the Storage bolt database cannot find the newest blockhash,
		// it means the blockchain should be built in height = 0
		if err.Error() == "cannot find the newest block hash" {
			genisisBlock := bc.NewGenisisBlock()
			bc.AddGenisisBlock(genisisBlock)
			fmt.Println("New genisis block")
			return bc, nil
		}
		log.Panic()
	}

	// there is a blockchain in the storage
	fmt.Println("Existing blockchain found")
	curb, err := bc.Storage.GetBlock(curHash)
	if err != nil {
		log.Panic()
	}

	bc.CurrentBlock = curb
	// check the existence of the trie database
	fmt.Println("Generated a new blockchain successfully")
	return bc, nil
}

// check a block is valid or not in this blockchain config
func (bc *BlockChain) IsValidBlock(b *core.Block) error {
	if string(b.Header.ParentBlockHash) != string(bc.CurrentBlock.Hash) {
		fmt.Println("the parentblock hash is not equal to the current block hash")
		return errors.New("the parentblock hash is not equal to the current block hash")
	} else if string(GetTxTreeRoot(b.Body)) != string(b.Header.TxRoot) {
		fmt.Println("the transaction root is wrong")
		return errors.New("the transaction root is wrong")
	} 
	// else if string(GetCSCTxTreeRoot(b.Body)) != string(b.Header.CSCTxRoot) {
	// 	fmt.Println("the CSCTx root is wrong")
	// 	return errors.New("the CSCTx root is wrong")
	// }
	return nil
}

// close a blockChain, close the database inferfaces
func (bc *BlockChain) CloseBlockChain() {
	bc.Storage.DataBase.Close()
	// bc.triedb.CommitPreimages()
	bc.db.Close()
}

// print the details of a blockchain
func (bc *BlockChain) PrintBlockChain() string {
	vals := []interface{}{
		bc.CurrentBlock.Header.Number,
		bc.CurrentBlock.Hash,
		bc.CurrentBlock.Header.StateRoot,
		bc.CurrentBlock.Header.CSCTxRoot,
		bc.CurrentBlock.Header.Time,
		// bc.triedb,
		// len(bc.Txpool.RelayPool[1]),
	}
	res := fmt.Sprintf("%v\n", vals)
	fmt.Println(res)
	return res
}


func (bc *BlockChain) ApplyTransaction(txs []*core.Transaction, height uint64) (*core.ExecutionResult, error) {

	var (
		txIndex     = 0
		gaspool     = new(gethCore.GasPool)
		blockHash   = common.Hash{0x13, 0x37}
		gasUsed     = uint64(0)
		receipts    = make(types.Receipts, 0)
		signer      = new(types.Signer)
	)
	gaspool.AddGas(bc.Env.GasLimit)

	for i, t := range txs {
		// RWSetTx 不走 EVM 执行：其 RawTx 为 nil（PutRWTx 只挂 RWSetTx），先取
		// tx := t.RawTx 再 tx.Hash() 会 nil 解引用 panic。它也不在此推进 lock-then-commit
		// 协议标志——状态机只由 HandleinCommit 主节点路径负责，否则主节点会在
		// propose(ApplyTransaction) 与 commit(HandleinCommit) 双重推进。
		if t.RWSetTx != nil {
			continue
		}
		tx := t.RawTx
		txIndex++
		fmt.Println("applying tx ", i, " hash ", tx.Hash(), " from ", tx.From(), " to ", tx.To())
		var(
			senderIn = false 
			receiverIn = false
		)
		if (bc.Get_PartitionMap(tx.From().Hex()) == bc.ChainConfig.ShardID){
			senderIn = true
		}
		if (tx.To() != nil) && (bc.Get_PartitionMap(tx.To().Hex()) == bc.ChainConfig.ShardID){
			receiverIn = true
		}
		// 这里标识了交易是在哪里被执行的
		// to=nil 的合约部署交易没有接收方地址，GetCode 会 nil 解引用；
		// 部署交易走下方 ApplyMessage 的 create 路径（msg.To == nil）。
		isDeploy := tx.To() == nil
		code := []byte(nil)
		if !isDeploy {
			code = bc.Statedb.GetCode(*tx.To())
		}


		if senderIn {
			// 顶层跨分片合约调用检测：发送方与接收方（合约）不在同一分片时不本地执行，
			// 标记 SendTee 交由共识提交阶段统一转发 tee-host/enclave 执行。
			// （opCall 的 ErrCrossShardCall 只覆盖合约内部的 CALL 跨分片；
			//   用户账户直接跨分片调用合约走的是这里。）
			if !isDeploy && len(code) > 0 &&
				bc.Get_PartitionMap(tx.From().Hex()) != bc.Get_PartitionMap(tx.To().Hex()) {
				t.SendTee = true
				fmt.Printf("[Demo] Detected cross shard transaction: tx=%s from=%s(shard %d) -> to=%s(shard %d), source_shard=%d\n",
					tx.Hash().Hex(), tx.From().Hex(), bc.Get_PartitionMap(tx.From().Hex()),
					tx.To().Hex(), bc.Get_PartitionMap(tx.To().Hex()), bc.ChainConfig.ShardID)
				continue
			}
			if len(code) <= 0 && !isDeploy {
				// Convert *big.Int to *uint256.Int
				value, overflow := uint256.FromBig(tx.Value())
				if overflow {
					fmt.Println("rejected tx", "index", i, "hash", tx.Hash(), "from", tx.From(), "error", "value overflow")
					// rejectedTxs = append(rejectedTxs, &core.RejectedTx{i, "value overflow"})
					continue
				}
				bc.Statedb.SubBalance(*tx.From(), value, tracing.BalanceChangeTransfer)
				fmt.Println("SubBalance tx", "index", i, "hash", tx.Hash(), "from", tx.From(), "value", value)
			}else {
				// smart contract execution
				one := new(big.Int)
				one.SetInt64(1)
				msg, err := gethCore.TransactionToMessage(tx, *signer, one, senderIn, receiverIn)
				bc.Statedb.SetTxContext(tx.Hash(), txIndex)
				var (
					snapshot = bc.Statedb.Snapshot()
					prevGas  = gaspool.Gas()
				)
				// 如果是跨合约调用，并且且调用方和被调用方不在同一个分片，则拒绝执行
				msgResult, err := gethCore.ApplyMessage(bc.EVM, msg, gaspool)
				// fmt.Printf("ApplyTransaction: height %d, tx %d, gasUsed %d, gasLimit %d, gasPrice %d\n", height, i, msgResult.UsedGas, tx.Gas(), tx.GasPrice().Uint64())
				if msgResult.Err == vm.ErrCrossShardCall ||  err != nil {
					if msgResult.Err == vm.ErrCrossShardCall {
						// modify the transaction type and send it to the TEE for execution
						t.SendTee = true // 将这个交易标记为 需要发送到TEE执行
						fmt.Printf("[Demo] Detected cross shard transaction: tx=%s from=%s(shard %d) -> to=%s(shard %d), source_shard=%d\n",
							tx.Hash().Hex(), tx.From().Hex(), bc.Get_PartitionMap(tx.From().Hex()),
							tx.To().Hex(), bc.Get_PartitionMap(tx.To().Hex()), bc.ChainConfig.ShardID)
					}
					bc.Statedb.RevertToSnapshot(snapshot)
					fmt.Println("rejected tx", "index", i, "hash", tx.Hash(), "from", msg.From, "error", err)
					// rejectedTxs = append(rejectedTxs, &core.RejectedTx{i, err.Error()})
					gaspool.SetGas(prevGas)
					continue
				}
				gasUsed += msgResult.UsedGas
				// Receipt:
				{
					var root []byte
					root = bc.Statedb.IntermediateRoot(true).Bytes()

					// Create a new receipt for the transaction, storing the intermediate root and
					// gas used by the tx.
					receipt := &types.Receipt{Type: tx.Type(), PostState: root, CumulativeGasUsed: gasUsed}
					if msgResult.Failed() {
						receipt.Status = types.ReceiptStatusFailed
					} else {
						receipt.Status = types.ReceiptStatusSuccessful
					}
					receipt.TxHash = tx.Hash()
					receipt.GasUsed = msgResult.UsedGas

					// If the transaction created a contract, store the creation address in the receipt.
					if msg.To == nil {
						receipt.ContractAddress = crypto.CreateAddress(bc.EVM.TxContext.Origin, tx.Nonce())
					}

					// Set the receipt logs and create the bloom filter.
					receipt.Logs = bc.Statedb.GetLogs(tx.Hash(), height, blockHash, height)
					receipt.Bloom = types.CreateBloom(receipt)

					// These three are non-consensus fields:
					//receipt.BlockHash
					//receipt.BlockNumber
					receipt.TransactionIndex = uint(txIndex)
					receipts = append(receipts, receipt)
				}
			}
		}

		if receiverIn {
			if len(code) <= 0 {   
			// Convert *big.Int to *uint256.Int
			value, overflow := uint256.FromBig(tx.Value())
			if overflow {
				fmt.Println("rejected tx", "index", i, "hash", tx.Hash(), "to", tx.To(), "error", "value overflow")
				// rejectedTxs = append(rejectedTxs, &core.RejectedTx{i, "value overflow"})
				continue
			}
			bc.Statedb.AddBalance(*tx.To(), value, tracing.BalanceChangeTransfer)
			fmt.Println("AddBalance tx", "index", i, "hash", tx.Hash(), "to", tx.To(), "value", value)
			}
		}
	}

	blockNumber := new(big.Int).SetUint64(height)
	root := bc.Statedb.IntermediateRoot(bc.EVM.ChainConfig().IsEIP158(blockNumber))

	// root, err := bc.Statedb.Commit(height, true, true)
	// if err != nil {
	// 	return nil, fmt.Errorf("could not commit state: %v", err)
	// }

	execRs := &core.ExecutionResult{
		StateRoot:   root,
		//	TxRoot:      types.DeriveSha(includedTxs, trie.NewStackTrie(nil)),
		ReceiptRoot: types.DeriveSha(receipts, trie.NewStackTrie(nil)),
		Bloom:       types.MergeBloom(receipts),
		Receipts:    receipts,
		// Rejected:    rejectedTxs,
	}
	return  execRs, nil
}


func (bc *BlockChain) LockState(txHash string, addr string, key string, value string, blockID string) bool {
	a := common.HexToAddress(addr)
	k := common.HexToHash(key)
	v := common.HexToHash(value)
	stateValue := bc.Statedb.GetState(a, k) // 读取当前状态
	if stateValue != v {
		// the state has been changed, lock failed
		fmt.Println("LockState failed for tx ", txHash, " addr ", addr, " key ", key, " expect ", value, " actual ", stateValue.Hex())
		return false
	}
	hash := common.HexToHash(txHash)
	if bc.Statedb.LockStateBlockAware(a, k, hash, blockID) {
		// the state has been locked by this tx before
		return true
	}
	return false
}

// LockStateForWrite 为写状态加锁，但不做值校验。
// WriteSet.Value 是"新写入值"，若走 bc.LockState 会因 current != newValue 误判失败；
// 读校验已由 ReadSet 覆盖（read-then-written 的 key 已在 ReadSet 校验过其读时值），
// 盲写无期望值可比，故写锁只需 acquire 锁本身。Statedb.LockState 对同 owner 幂等。
func (bc *BlockChain) LockStateForWrite(txHash string, addr string, key string, blockID string) bool {
	a := common.HexToAddress(addr)
	k := common.HexToHash(key)
	return bc.Statedb.LockStateBlockAware(a, k, common.HexToHash(txHash), blockID)
}

func (bc *BlockChain) UnLockState(txHash string, addr string, key string) {
	a := common.HexToAddress(addr)
	k := common.HexToHash(key)
	hash := common.HexToHash(txHash)
	bc.Statedb.UnlockState(a, k, hash)
}

func (bc *BlockChain) WriteState(addr string, key string, value string) {
	a := common.HexToAddress(addr)
	k := common.HexToHash(key)
	v := common.HexToHash(value)
	bc.Statedb.SetState(a, k, v)
}


func (bc *BlockChain) WriteAccount(addr string, nonce uint64, balance string) {
	a := common.HexToAddress(addr)

	bal := new(big.Int)
    bal, success := bal.SetString(balance, 10) // SetString parses the string balance into the uint256 format
    if !success {
        return 
    }
	uint256Bal := new(uint256.Int)
    uint256Bal.SetBytes(bal.Bytes())

	bc.Statedb.SetNonce(a, nonce, tracing.NonceChangeAuthorization)
	bc.Statedb.SetBalance(a, uint256Bal, tracing.BalanceChangeTransfer)
}

// WriteStateIfNewer 仅当 txIdx > 该 state 已落值 TxIdx 时才落值（lastApplied 跳过陈旧写）。
// 供 CommitRw 落 WriteSet：同块多写者按执行序覆盖，最终值=最后已提交写者。
func (bc *BlockChain) WriteStateIfNewer(addr string, key string, value string, txIdx int) bool {
	a := common.HexToAddress(addr)
	k := common.HexToHash(key)
	v := common.HexToHash(value)
	return bc.Statedb.WriteStateIfNewer(a, k, v, txIdx)
}

// WriteAccountIfNewer 同 WriteStateIfNewer，针对 account（balance/nonce）。
func (bc *BlockChain) WriteAccountIfNewer(addr string, nonce uint64, balance string, txIdx int, blockID string) bool {
	a := common.HexToAddress(addr)
	bal := new(big.Int)
	bal, success := bal.SetString(balance, 10)
	if !success {
		return false
	}
	uint256Bal := new(uint256.Int)
	uint256Bal.SetBytes(bal.Bytes())
	return bc.Statedb.WriteAccountIfNewer(a, nonce, uint256Bal, txIdx, blockID)
}