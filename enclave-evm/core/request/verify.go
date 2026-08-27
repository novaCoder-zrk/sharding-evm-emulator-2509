package request

// verify.go —— enclave 侧的 Merkle proof 验证（论文 §IV-B2）。
//
// master 拉取数据、guardian 复执时，都经由此处对 host 转发的
// 「值 + Merkle proof」做验证，确保分片状态未被篡改 / 未使用过期读取：
//   - 存储槽：trie.VerifyProof(storage_root, keccak(key)) → 叶子值与取回值比对；
//   - 账户：  trie.VerifyProof(state_root, keccak(addr)) → SlimAccount RLP 解码，
//             与响应中的 nonce/balance/code_hash/storage_root 全量比对；
//   - 代码：  keccak(code) == 已证 code_hash（代码本体不进树）。
//
// 编码与 geth 一致：账户为 SlimAccount（core/types/state_account.go），存储叶子为
// rlp(TrimLeftZeroes(value)) 且零值删除（state_object.go commitStorage）。对应生成端
// 在 sharding-blockchain/chain/stateproof.go。
//
// 开关：tee-enclave verify_merkle=false 时 backend 不请求证明、不调用本文件。

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"sync/atomic"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
)

// proofNodesAsDB 把 proof 节点数组转成 VerifyProof 需要的 KV 视图（key = node hash）。
type proofKV map[string][]byte

func (m proofKV) Get(key []byte) ([]byte, error) {
	if v, ok := m[string(key)]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("proof node %x missing", key)
}

func (m proofKV) Has(key []byte) (bool, error) {
	_, ok := m[string(key)]
	return ok, nil
}

var _ ethdb.KeyValueReader = (proofKV)(nil)

func proofDB(nodes [][]byte) (proofKV, error) {
	db := make(proofKV, len(nodes))
	for _, n := range nodes {
		if len(n) == 0 {
			continue
		}
		h := crypto.Keccak256(n)
		db[string(h)] = common.CopyBytes(n)
	}
	return db, nil
}

// ---- 校验计数（演示日志用：块执行结束后由 tee-enclave 打印汇总） ----

var (
	statVerifiedStates   atomic.Int64
	statVerifiedAccounts atomic.Int64
	statVerifiedCodes    atomic.Int64
)

// TakeVerifiedCounts 读走并清零计数。
func TakeVerifiedCounts() (states, accounts, codes int64) {
	return statVerifiedStates.Swap(0), statVerifiedAccounts.Swap(0), statVerifiedCodes.Swap(0)
}

// ---- 三类验证 ----

// errEmptyValueHash 占位空值 hash。
var emptyHash common.Hash

// isEmptyRoot 空账户在链上可能是全零根或 EmptyRootHash（EIP-158 语义差异），统一判定。
func isEmptyRoot(h common.Hash) bool {
	return h == types.EmptyRootHash || h == emptyHash
}

// VerifyStorageProof 校验一次存储槽读取（论文：<A,k,v> + Merkle proof）。
// storageRoot 为已证账户的存储根；无存储 trie（EmptyRoot/零根）时值必为零、无证明。
func VerifyStorageProof(storageRoot common.Hash, key, valueHex string, height uint64, proof [][]byte) error {
	expected := common.HexToHash(valueHex)
	root := storageRoot

	if isEmptyRoot(root) {
		if expected == emptyHash && len(proof) == 0 {
			return nil // 空 trie 下缺席是平凡可证的
		}
		return fmt.Errorf("storage proof rejected: empty trie but claimed nonzero value %s", valueHex)
	}
	db, err := proofDB(proof)
	if err != nil {
		return err
	}
	leaf, err := trie.VerifyProof(root, crypto.Keccak256(common.HexToHash(key).Bytes()), db)
	if err != nil {
		return fmt.Errorf("storage proof invalid: %w", err)
	}
	got := emptyHash
	if leaf != nil {
		var trimmed []byte
		if err := rlp.DecodeBytes(leaf, &trimmed); err != nil {
			return fmt.Errorf("storage leaf rlp: %w", err)
		}
		got = common.BytesToHash(trimmed) // 左补零还原 32 字节槽值
	}
	if got != expected {
		return fmt.Errorf("storage value mismatch: proved=%s claimed=%s (height=%d)", got.Hex(), expected.Hex(), height)
	}
	statVerifiedStates.Add(1)
	return nil
}

// AccountFacts 待校验账户的可比字段（来自 host 响应投影）。
type AccountFacts struct {
	Nonce       uint64
	Balance     *big.Int
	CodeHash    []byte
	StorageRoot common.Hash
}

// VerifyAccountProof 校验账户读取：proof @ state_root 解出的 SlimAccount 必须
// 与 facts 完全一致。账户不存在（absence proof 有效）时要求 facts 全为零值。
func VerifyAccountProof(stateRoot common.Hash, addr string, facts AccountFacts, height uint64, proof [][]byte) error {
	root := stateRoot
	if isEmptyRoot(root) {
		return errors.New("account proof rejected: empty state root")
	}
	db, err := proofDB(proof)
	if err != nil {
		return err
	}
	address := common.HexToAddress(addr)
	leaf, err := trie.VerifyProof(root, crypto.Keccak256(address.Bytes()), db)
	if err != nil {
		return fmt.Errorf("account proof invalid: %w", err)
	}
	if leaf == nil {
		// absence：字段应全为零值
		if facts.Nonce != 0 || (facts.Balance != nil && facts.Balance.Sign() != 0) ||
			len(facts.CodeHash) > 0 && !bytes.Equal(facts.CodeHash, types.EmptyCodeHash[:]) ||
			facts.StorageRoot != types.EmptyRootHash && facts.StorageRoot != emptyHash {
			return fmt.Errorf("account absent on chain but host claims data")
		}
		statVerifiedAccounts.Add(1)
		return nil
	}
	acct, err := types.FullAccount(leaf)
	if err != nil {
		return fmt.Errorf("slim account rlp decode: %w", err)
	}
	balWant := new(big.Int)
	if facts.Balance != nil {
		balWant.Set(facts.Balance)
	}
	if acct.Nonce != facts.Nonce || acct.Balance.ToBig().Cmp(balWant) != 0 {
		return fmt.Errorf("account mismatch: proved nonce=%d bal=%s, claimed nonce=%d bal=%s",
			acct.Nonce, acct.Balance.ToBig(), facts.Nonce, balWant)
	}
	codeHash := facts.CodeHash
	if len(codeHash) == 0 {
		codeHash = types.EmptyCodeHash[:]
	}
	if !bytes.Equal(acct.CodeHash, codeHash) {
		return fmt.Errorf("codehash mismatch: proved=%x claimed=%x", acct.CodeHash, codeHash)
	}
	if isEmptyRoot(acct.Root) != isEmptyRoot(facts.StorageRoot) ||
		(!isEmptyRoot(acct.Root) && acct.Root != facts.StorageRoot) {
		return fmt.Errorf("storage root mismatch: proved=%s claimed=%s",
			acct.Root.Hex(), facts.StorageRoot.Hex())
	}
	statVerifiedAccounts.Add(1)
	return nil
}

// VerifyCodeAgainstProvenHash 校验代码与「已证账户」的 code_hash 一致：
// keccak(code) == codeHash；EOA/无码账户两者均为 EmptyCodeHash。
func VerifyCodeAgainstProvenHash(codeHash []byte, code []byte) error {
	want := codeHash
	if len(want) == 0 {
		want = types.EmptyCodeHash[:]
	}
	got := crypto.Keccak256(code)
	if !bytes.Equal(got, want) {
		return fmt.Errorf("code hash mismatch: keccak(code)=%x proven=%x", got, want)
	}
	statVerifiedCodes.Add(1)
	return nil
}

// CommitmentDigest 注册用承诺摘要 c = SHA256(r)（与链侧 tee_registry 一致）。
func CommitmentDigest(nonce []byte) []byte {
	c := sha256.Sum256(nonce)
	return c[:]
}
