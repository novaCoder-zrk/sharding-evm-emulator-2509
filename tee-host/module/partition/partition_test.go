package partition

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// last8HexMod 校验 Addr2Shard 与 sharding-blockchain 的 utils.Addr2Shard 一致：
// 取地址末 8 个 hex 字符解析为整数，对 shardNum 取模。
func TestAddr2Shard(t *testing.T) {
	// 末 8 字符 "12345678" = 0x12345678 = 305419896；mod 4 = 0，mod 7 = 5
	addr := "0xabcdef0012345678"
	if got := Addr2Shard(addr, 4); got != 0 {
		t.Errorf("Addr2Shard(%s,4) = %d, want 0", addr, got)
	}
	if got := Addr2Shard(addr, 7); got != 5 {
		t.Errorf("Addr2Shard(%s,7) = %d, want 5", addr, got)
	}
	// 地址短于 8 字符时整体参与计算
	if got := Addr2Shard("ff", 4); got != 3 { // 0xff=255, 255%4=3
		t.Errorf("Addr2Shard(\"ff\",4) = %d, want 3", got)
	}
	// 非法 hex 退化为 0，不 panic
	if got := Addr2Shard("0xnothex", 4); got != 0 {
		t.Errorf("Addr2Shard(bad,4) = %d, want 0", got)
	}
	// shardNum<=0 退化为 0
	if got := Addr2Shard(addr, 0); got != 0 {
		t.Errorf("Addr2Shard(%s,0) = %d, want 0", addr, got)
	}
}

// GetShardEndpoint 默认按 Addr2Shard 计算并缓存，命中正确分片端点。
func TestGetShardEndpointDefault(t *testing.T) {
	p := NewPartitionMap()
	p.SetShards(2, []string{"127.0.0.1:12886", "127.0.0.1:12887"})
	// "0x...12345678" mod 2 = 0 → endpoints[0]
	addr := "0xabcdef0012345678"
	if got := p.GetShardEndpoint(addr); got != "127.0.0.1:12886" {
		t.Errorf("GetShardEndpoint(%s) = %q, want 127.0.0.1:12886", addr, got)
	}
	// "0x...12345679" = 305419897 mod 2 = 1 → endpoints[1]
	addr2 := "0xabcdef0012345679"
	if got := p.GetShardEndpoint(addr2); got != "127.0.0.1:12887" {
		t.Errorf("GetShardEndpoint(%s) = %q, want 127.0.0.1:12887", addr2, got)
	}
	// 未配置端点时返回空串
	empty := NewPartitionMap()
	empty.SetShards(2, nil)
	if got := empty.GetShardEndpoint(addr); got != "" {
		t.Errorf("GetShardEndpoint with no endpoints = %q, want empty", got)
	}
}

// LoadFromFile 的显式映射优先于默认 Addr2Shard 划分。
func TestLoadFromFileOverride(t *testing.T) {
	p := NewPartitionMap()
	p.SetShards(2, []string{"127.0.0.1:12886", "127.0.0.1:12887"})

	addr := "0xabcdef0012345678" // 默认会落到 shard 0
	// 用文件强制把它改到 shard 1
	dir := t.TempDir()
	path := filepath.Join(dir, "partition.json")
	overrides := map[string]int{addr: 1}
	if err := os.WriteFile(path, mustJSON(overrides), 0644); err != nil {
		t.Fatalf("write tmp file: %v", err)
	}
	if err := p.LoadFromFile(path); err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if got := p.GetShardEndpoint(addr); got != "127.0.0.1:12887" {
		t.Errorf("after override GetShardEndpoint(%s) = %q, want 127.0.0.1:12887", addr, got)
	}
}

func mustJSON(m map[string]int) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}
