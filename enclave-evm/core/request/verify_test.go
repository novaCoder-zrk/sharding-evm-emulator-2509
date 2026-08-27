package request

// verify_test.go —— enclave 侧 Merkle 验证逻辑的单测：
// 用 geth trie 原语手工构造存储树 / 状态树并生成 proof，
// 校验 VerifyStorageProof / VerifyAccountProof / VerifyCodeAgainstProvenHash
// 的接受路径与防篡改拒绝路径。

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	gethTypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/trie"
)

type trieSlice struct{ nodes [][]byte }

func (s *trieSlice) Put(key []byte, value []byte) error { s.nodes = append(s.nodes, value); return nil }
func (s *trieSlice) Delete(key []byte) error            { return nil }

func TestVerifyStorageProofOKAndTamper(t *testing.T) {
	key := common.HexToHash("0x03")
	val := common.HexToHash("0x7b")

	// 与 state_object.commitStorage 相同的叶子编码：rlp(TrimLeftZeroes(value))
	tdb := triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil)
	tr := trie.NewEmpty(tdb)
	blob, _ := rlp.EncodeToBytes(common.TrimLeftZeroes(val[:]))
	if err := tr.Update(crypto.Keccak256(key.Bytes()), blob); err != nil {
		t.Fatal(err)
	}
	root := tr.Hash()
	var pl trieSlice
	if err := tr.Prove(crypto.Keccak256(key.Bytes()), &pl); err != nil {
		t.Fatal(err)
	}

	// 正确值 → 接受
	if err := VerifyStorageProof(root, key.Hex(), val.Hex(), 5, pl.nodes); err != nil {
		t.Fatalf("verify ok-path failed: %v", err)
	}
	// 篡改值 → 拒绝
	if err := VerifyStorageProof(root, key.Hex(), common.HexToHash("0x7c").Hex(), 5, pl.nodes); err == nil {
		t.Fatalf("tampered value accepted")
	}
	// 错误锚点 → 拒绝
	if err := VerifyStorageProof(common.HexToHash("0xbeef"), key.Hex(), val.Hex(), 5, pl.nodes); err == nil {
		t.Fatalf("wrong anchor accepted")
	}
	// 空树 + 零值（无证明）→ 平凡接受；非零值 → 拒绝
	if err := VerifyStorageProof(gethTypes.EmptyRootHash, key.Hex(), "0x0000...000", 0, nil); err != nil {
		t.Fatalf("empty-trie zero value rejected: %v", err)
	}
	if err := VerifyStorageProof(gethTypes.EmptyRootHash, key.Hex(), val.Hex(), 0, nil); err == nil {
		t.Fatalf("empty-trie nonzero value accepted")
	}
}

func TestVerifyAccountProofOKAndTamper(t *testing.T) {
	addr := common.HexToAddress("0x9999")
	acct := gethTypes.StateAccount{
		Nonce:    3,
		Balance:  uint256.NewInt(77),
		Root:     gethTypes.EmptyRootHash,
		CodeHash: crypto.Keccak256(nil),
	}
	// SlimAccountRLP 编码账户，存入状态树
	tdb := triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil)
	tr := trie.NewEmpty(tdb)
	slim := gethTypes.SlimAccountRLP(acct)
	if err := tr.Update(crypto.Keccak256(addr.Bytes()), slim); err != nil {
		t.Fatal(err)
	}
	stateRoot := tr.Hash()
	var pl trieSlice
	if err := tr.Prove(crypto.Keccak256(addr.Bytes()), &pl); err != nil {
		t.Fatal(err)
	}

	// 一致的账户字段 → 接受
	facts := AccountFacts{Nonce: 3, Balance: big.NewInt(77), CodeHash: acct.CodeHash, StorageRoot: gethTypes.EmptyRootHash}
	if err := VerifyAccountProof(stateRoot, addr.Hex(), facts, 1, pl.nodes); err != nil {
		t.Fatalf("verify ok-path failed: %v", err)
	}
	// balance 不一致 → 拒绝
	facts.Balance = big.NewInt(78)
	if err := VerifyAccountProof(stateRoot, addr.Hex(), facts, 1, pl.nodes); err == nil {
		t.Fatalf("tampered balance accepted")
	}
	// code 认证：keccak(code) 与已证 code_hash
	if err := VerifyCodeAgainstProvenHash(acct.CodeHash, nil); err != nil {
		t.Fatalf("empty code verify failed: %v", err)
	}
	code := []byte{0x60, 0x80}
	if err := VerifyCodeAgainstProvenHash(acct.CodeHash, code); err == nil {
		t.Fatalf("forged code accepted")
	}
	if err := VerifyCodeAgainstProvenHash(crypto.Keccak256(code), code); err != nil {
		t.Fatalf("real code rejected: %v", err)
	}
}
