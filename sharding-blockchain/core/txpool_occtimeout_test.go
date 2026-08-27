package core

// txpool_occtimeout_test.go —— OCC 超时原语单测：
// ExpiredPending / ExpiredLockedHeld / ForceRevert（单调性）与 TryCommit 终态不翻转的交互。

import (
	"testing"
	"time"
)

func TestOccExpiryDetection(t *testing.T) {
	pool := NewTxPool()
	pool.MarkOccPending("tx-old")
	pool.MarkOccPending("tx-new")
	pool.MarkOccLocked("lk-old")

	// 未超时：无过期
	if got := pool.ExpiredPending(1 * time.Hour); len(got) != 0 {
		t.Fatalf("no expiry expected, got %v", got)
	}
	// 时间倒退模拟过期
	pool.lock.Lock()
	pool.OccPendingSince["tx-old"] = time.Now().Add(-2 * time.Minute)
	pool.OccLockedAt["lk-old"] = time.Now().Add(-2 * time.Minute)
	pool.lock.Unlock()

	got := pool.ExpiredPending(30 * time.Second)
	if len(got) != 1 || got[0] != "tx-old" {
		t.Fatalf("expired pending = %v, want [tx-old]", got)
	}
	got = pool.ExpiredLockedHeld(30 * time.Second)
	if len(got) != 1 || got[0] != "lk-old" {
		t.Fatalf("expired locked = %v, want [lk-old]", got)
	}

	pool.ClearOcc("tx-old")
	if got := pool.ExpiredPending(30 * time.Second); len(got) != 0 {
		t.Fatalf("after ClearOcc, expired = %v, want empty", got)
	}
}

func TestForceRevertMonotonic(t *testing.T) {
	pool := NewTxPool()
	tx := &Transaction{TxHash: []byte("txA")}
	pool.RWTxRegistry["txA"] = tx

	// 正常锁回复路径：一个分片已回复 true，但另一个未回复（waiting）
	pool.Locked["txA"] = map[uint64]bool{0: true, 1: false}

	// 超时强制回滚
	got := pool.ForceRevert("txA")
	if got != tx {
		t.Fatalf("ForceRevert should return registry tx")
	}
	if st := pool.GetCrossStatus("txA"); st != "reverted" {
		t.Fatalf("status = %q, want reverted", st)
	}

	// 迟到的锁回复不得翻转终态（TryCommit 单调）
	if st := pool.TryCommit("txA", 1, "locked"); st != "reverted" {
		t.Fatalf("late reply flipped status to %q", st)
	}
	if st := pool.TryCommit("txA", 0, "locked"); st != "reverted" {
		t.Fatalf("late reply flipped status to %q", st)
	}

	// 已终态时 ForceRevert 幂等
	if pool.ForceRevert("txA") != tx {
		t.Fatal("idempotent ForceRevert changed return")
	}
}

func TestForceRevertUnknownTx(t *testing.T) {
	pool := NewTxPool()
	if tx := pool.ForceRevert("missing"); tx != nil {
		t.Fatalf("unknown tx should return nil, got %+v", tx)
	}
	if st := pool.GetCrossStatus("missing"); st != "reverted" {
		t.Fatalf("status = %q, want reverted", st)
	}
}
