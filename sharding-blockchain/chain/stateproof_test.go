package chain

// stateproof_test.go —— 分片侧 Merkle proof 生成的自洽性测试：
// 构造含合约存储的 genesis，对存储槽 / 账户生成 proof，并用与
// enclave-evm/core/request/verify.go 相同的 geth 原语（VerifyProof + SlimAccount 解码）
// 独立复验，确保两端编解码一致。

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	gethTypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/holiman/uint256"
)

// makeProofTestChain genesis：user 账户 + 合约（storage slot counter = 123）。
func makeProofTestChain(t *testing.T) *BlockChain {
	t.Helper()
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	user := common.HexToAddress("0x2222222222222222222222222222222222222222")
	key := common.HexToHash("0x03") // Counter.count 槽位示例
	alloc := gethTypes.GenesisAlloc{
		user: {Balance: big.NewInt(1000000)},
		addr: {
			Balance: big.NewInt(0),
			Storage: map[common.Hash]common.Hash{key: common.HexToHash("0x7b")},
		},
	}
	db := rawdb.NewMemoryDatabase()
	tdb := triedb.NewDatabase(db, &triedb.Config{Preimages: true})
	sdb := state.NewDatabase(tdb, nil)
	statedb, err := state.New(gethTypes.EmptyRootHash, sdb)
	if err != nil {
		t.Fatalf("state.New empty: %v", err)
	}
	for a, acc := range alloc {
		statedb.SetNonce(a, acc.Nonce, tracing.NonceChangeGenesis)
		statedb.SetBalance(a, uint256.MustFromBig(acc.Balance), tracing.BalanceIncreaseGenesisBalance)
		for k, v := range acc.Storage {
			statedb.SetState(a, k, v)
		}
	}
	root, _ := statedb.Commit(0, false, false)
	statedb, err = state.New(root, sdb)
	if err != nil {
		t.Fatalf("state.New root: %v", err)
	}
	return &BlockChain{Statedb: statedb, CurrentBlock: nil}
}

// verifyLikeEnclave 以 enclave 侧相同逻辑复验存储槽 proof。
func verifyLikeEnclave(t *testing.T, bc *BlockChain, sp *StateReadProof) {
	t.Helper()
	if len(sp.Proof) == 0 {
		if sp.Value == (common.Hash{}) {
			return // 空 trie 缺席情形
		}
		t.Fatalf("expected proof nodes for nonzero value")
	}
	pdb := make(map[string][]byte)
	for _, n := range sp.Proof {
		pdb[string(crypto.Keccak256(n))] = n
	}
	leaf, err := trie.VerifyProof(sp.StorageRoot, crypto.Keccak256(sp.Key.Bytes()), mapKV(pdb))
	if err != nil {
		t.Fatalf("verify storage proof: %v", err)
	}
	var trimmed []byte
	if err := rlp.DecodeBytes(leaf, &trimmed); err != nil {
		t.Fatalf("leaf rlp: %v", err)
	}
	if got := common.BytesToHash(trimmed); got != sp.Value {
		t.Fatalf("value mismatch: proved=%s want=%s", got.Hex(), sp.Value.Hex())
	}
}

type mapKV map[string][]byte

func (m mapKV) Get(key []byte) ([]byte, error) { return m[string(key)], nil }
func (m mapKV) Has(key []byte) (bool, error)   { _, ok := m[string(key)]; return ok, nil }

func TestProveStateRoundTrip(t *testing.T) {
	bc := makeProofTestChain(t)
	sp, err := bc.ProveState("0x1111111111111111111111111111111111111111", "0x0000000000000000000000000000000000000000000000000000000000000003")
	if err != nil {
		t.Fatalf("ProveState: %v", err)
	}
	if got := sp.Value.Big(); got.Cmp(big.NewInt(0x7b)) != 0 {
		t.Fatalf("value = %s, want 123", got)
	}
	verifyLikeEnclave(t, bc, sp)
}

func TestProveAccountRoundTrip(t *testing.T) {
	bc := makeProofTestChain(t)
	ap, err := bc.ProveAccount("0x2222222222222222222222222222222222222222")
	if err != nil {
		t.Fatalf("ProveAccount: %v", err)
	}
	if !ap.Exists || ap.Balance != "1000000" {
		t.Fatalf("account facts wrong: exists=%v balance=%s", ap.Exists, ap.Balance)
	}
	// enclave 侧逻辑：VerifyProof → FullAccount → 字段比对
	pdb := make(map[string][]byte)
	for _, n := range ap.AccountProof {
		pdb[string(crypto.Keccak256(n))] = n
	}
	address := common.HexToAddress("0x2222222222222222222222222222222222222222")
	leaf, err := trie.VerifyProof(ap.StateRoot, crypto.Keccak256(address.Bytes()), mapKV(pdb))
	if err != nil || leaf == nil {
		t.Fatalf("verify account proof: leaf=%x err=%v", leaf, err)
	}
	acct, err := gethTypes.FullAccount(leaf)
	if err != nil {
		t.Fatalf("full account: %v", err)
	}
	wantBal := uint256.NewInt(1000000)
	if acct.Nonce != 0 || acct.Balance.ToBig().Cmp(wantBal.ToBig()) != 0 {
		t.Fatalf("account mismatch: nonce=%d balance=%s", acct.Nonce, acct.Balance.ToBig())
	}
}
