package rwset

import "testing"

// TestBlockDeps_ReadAfterWrite：tx0 写 K，tx1 读 K（命中 tx0 的 dirtyStorage 写）
// -> tx1 应依赖 tx0；tx0 无依赖。模拟 enclave 内 state_object.getState 命中
// dirtyStorage 时调 RecordReadDep、SetState 时调 AddWriteState(markWrite) 的场景。
func TestBlockDeps_ReadAfterWrite(t *testing.T) {
	addr, key := "0xabc", "0x01"
	hash0, hash1 := []byte("tx0hash"), []byte("tx1hash")

	BeginBlock()

	// tx0 写 K=v1
	BeginTx(0)
	GlobalRWset.AddWriteState(addr, key, "0xv1")
	EndTx(0, hash0)

	// tx1 读 K（命中 tx0 写入的 dirty 值）
	BeginTx(1)
	RecordReadDep(addr, key)
	EndTx(1, hash1)

	deps := EndBlock()
	if len(deps[0]) != 0 {
		t.Fatalf("tx0 deps = %v, want empty", deps[0])
	}
	if len(deps[1]) != 1 || deps[1][0] != 0 {
		t.Fatalf("tx1 deps = %v, want [0]", deps[1])
	}
	if GlobalBlock != nil {
		t.Fatalf("GlobalBlock not cleared after EndBlock")
	}
}

// TestBlockDeps_NoDepOnUnrelatedKey：tx0 写 K0，tx1 读 K1（不同 key）-> 无依赖。
func TestBlockDeps_NoDepOnUnrelatedKey(t *testing.T) {
	BeginBlock()
	BeginTx(0)
	GlobalRWset.AddWriteState("0xa", "0x00", "0x1")
	EndTx(0, []byte("h0"))
	BeginTx(1)
	RecordReadDep("0xa", "0x99") // 不同 key，lastWriter 无记录
	EndTx(1, []byte("h1"))
	deps := EndBlock()
	if len(deps[1]) != 0 {
		t.Fatalf("tx1 deps = %v, want empty (unrelated key)", deps[1])
	}
}

// TestBlockDeps_TransitiveChain：tx0 写 K，tx1 读 K 且写 K2，tx2 读 K2。
// tx1 依赖 tx0；tx2 依赖 tx1（不直接依赖 tx0，因 tx1 是 K2 的 lastWriter）。
func TestBlockDeps_TransitiveChain(t *testing.T) {
	BeginBlock()
	BeginTx(0)
	GlobalRWset.AddWriteState("0xa", "0x01", "0x1") // tx0 写 K1
	EndTx(0, []byte("h0"))
	BeginTx(1)
	RecordReadDep("0xa", "0x01") // tx1 读 K1 -> 依赖 tx0
	GlobalRWset.AddWriteState("0xa", "0x02", "0x2") // tx1 写 K2
	EndTx(1, []byte("h1"))
	BeginTx(2)
	RecordReadDep("0xa", "0x02") // tx2 读 K2 -> 依赖 tx1
	EndTx(2, []byte("h2"))
	deps := EndBlock()
	if len(deps[1]) != 1 || deps[1][0] != 0 {
		t.Fatalf("tx1 deps = %v, want [0]", deps[1])
	}
	if len(deps[2]) != 1 || deps[2][0] != 1 {
		t.Fatalf("tx2 deps = %v, want [1]", deps[2])
	}
}
