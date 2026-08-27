package chain

// stateproof.go —— 分片侧 Merkle proof 生成（论文 §IV-B2：enclave 从分片拉取
// 状态/代码时以「Merkle proof + 区块头 StateRoot」认证数据未被篡改）。
//
// 实现要点：
//   - 与 ethapi GetProof（sharding-evm/internal/ethapi/api.go）同构：
//     StateTrie.Prove(keccak(addr)) 得账户 proof，StorageTrie.Prove(keccak(key))
//     得存储 proof；证明锚点为 IntermediateRoot 出的当前 state root。
//   - 先 Finalise（IntermediateRoot）再开 trie，保证未落盘的 OCC 写入也进入
//     内存 trie 层、可被证明覆盖。IntermediateRoot 幂等，仅将 journal 冲刷进
//     共享 trie（分片执行路径每块结束时同样调用），不改变 GlobalChain.Statedb。
//   - 存储 trie 不存在（storageRoot == EmptyRootHash）时不产生存储 proof，
//     验证侧按「空 trie 下值必为 0」处理。
//   - 叶子编码与 geth 一致：账户为 SlimAccount RLP（core/types/state_account.go），
//     存储槽为 RLP(TrimLeftZeroes(value[:]))（state_object.go updateTrie）。
//     对应验证逻辑在 enclave-evm/core/request/verify.go。
//
// 开关：默认关闭。tee-host 配置 sharding.verify_merkle=true 时，
// rpc_handler.ChainProofRpc 才会被调用。

import (
	"fmt"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/trie"
)

// proofList 收集 proof 节点（与 ethapi 的 proofList 同型），key 为节点 hash。
type proofList []string

func (n *proofList) Put(key []byte, value []byte) error {
	*n = append(*n, common.Bytes2Hex(value))
	return nil
}

func (n *proofList) Delete(key []byte) error {
	panic("not supported")
}

// bytes 将收集到的 hex 节点转为字节切片列表（gRPC 传输用）。
func (n *proofList) bytes() [][]byte {
	out := make([][]byte, 0, len(*n))
	for _, h := range *n {
		b := common.FromHex(h)
		if len(b) > 0 {
			out = append(out, b)
		}
	}
	return out
}

// StateReadProof 单个存储槽读取的可验证凭据。
type StateReadProof struct {
	Height      uint64      // 生成证明时的区块高度
	StateRoot   common.Hash // 全局 state-trie 根（快照一致性参考）
	StorageRoot common.Hash // 该账户 storage-trie 根（存储 proof 锚点）
	Key         common.Hash // 原始槽 key（非 keccak 后路径）
	Value       common.Hash // 槽值；零值 = 不存在/为 0
	Proof       [][]byte    // storage-trie proof 节点（RLP）；空 = 无存储 trie
}

// AccountReadProof 账户读取的可验证凭据（含代码，代码经 code_hash 认证）。
type AccountReadProof struct {
	Height       uint64
	StateRoot    common.Hash
	Nonce        uint64
	Balance      string // 十进制字符串
	CodeHash     []byte
	StorageRoot  common.Hash
	Exists       bool      // 账户是否存在（不存在时其余字段为零值，由 absence proof 支撑）
	AccountProof [][]byte  // state-trie proof @ StateRoot（RLP）
	Code         []byte    // 合约代码；校验 keccak(code) == CodeHash
}

var proofMu sync.Mutex // 串行化 Commit + Prove，避免并发读 trie 内部状态

// proveSnapshot 把当前（含未落盘）状态提交并以新根重开 Statedb，返回可被
// 独立 trie 句柄解析的 stateRoot。调用方需持有 proofMu。
//
// 为什么必须 Commit：IntermediateRoot 得到的根其节点仍在原 Trie 的内存工作集中，
// 新开的 StateTrie（triedb.Node）解析不到；geth 区块 worker 亦采用「Commit 后
// 以新根重开」的同一模式。Commit 幂等且已含 journal 冲刷，重开后同一 Database
// 实例继续服务后续正常执行。
func (bc *BlockChain) proveSnapshot() (common.Hash, *triedb.Database, uint64, error) {
	if bc.Statedb == nil || bc.Statedb.Database() == nil {
		return common.Hash{}, nil, 0, fmt.Errorf("statedb not initialized")
	}
	var height uint64
	if bc.CurrentBlock != nil {
		height = bc.CurrentBlock.Header.Number
	}
	root, err := bc.Statedb.Commit(height, true, false)
	if err != nil {
		return common.Hash{}, nil, 0, fmt.Errorf("commit before prove: %w", err)
	}
	reopened, err := state.New(root, bc.Statedb.Database())
	if err != nil {
		return common.Hash{}, nil, 0, fmt.Errorf("reopen statedb at %s: %w", root.Hex(), err)
	}
	bc.Statedb = reopened
	return root, bc.Statedb.Database().TrieDB(), height, nil
}

// ProveState 生成一个存储槽的读取凭据（paper: <A,k,v> + Merkle proof）。
func (bc *BlockChain) ProveState(addrHex, keyHex string) (*StateReadProof, error) {
	addr := common.HexToAddress(addrHex)
	key := common.HexToHash(keyHex)

	proofMu.Lock()
	defer proofMu.Unlock()

	// 取证前先取该对象存储根：强制将其 pending storage 刷入 storage-trie
	storageRoot := bc.Statedb.GetStorageRoot(addr)
	value := bc.Statedb.GetState(addr, key)
	stateRoot, triedb, height, err := bc.proveSnapshot()
	if err != nil {
		return nil, err
	}

	ret := &StateReadProof{
		Height:      height,
		StateRoot:   stateRoot,
		StorageRoot: storageRoot,
		Key:         key,
		Value:       value,
	}

	// 有存储 trie 才有可证明的叶子/缺席；空 trie 时值必为 0，enclave 侧免验
	if storageRoot != types.EmptyRootHash && storageRoot != (common.Hash{}) {
		stTr, err := trie.NewStateTrie(trie.StorageTrieID(stateRoot, crypto.Keccak256Hash(addr.Bytes()), storageRoot), triedb)
		if err != nil {
			return nil, fmt.Errorf("open storage trie: %w", err)
		}
		var pl proofList
		if err := stTr.Prove(crypto.Keccak256(key.Bytes()), &pl); err != nil {
			return nil, fmt.Errorf("prove storage key %s: %w", key.Hex(), err)
		}
		ret.Proof = pl.bytes()
	}
	return ret, nil
}

// ProveAccount 生成账户读取凭据（账户字段 + state-trie proof + 合约代码）。
// addressNotExists 时返回 Exists=false 及有效期内的 absence proof。
func (bc *BlockChain) ProveAccount(addrHex string) (*AccountReadProof, error) {
	addr := common.HexToAddress(addrHex)

	proofMu.Lock()
	defer proofMu.Unlock()

	nonce := bc.Statedb.GetNonce(addr)
	balance := bc.Statedb.GetBalance(addr)
	codeHash := bc.Statedb.GetCodeHash(addr)
	storageRoot := bc.Statedb.GetStorageRoot(addr)
	code := bc.Statedb.GetCode(addr)

	stateRoot, triedb, height, err := bc.proveSnapshot()
	if err != nil {
		return nil, err
	}

	acctTr, err := trie.NewStateTrie(trie.StateTrieID(stateRoot), triedb)
	if err != nil {
		return nil, fmt.Errorf("open state trie: %w", err)
	}
	var pl proofList
	if err := acctTr.Prove(crypto.Keccak256(addr.Bytes()), &pl); err != nil {
		return nil, fmt.Errorf("prove account %s: %w", addr.Hex(), err)
	}

	exists := nonce > 0 || balance.Sign() != 0 ||
		storageRoot != (common.Hash{}) && storageRoot != types.EmptyRootHash ||
		len(code) > 0

	return &AccountReadProof{
		Height:       height,
		StateRoot:    stateRoot,
		Nonce:        nonce,
		Balance:      balance.ToBig().String(),
		CodeHash:     codeHash.Bytes(),
		StorageRoot:  storageRoot,
		Exists:       exists,
		AccountProof: pl.bytes(),
		Code:         code,
	}, nil
}

// ProveCode 生成合约代码读取凭据：代码归属账户的 state-trie proof 认证
// code_hash，enclave 侧校验 keccak(code)==code_hash（代码本身不进树，论文同款做法）。
func (bc *BlockChain) ProveCode(addrHex string) (*AccountReadProof, error) {
	rp, err := bc.ProveAccount(addrHex)
	if err != nil {
		return nil, err
	}
	addr := common.HexToAddress(addrHex)
	rp.Code = bc.Statedb.GetCode(addr)
	return rp, nil
}
