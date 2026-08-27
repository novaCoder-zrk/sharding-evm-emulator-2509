// tee_registry demotool —— enclave 注册 / 质押 / Commit-Reveal 分配演示驱动。
//
// 对运行中的分片 rpc_server（configuration shard 语义）依次调用：
// RegisterEnclave → RevealEnclave → FinalizeEpoch → GetStakeLedger，
// 完整走一遍论文 §IV-C1 的注册-质押-揭示-随机分配流程。
//
// 用法（demo 起来之后）：
//
//	cd sharding-blockchain && go run ./demotools/tee_registry \
//	    -endpoint 127.0.0.1:12886 -operators ../scripts/demo/registry_operators.json -shards 2
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"google.golang.org/grpc"

	pbchallenge "tee-host/module/pb-challenge-go"
)

type operator struct {
	ID    string `json:"id"`
	Stake string `json:"stake"`
}

type operatorsFile struct {
	Operators []operator `json:"operators"`
}

func main() {
	endpoint := flag.String("endpoint", "127.0.0.1:12886", "configuration shard rpc endpoint")
	opFile := flag.String("operators", "../scripts/demo/registry_operators.json", "operators JSON")
	shards := flag.Int("shards", 2, "shard num K")
	flag.Parse()

	data, err := os.ReadFile(*opFile)
	if err != nil {
		fmt.Printf("read operators: %v\n", err)
		os.Exit(1)
	}
	var ops operatorsFile
	if err := json.Unmarshal(data, &ops); err != nil {
		fmt.Printf("parse operators: %v\n", err)
		os.Exit(1)
	}

	conn, err := grpc.Dial(*endpoint, grpc.WithInsecure())
	if err != nil {
		fmt.Printf("dial %s: %v\n", *endpoint, err)
		os.Exit(1)
	}
	defer conn.Close()
	c := pbchallenge.NewChallengeApiClient(conn)
	ctx := context.Background()

	fmt.Println("==> [1/3] Registration Phase：注册并质押（c = SHA256(r)，r 确定性生成）")
	nonces := make(map[string][]byte)
	for _, op := range ops.Operators {
		nonce := sha256.Sum256([]byte("symphony-registry:" + op.ID))
		nonces[op.ID] = nonce[:]
		resp, err := c.RegisterEnclave(ctx, &pbchallenge.RegisterEnclaveRequest{
			EnclaveId:     op.ID,
			PublicKey:     "sim-pk-" + op.ID, // 演示身份：真实场景为 enclave 生成的签名公钥
			CommitmentHex: hex.EncodeToString(hashCommitment(nonce[:])),
			Attestation:   "sim-attest-" + op.ID, // 占位远程证明
			Stake:         op.Stake,
		})
		if err != nil {
			fmt.Printf("  %s: RPC error %v\n", op.ID, err)
			os.Exit(1)
		}
		fmt.Printf("  %s: registered=%v stake=%s %s\n", op.ID, resp.GetSuccess(), op.Stake, resp.GetReason())
	}

	fmt.Println("==> [2/3] Reveal Phase：揭示 r，校验 c = Hash(r)")
	for _, op := range ops.Operators {
		resp, err := c.RevealEnclave(ctx, &pbchallenge.RevealEnclaveRequest{
			EnclaveId: op.ID,
			NonceHex:  hex.EncodeToString(nonces[op.ID]),
		})
		if err != nil {
			fmt.Printf("  %s: RPC error %v\n", op.ID, err)
			os.Exit(1)
		}
		fmt.Printf("  %s: reveal=%v %s\n", op.ID, resp.GetSuccess(), resp.GetReason())
	}

	fmt.Printf("==> [3/3] Finalize：聚合 Re=Hash(r1⊕…⊕rk)，S_o=Hash(Re‖pk) mod %d\n", *shards)
	fresp, err := c.FinalizeEpoch(ctx, &pbchallenge.FinalizeEpochRequest{ShardNum: uint64(*shards)})
	if err != nil {
		fmt.Printf("finalize RPC error: %v\n", err)
		os.Exit(1)
	}
	if !fresp.GetSuccess() {
		fmt.Println("finalize rejected")
		os.Exit(1)
	}
	fmt.Printf("  Re = %s\n", fresp.GetSeedHex())
	for _, m := range fresp.GetMembers() {
		role := "guardian"
		if m.GetIsMajor() {
			role = "MAJOR"
		}
		score := m.GetScoreHex()
		if len(score) > 18 {
			score = score[:16] + ".."
		}
		fmt.Printf("  %-18s -> shard %d  %-8s score=%s pk=%s\n",
			m.GetEnclaveId(), m.GetShardId(), role, score, m.GetPublicKey())
	}

	fmt.Println("==> 质押账本")
	lresp, err := c.GetStakeLedger(ctx, &pbchallenge.GetStakeLedgerRequest{})
	if err != nil {
		fmt.Printf("ledger RPC error: %v\n", err)
		os.Exit(1)
	}
	for _, e := range lresp.GetEntries() {
		fmt.Printf("  %-18s staked=%-8s slashed=%-6s rewarded=%-6s status=%s\n",
			e.GetEnclaveId(), e.GetStaked(), e.GetSlashedTotal(), e.GetRewardedTotal(), e.GetStatus())
	}
	fmt.Println("==> 注册/质押/Commit-Reveal 演示完成")
}

func hashCommitment(nonce []byte) []byte {
	c := sha256.Sum256(nonce)
	return c[:]
}
