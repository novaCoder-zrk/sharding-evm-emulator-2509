// GNN 配置分片闭环驱动（shard 0 专用）。
//
// 流程：epoch 边界时 shard 0 把本地 gnnTxBuffer + 聚合的非 0 分片 gnnAggregator
// 合并为交易 CSV → 启动 run_epoch_allocation.py 训练 → 读回 allocation_epoch1.csv
// （address,label）→ 构造 PartitionModifiedMap 经 CPartitionMsg 推给全部分片 →
// 各分片 Update_PartitionMap 写入，路由经 Get_PartitionMap 即刻改变。
// 任一步失败仅记日志并跳过本 epoch，不影响出块。

package pbft_all

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"blockEmulator/message"
	"blockEmulator/networks"
	"blockEmulator/params"
)

// gnnDriver 在 shard 0 的 epoch 边界运行 GNN 闭环。异步调用（不阻塞出块）。
func (p *PbftConsensusNode) gnnDriver(epoch uint64) {
	// 重入保护：训练远慢于出块间隔，若上一轮 GNN 未结束，本轮直接跳过，
	// 其交易流保留在缓冲里随下一轮一并聚合。
	if !p.gnnRunning.CompareAndSwap(false, true) {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d skipped (previous run still active)\n", p.NodeID, epoch)
		return
	}
	defer p.gnnRunning.Store(false)

	// 非 0 分片的 CGnnStats 异步到达，给一点时间收敛后再聚合。
	time.Sleep(3 * time.Second)

	// 取出本 epoch 的全部交易流（本地 + 聚合），并清空缓冲。
	p.gnnMu.Lock()
	rows := append([]message.GnnTxRow(nil), p.gnnTxBuffer...)
	rows = append(rows, p.gnnAggregator...)
	p.gnnTxBuffer = nil
	p.gnnAggregator = nil
	p.gnnMu.Unlock()

	if len(rows) == 0 {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d skipped (no tx rows)\n", p.NodeID, epoch)
		return
	}

	outDir := params.GnnOutDir
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d mkdir outDir failed: %v\n", p.NodeID, epoch, err)
		return
	}

	inCsv := filepath.Join(outDir, fmt.Sprintf("gnn_input_epoch%d.csv", epoch))
	if err := writeGnnInputCsv(inCsv, rows); err != nil {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d write input csv failed: %v\n", p.NodeID, epoch, err)
		return
	}

	// 启动 GNN：脚本读 allocation_config.yaml（损失权重在此生效）。
	// --eval_on_train + 极大 epoch_len：把全部输入当作单个 epoch（epoch 0），
	// 在该 epoch 上训练并评估，输出 allocation_epoch0.csv（run_epoch_allocation.py
	// 默认 train on <t eval on t 会跳过 epoch 0 导致无输出，故必须开 eval_on_train）。
	script := filepath.Join(params.GnnScriptDir, "run_epoch_allocation.py")
	cmd := exec.Command(params.GnnPython, script,
		"--input_csv", inCsv,
		"--k", strconv.Itoa(params.ShardNum),
		"--epoch_len", "2147483647", // 单 epoch：全部行/块归入 epoch 0
		"--epoch_by", "blocks",
		"--eval_on_train",
		"--out_dir", outDir,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	p.pl.Plog.Printf("S0N%d : GNN epoch %d launching %s (rows=%d)\n", p.NodeID, epoch, script, len(rows))
	if err := cmd.Run(); err != nil {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d run failed: %v\n", p.NodeID, epoch, err)
		return
	}

	// 读回分配 allocation_epoch0.csv（eval_on_train + 单 epoch 时 t=0）→ map[string]uint64。
	allocCsv := filepath.Join(outDir, "allocation_epoch0.csv")
	m, err := readGnnAllocation(allocCsv)
	if err != nil {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d read allocation failed: %v\n", p.NodeID, epoch, err)
		return
	}
	if len(m) == 0 {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d produced empty allocation\n", p.NodeID, epoch)
		return
	}

	// 本地立即应用（shard 0 自身）。
	for addr, sid := range m {
		p.CurChain.Update_PartitionMap(addr, sid)
	}

	// 推给全部分片（镜像 committee_clpa.go clpaMapSend）。
	pm := message.PartitionModifiedMap{PartitionModified: m}
	pmByte, err := json.Marshal(pm)
	if err != nil {
		p.pl.Plog.Printf("S0N%d : GNN epoch %d marshal partition map failed: %v\n", p.NodeID, epoch, err)
		return
	}
	sendMsg := message.MergeMessage(message.CPartitionMsg, pmByte)
	for i := uint64(0); i < uint64(params.ShardNum); i++ {
		go networks.TcpDial(sendMsg, p.ip_nodeTable[i][0])
	}
	p.pl.Plog.Printf("S0N%d : GNN epoch %d pushed new partition map (%d addrs) to %d shards\n",
		p.NodeID, epoch, len(m), params.ShardNum)
}

// writeGnnInputCsv 写交易流 CSV（表头 block_number,from_address,to_address,value）。
func writeGnnInputCsv(path string, rows []message.GnnTxRow) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	bw := bufio.NewWriter(f)
	w := csv.NewWriter(bw)
	if err := w.Write([]string{"block_number", "from_address", "to_address", "value"}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := w.Write([]string{r.Block, r.From, r.To, r.Value}); err != nil {
			return err
		}
	}
	w.Flush()
	bw.Flush()
	return w.Error()
}

// readGnnAllocation 解析 allocation_epoch1.csv（address,label）→ map[string]uint64。
func readGnnAllocation(path string) (map[string]uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1 // 容忍尾随空列
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	m := make(map[string]uint64)
	for i, rec := range records {
		if i == 0 {
			// 跳过表头（address,label）；若首行是数据则会被误跳，但脚本一定写表头。
			if len(rec) >= 2 && (rec[0] == "address" || rec[0] == "Address") {
				continue
			}
		}
		if len(rec) < 2 {
			continue
		}
		label, err := strconv.ParseUint(rec[1], 10, 64)
		if err != nil {
			continue
		}
		m[rec[0]] = label
	}
	return m, nil
}
