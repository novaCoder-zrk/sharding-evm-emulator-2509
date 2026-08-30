// addtional module for new consensus
package pbft_all

import (
	"blockEmulator/chain"
	"blockEmulator/core"
	"blockEmulator/message"
	"blockEmulator/networks"
	"blockEmulator/params"
	"blockEmulator/rpcmodule"
	// "blockEmulator/statedb"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	tee_types "tee-host/module/types"
)

// simple implementation of pbftHandleModule interface ...
// only for block request and use transaction relay
type RawRelayPbftExtraHandleMod struct {
	pbftNode *PbftConsensusNode
	// pointer to pbft data
}

// propose request with different types
func (rphm *RawRelayPbftExtraHandleMod) HandleinPropose() (bool, *message.Request) {
	// new blocks
	block := rphm.pbftNode.CurChain.GenerateBlock(int32(rphm.pbftNode.NodeID))
	r := &message.Request{
		RequestType: message.BlockRequest,
		ReqTime:     time.Now(),
	}
	r.Msg.Content = block.Encode()

	return true, r
}

// the DIY operation in preprepare
func (rphm *RawRelayPbftExtraHandleMod) HandleinPrePrepare(ppmsg *message.PrePrepare) bool {
	if rphm.pbftNode.CurChain.IsValidBlock(core.DecodeB(ppmsg.RequestMsg.Msg.Content)) != nil {
		rphm.pbftNode.pl.Plog.Printf("S%dN%d : not a valid block\n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID)
		return false
	}
	rphm.pbftNode.pl.Plog.Printf("S%dN%d : the pre-prepare message is correct, putting it into the RequestPool. \n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID)
	rphm.pbftNode.requestPool[string(ppmsg.Digest)] = ppmsg.RequestMsg
	// merge to be a prepare message
	return true
}

// the operation in prepare, and in pbft + tx relaying, this function does not need to do any.
func (rphm *RawRelayPbftExtraHandleMod) HandleinPrepare(pmsg *message.Prepare) bool {
	fmt.Println("No operations are performed in Extra handle mod")
	return true
}

// the operation in commit.
func (rphm *RawRelayPbftExtraHandleMod) HandleinCommit(cmsg *message.Commit) bool {
	r := rphm.pbftNode.requestPool[string(cmsg.Digest)]
	// requestType ...
	block := core.DecodeB(r.Msg.Content)
	rphm.pbftNode.pl.Plog.Printf("S%dN%d : adding the block %d...now height = %d \n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID, block.Header.Number, rphm.pbftNode.CurChain.CurrentBlock.Header.Number)

	if rphm.pbftNode.NodeID != uint64(rphm.pbftNode.view.Load()) {
		rphm.pbftNode.CurChain.ApplyTransaction(block.Body, block.Header.Number)
	}
	rphm.pbftNode.CurChain.AddBlock(block)

	rphm.pbftNode.pl.Plog.Printf("S%dN%d : added the block %d... \n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID, block.Header.Number)
	rphm.pbftNode.CurChain.PrintBlockChain()

	// now try to relay txs to other shards (for main nodes)
	if rphm.pbftNode.NodeID == uint64(rphm.pbftNode.view.Load()) {
		rphm.pbftNode.pl.Plog.Printf("S%dN%d : main node is trying to send relay txs at height = %d \n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID, block.Header.Number)
		// generate relay pool and collect txs excuted
		rphm.pbftNode.CurChain.Txpool.RelayPool = make(map[uint64][]*core.Transaction)
		interShardTxs := make([]*core.Transaction, 0)
		relay1Txs := make([]*core.Transaction, 0)
		relay2Txs := make([]*core.Transaction, 0)

		teeTxs := make([]*types.Transaction, 0)
		for _, tx := range block.Body {
			// RWSetTx 走 lock-then-commit 协议（见下方 switch），不参与普通/跨分片的 ssid/rsid
			// 中继分类：其 Sender/Recipient 为空（PutRWTx 不填），Get_PartitionMap("") 会触发
			// Addr2Shard("") -> ParseUint panic；其路由靠 RWSendShard/RWRecvShard + 每 state 的分区。
			// SendTee 对 RWSetTx 无意义（RawTx 为 nil），但其 SendTee=false，下方 SendTee 分支自然跳过。
			if tx.RWSetTx == nil {
				if tx.Recipient == "" {
					// 合约部署交易（to=nil）：无目标分片，仅在本分片本地执行，
					// 不参与 ssid/rsid 跨分片中继分类（Get_PartitionMap("") 会 panic）。
					interShardTxs = append(interShardTxs, tx)
				} else {
					ssid := rphm.pbftNode.CurChain.Get_PartitionMap(tx.Sender)
					rsid := rphm.pbftNode.CurChain.Get_PartitionMap(tx.Recipient)
					if !tx.Relayed && ssid != rphm.pbftNode.ShardID {
						log.Panic("incorrect tx")
					}
					if tx.Relayed && rsid != rphm.pbftNode.ShardID {
						log.Panic("incorrect tx")
					}
					if rsid != rphm.pbftNode.ShardID {
						// transactions to be relayed
						relay1Txs = append(relay1Txs, tx)
						tx.Relayed = true
						rphm.pbftNode.CurChain.Txpool.AddRelayTx(tx, rsid)
					} else {
						if tx.Relayed {
							relay2Txs = append(relay2Txs, tx)
						} else {
							interShardTxs = append(interShardTxs, tx)
						}
					}
				}
			}

			if tx.SendTee {
				// need to inform the tee to excute this tx
				// 只有发送方所在分片才向 TEE 提交：跨分片合约交易会被 relay 到目标分片，
				// 中继副本（其 ShardID != 发送方分片）不得重复提交，否则 enclave 重复执行。
				if rphm.pbftNode.CurChain.Get_PartitionMap(tx.Sender) == rphm.pbftNode.ShardID {
					teeTxs = append(teeTxs, tx.RawTx)
				}
			}
			if tx.RWSetTx != nil {
				switch {
				case tx.RelayedRW:
					// do the lock action for readset
					lockresult := "locked"
					for _, rs := range tx.RWSetTx.ReadSet {
						if rphm.pbftNode.CurChain.Get_PartitionMap(rs.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						if !rphm.pbftNode.CurChain.LockState(string(tx.TxHash), rs.Addr, rs.Key, rs.Value, tx.RWSetTx.BlockID) {
							lockresult = "failed"
						}
					}

					for _, ws := range tx.RWSetTx.WriteSet {
						if rphm.pbftNode.CurChain.Get_PartitionMap(ws.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						// 写锁不做值校验：WriteSet.Value 是新写入值，bc.LockState 会因 current!=newValue
						// 误判失败；读校验已由 ReadSet 覆盖，盲写无期望值可比，锁住即可。
						if !rphm.pbftNode.CurChain.LockStateForWrite(string(tx.TxHash), ws.Addr, ws.Key, tx.RWSetTx.BlockID) {
							lockresult = "failed"
						}
					}
					tx.LockResult = lockresult // "locked" | "failed"
					tx.RelayedRW = false
					tx.Locked = true
					// OCC 超时：目标分片视角，本地锁已持有，开始等待 CommitRw/RevertRW 终态
					rphm.pbftNode.CurChain.Txpool.MarkOccLocked(txHash0(tx))
					// send back to the sender shard to lock the states
					originSender := tx.RWSendShard
					tx.RWSendShard = rphm.pbftNode.ShardID
					tx.RWRecvShard = originSender
					rphm.pbftNode.CurChain.Txpool.AddRelayTx(tx, originSender)
				case tx.Locked:
					tx.Locked = false
					txHash := string(tx.TxHash)
					prev := rphm.pbftNode.CurChain.Txpool.GetCrossStatus(txHash)
					status := rphm.pbftNode.CurChain.Txpool.TryCommit(txHash, tx.RWSendShard, tx.LockResult)
					// 仅在"新转入终态"时扇出（避免迟到回复重复扇出），并唤醒依赖本 tx 的后续（级联）
					if (status == "commited" || status == "reverted") && prev != status {
						if status == "commited" {
							tx.CommitRw = true
						} else {
							tx.RevertRW = true
						}
						targetShards := rphm.collectTargetShards(tx.RWSetTx)
						for shardid := range targetShards {
							tx.RWSendShard = rphm.pbftNode.CurChain.ChainConfig.ShardID
							tx.RWRecvShard = shardid
							rphm.pbftNode.CurChain.Txpool.AddRelayTx(tx, shardid)
						}
						rphm.wakeDependents(txHash)
						// OCC 超时：终态已定并扇出，撤销两侧超时跟踪
						rphm.pbftNode.CurChain.Txpool.ClearOcc(txHash)
					}

				case tx.CommitRw:
					// do the unlock action
					for _, rs := range tx.RWSetTx.ReadSet {
						if rphm.pbftNode.CurChain.Get_PartitionMap(rs.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						rphm.pbftNode.CurChain.UnLockState(string(tx.TxHash), rs.Addr, rs.Key)
					}

					for _, ws := range tx.RWSetTx.WriteSet {
						if rphm.pbftNode.CurChain.Get_PartitionMap(ws.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						// 先落值（lastApplied 跳过陈旧写），后解锁：避免解锁后跨块 tx 插入再落本 tx 的写
						rphm.pbftNode.CurChain.WriteStateIfNewer(ws.Addr, ws.Key, ws.Value, tx.RWSetTx.TxIdx)
						rphm.pbftNode.CurChain.UnLockState(string(tx.TxHash), ws.Addr, ws.Key)
					}

					// todo write account
					for _, account := range tx.RWSetTx.Accounts {
						if rphm.pbftNode.CurChain.Get_PartitionMap(account.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						rphm.pbftNode.CurChain.WriteAccountIfNewer(account.Addr, account.Nonce, account.Balance, tx.RWSetTx.TxIdx, tx.RWSetTx.BlockID)
					}
					fmt.Printf("[Demo] Cross shard transaction finalized: txHash=%x committed on shard %d (writes=%d reads=%d accounts=%d)\n",
						tx.TxHash, rphm.pbftNode.ShardID, len(tx.RWSetTx.WriteSet), len(tx.RWSetTx.ReadSet), len(tx.RWSetTx.Accounts))
					rphm.pbftNode.CurChain.Txpool.ClearOcc(txHash0(tx))
				case tx.RevertRW:
					// do the unlock action
					for _, rs := range tx.RWSetTx.ReadSet {
						if rphm.pbftNode.CurChain.Get_PartitionMap(rs.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						rphm.pbftNode.CurChain.UnLockState(string(tx.TxHash), rs.Addr, rs.Key)

					}

					for _, ws := range tx.RWSetTx.WriteSet {
						if rphm.pbftNode.CurChain.Get_PartitionMap(ws.Addr) != rphm.pbftNode.ShardID {
							continue // only lock the states in the current shard
						}
						rphm.pbftNode.CurChain.UnLockState(string(tx.TxHash), ws.Addr, ws.Key)
					}
					rphm.pbftNode.CurChain.Txpool.ClearOcc(txHash0(tx))

				default:
					// newly received RWSetTx
					// need to send RWSetTx to excution
					tx.RelayedRW = true
					// need to send to multiple shards（覆盖 Accounts+ReadSet+WriteSet 涉及的分片）
					targetShards := rphm.collectTargetShards(tx.RWSetTx)
					// send to target shards
					txHash := string(tx.TxHash)
					// 预置计数分母前先确保内层 map 存在，否则下方 Locked[txHash][shardid]=false 会 nil-map panic
					rphm.pbftNode.CurChain.Txpool.GetLocked()
					if rphm.pbftNode.CurChain.Txpool.Locked[txHash] == nil {
						rphm.pbftNode.CurChain.Txpool.Locked[txHash] = make(map[uint64]bool)
					}
					// 机制3：登记到 registry 供 TryCommit 查 Deps，并建 DepReverse 供前序提交/回滚时唤醒后续
					rphm.pbftNode.CurChain.Txpool.RWTxRegistry[txHash] = tx
					for _, dep := range tx.RWSetTx.Deps {
						depHash := string(dep)
						if rphm.pbftNode.CurChain.Txpool.DepReverse[depHash] == nil {
							rphm.pbftNode.CurChain.Txpool.DepReverse[depHash] = make(map[string]bool)
						}
						rphm.pbftNode.CurChain.Txpool.DepReverse[depHash][txHash] = true
					}
					rphm.pbftNode.CurChain.Txpool.GetUnlocked()
					for shardid := range targetShards {
						tx.RWSendShard = rphm.pbftNode.CurChain.ChainConfig.ShardID
						tx.RWRecvShard = shardid
						// fmt.Println("S", rphm.pbftNode.ShardID, "N", rphm.pbftNode.NodeID, " : send RWSetTx to shard ", shardid)
						rphm.pbftNode.CurChain.Txpool.AddRelayTx(tx, shardid)

						// record the target Shards
						rphm.pbftNode.CurChain.Txpool.GetLocked()
						rphm.pbftNode.CurChain.Txpool.Locked[txHash][shardid] = false
						rphm.pbftNode.CurChain.Txpool.GetUnlocked()

					}
					// OCC 超时：源分片视角，锁请求已扇出，开始等待各分片锁回复
					rphm.pbftNode.CurChain.Txpool.MarkOccPending(txHash)

				}

			}
		}

		// send relay txs
		// if params.RelayWithMerkleProof == 1 {
		// 	rphm.pbftNode.RelayWithProofSend(block)
		// } else {
		// OCC 超时处置先于本轮中继：回滚扇出复用同一 RelayPool，随本轮一起发送
		rphm.enforceOccTimeout()
		rphm.pbftNode.RelayMsgSend()

		// GNN 配置分片闭环：主节点采集本块交易流，epoch 边界触发回传/驱动。
		// 仅普通交易（RWSetTx 为 OCC 内部伪交易，无真实 from/to，不采集）。
		if params.EnableGnnStats != 0 {
			rphm.collectGnnRows(block)
			if block.Header.Number%uint64(params.GnnEpochLen) == 0 {
				rphm.pbftNode.gnnEpochBoundary(block.Header.Number)
			}
		}

		csctxRoot := chain.GetCSCTxTreeRoot(block.Body)
		// 异步提交到 tee-host，RWSetTx 由 tee-host 通过 PutRWTx 异步推回分片
		rpcmodule.SendBlockTxsToTee(block.Header.Number, csctxRoot, teeTxs)
		// send txs excuted in this block to the listener
		// add more message to measure more metrics
		bim := message.BlockInfoMsg{
			BlockBodyLength: len(block.Body),
			InnerShardTxs:   interShardTxs,
			Epoch:           0,

			Relay1Txs: relay1Txs,
			Relay2Txs: relay2Txs,

			SenderShardID: rphm.pbftNode.ShardID,
			ProposeTime:   r.ReqTime,
			CommitTime:    time.Now(),
		}
		bByte, err := json.Marshal(bim)
		if err != nil {
			log.Panic()
		}
		msg_send := message.MergeMessage(message.CBlockInfo, bByte)
		go networks.TcpDial(msg_send, rphm.pbftNode.ip_nodeTable[params.SupervisorShard][0])
		rphm.pbftNode.pl.Plog.Printf("S%dN%d : sended excuted txs\n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID)
		rphm.pbftNode.CurChain.Txpool.GetLocked()
		metricName := []string{
			"Block Height",
			"EpochID of this block",
			"TxPool Size",
			"# of all Txs in this block",
			"# of Relay1 Txs in this block",
			"# of Relay2 Txs in this block",
			"TimeStamp - Propose (unixMill)",
			"TimeStamp - Commit (unixMill)",

			"SUM of confirm latency (ms, All Txs)",
			"SUM of confirm latency (ms, Relay1 Txs) (Duration: Relay1 proposed -> Relay1 Commit)",
			"SUM of confirm latency (ms, Relay2 Txs) (Duration: Relay1 proposed -> Relay2 Commit)",
		}
		metricVal := []string{
			strconv.Itoa(int(block.Header.Number)),
			strconv.Itoa(bim.Epoch),
			strconv.Itoa(len(rphm.pbftNode.CurChain.Txpool.TxQueue)),
			strconv.Itoa(len(block.Body)),
			strconv.Itoa(len(relay1Txs)),
			strconv.Itoa(len(relay2Txs)),
			strconv.FormatInt(bim.ProposeTime.UnixMilli(), 10),
			strconv.FormatInt(bim.CommitTime.UnixMilli(), 10),

			strconv.FormatInt(computeTCL(block.Body, bim.CommitTime), 10),
			strconv.FormatInt(computeTCL(relay1Txs, bim.CommitTime), 10),
			strconv.FormatInt(computeTCL(relay2Txs, bim.CommitTime), 10),
		}
		rphm.pbftNode.writeCSVline(metricName, metricVal)
		rphm.pbftNode.CurChain.Txpool.GetUnlocked()
		// rpcmodule.TestRpc()
	}
	return true
}

// collectGnnRows 采集本块普通交易（from/to/value/block）进 gnnTxBuffer。
// 仅主节点（NodeID==0）采集避免副本重复；RWSetTx 为 OCC 内部伪交易，跳过。
func (rphm *RawRelayPbftExtraHandleMod) collectGnnRows(block *core.Block) {
	if rphm.pbftNode.NodeID != 0 {
		return
	}
	blockNum := strconv.FormatUint(block.Header.Number, 10)
	var rows []message.GnnTxRow
	for _, tx := range block.Body {
		if tx.RWSetTx != nil {
			continue // OCC 伪交易，无真实 from/to
		}
		val := ""
		if tx.Value != nil {
			val = tx.Value.String()
		}
		rows = append(rows, message.GnnTxRow{
			Block: blockNum,
			From:  string(tx.Sender),
			To:    string(tx.Recipient),
			Value: val,
		})
	}
	if len(rows) == 0 {
		return
	}
	rphm.pbftNode.gnnMu.Lock()
	rphm.pbftNode.gnnTxBuffer = append(rphm.pbftNode.gnnTxBuffer, rows...)
	rphm.pbftNode.gnnMu.Unlock()
}

// gnnEpochBoundary 在 epoch 边界处理采集到的交易流：
// 非 0 分片把本 epoch 的 gnnTxBuffer 回传给 shard 0 并清空缓冲；
// shard 0 聚合本地缓冲后启动 GNN 产出分配并回写链（见 gnn_driver.go）。
func (p *PbftConsensusNode) gnnEpochBoundary(blockHeight uint64) {
	epoch := blockHeight / uint64(params.GnnEpochLen)

	// 非 0 分片：回传交易流给 shard 0，清空本地缓冲。
	if p.ShardID != 0 {
		p.gnnMu.Lock()
		rows := p.gnnTxBuffer
		p.gnnTxBuffer = nil
		p.gnnMu.Unlock()
		if len(rows) == 0 {
			return
		}
		gm := message.GnnStatsMsg{Epoch: epoch, SenderShardID: p.ShardID, Rows: rows}
		gByte, err := json.Marshal(gm)
		if err != nil {
			log.Panic(err)
		}
		msg_send := message.MergeMessage(message.CGnnStats, gByte)
		go networks.TcpDial(msg_send, p.ip_nodeTable[0][0])
		p.pl.Plog.Printf("S%dN%d : sent GNN stats to shard 0, epoch %d, rows %d\n", p.ShardID, p.NodeID, epoch, len(rows))
		return
	}

	// shard 0：启动 GNN 闭环（组 CSV → 训练 → 读回分配 → 推 CPartitionMsg）。
	// 非 0 分片的回传通过 CGnnStats 异步到达 gnnAggregator，给一点时间收敛后驱动。
	go p.gnnDriver(epoch)
}

func (rphm *RawRelayPbftExtraHandleMod) HandleReqestforOldSeq(*message.RequestOldMessage) bool {
	fmt.Println("No operations are performed in Extra handle mod")
	return true
}

// the operation for sequential requests
func (rphm *RawRelayPbftExtraHandleMod) HandleforSequentialRequest(som *message.SendOldMessage) bool {
	if int(som.SeqEndHeight-som.SeqStartHeight+1) != len(som.OldRequest) {
		rphm.pbftNode.pl.Plog.Printf("S%dN%d : the SendOldMessage message is not enough\n", rphm.pbftNode.ShardID, rphm.pbftNode.NodeID)
	} else { // add the block into the node pbft blockchain
		for height := som.SeqStartHeight; height <= som.SeqEndHeight; height++ {
			r := som.OldRequest[height-som.SeqStartHeight]
			if r.RequestType == message.BlockRequest {
				b := core.DecodeB(r.Msg.Content)
				rphm.pbftNode.CurChain.AddBlock(b)
			}
		}
		rphm.pbftNode.sequenceID = som.SeqEndHeight + 1
		rphm.pbftNode.CurChain.PrintBlockChain()
	}
	return true
}

// collectTargetShards 汇总一笔 RWSetTx 涉及的所有分片：Accounts ∪ ReadSet ∪ WriteSet 的 addr。
// default 扇出锁请求时据此预置 Locked[txHash][shardid]=false（计数分母），
// case Locked 据此扇出 CommitRw/RevertRW。必须覆盖 ReadSet/WriteSet 的 addr，否则只经读写集
// 触及、无 Account 条目的分片收不到锁请求/提交通知，导致锁覆盖不全、TryCommit 误判 commited、锁泄漏。
func (rphm *RawRelayPbftExtraHandleMod) collectTargetShards(rw *tee_types.RWSetTx) map[uint64]bool {
	ts := map[uint64]bool{}
	add := func(addr string) {
		ts[rphm.pbftNode.CurChain.Get_PartitionMap(addr)] = true
	}
	for _, a := range rw.Accounts {
		add(a.Addr)
	}
	for _, s := range rw.ReadSet {
		add(s.Addr)
	}
	for _, s := range rw.WriteSet {
		add(s.Addr)
	}
	return ts
}

// wakeDependents 在 txHash 转入终态（commited/reverted）后，唤醒依赖它的后续 tx：
// 逐个 recheck，新转入终态者扇出 CommitRw/RevertRW 并继续唤醒其后续（传递级联）。
// 用 worklist + visited 防重复/防环。
func (rphm *RawRelayPbftExtraHandleMod) wakeDependents(txHash string) {
	worklist := rphm.pbftNode.CurChain.Txpool.DependentsOf(txHash)
	visited := map[string]bool{}
	for len(worklist) > 0 {
		y := worklist[0]
		worklist = worklist[1:]
		if visited[y] {
			continue
		}
		visited[y] = true
		prev := rphm.pbftNode.CurChain.Txpool.GetCrossStatus(y)
		status := rphm.pbftNode.CurChain.Txpool.RecheckCommit(y)
		if (status == "commited" || status == "reverted") && prev != status {
			// 新转入终态：扇出（用 registry 里登记的 tx 对象），并继续唤醒依赖 y 的后续
			rphm.fanOutTerminal(y, status)
			worklist = append(worklist, rphm.pbftNode.CurChain.Txpool.DependentsOf(y)...)
		}
	}
}

// fanOutTerminal 把 registry 中登记的 tx 对象置为 CommitRw/RevertRW 并扇出到其各目标分片。
// 用于 wakeDependents：被唤醒的后续 tx 不在当前 block.Body 里，需从 registry 取其对象来扇出。
func (rphm *RawRelayPbftExtraHandleMod) fanOutTerminal(txHash string, status string) {
	rphm.pbftNode.CurChain.Txpool.GetLocked()
	yTx := rphm.pbftNode.CurChain.Txpool.RWTxRegistry[txHash]
	rphm.pbftNode.CurChain.Txpool.GetUnlocked()
	if yTx == nil || yTx.RWSetTx == nil {
		return
	}
	yTx.RelayedRW = false
	yTx.Locked = false
	yTx.CommitRw = (status == "commited")
	yTx.RevertRW = (status == "reverted")
	targetShards := rphm.collectTargetShards(yTx.RWSetTx)
	for shardid := range targetShards {
		yTx.RWSendShard = rphm.pbftNode.CurChain.ChainConfig.ShardID
		yTx.RWRecvShard = shardid
		rphm.pbftNode.CurChain.Txpool.AddRelayTx(yTx, shardid)
	}
}

// txHash0 RWSetTx 的字符串 txHash（OCC 跟踪键）。
func txHash0(tx *core.Transaction) string {
	return string(tx.TxHash)
}

// enforceOccTimeout OCC 超时处置（params.OccTimeoutEnabled=1 时每块由主节点调用，
// 先于本轮 RelayMsgSend，使回滚扇出随本轮中继一起发送）：
//
//  1. 源分片视角：扇出锁请求后超过 OccTimeoutSec 仍未收齐锁回复 / 仍未达终态
//     （含 Deps 门控卡死）→ ForceRevert（CrossStatus 单调置 reverted，迟到回复不再
//     翻转）→ 按 RevertRW 扇出到全部目标分片（含本分片回环解锁）→ 级联唤醒依赖
//     （后续 tx 依 RecheckCommit 级联回滚）。
//  2. 目标分片视角：本地已加锁但 CommitRw/RevertRW 终态迟迟未到（终态中继丢失/
//     源分片失联）→ 本地强制解锁，防止锁泄漏毒化后续冲突事务。
//
// 处置粒度为块级（每出块检查一次），OccTimeoutSec 应设置为数个出块间隔以上，
// 否则正常在途事务会被误回滚。
func (rphm *RawRelayPbftExtraHandleMod) enforceOccTimeout() {
	if params.OccTimeoutEnabled != 1 || params.OccTimeoutSec <= 0 {
		return
	}
	timeout := time.Duration(params.OccTimeoutSec) * time.Second
	pool := rphm.pbftNode.CurChain.Txpool

	// 1) 源分片：等待锁回复 / 等待终态超时 → 强制回滚
	for _, h := range pool.ExpiredPending(timeout) {
		prev := pool.GetCrossStatus(h)
		if prev == "commited" || prev == "reverted" {
			// 终态已定（本轮 Locked 分支已扇出），仅清理超时跟踪
			pool.ClearOcc(h)
			continue
		}
		pool.ForceRevert(h)
		fmt.Printf("[Demo] OCC timeout: txHash=%x waited %v on shard %d without full lock replies, reverting (origin)\n",
			h, timeout, rphm.pbftNode.ShardID)
		rphm.fanOutTerminal(h, "reverted")
		rphm.wakeDependents(h)
		pool.ClearOcc(h)
	}

	// 2) 目标分片：锁长期无人认领（终态中继丢失）→ 本地强制解锁
	for _, h := range pool.ExpiredLockedHeld(timeout) {
		tx := pool.RegisteredRWTx(h)
		if tx == nil || tx.RWSetTx == nil {
			pool.ClearOcc(h)
			continue
		}
		for _, rs := range tx.RWSetTx.ReadSet {
			if rphm.pbftNode.CurChain.Get_PartitionMap(rs.Addr) != rphm.pbftNode.ShardID {
				continue
			}
			rphm.pbftNode.CurChain.UnLockState(h, rs.Addr, rs.Key)
		}
		for _, ws := range tx.RWSetTx.WriteSet {
			if rphm.pbftNode.CurChain.Get_PartitionMap(ws.Addr) != rphm.pbftNode.ShardID {
				continue
			}
			rphm.pbftNode.CurChain.UnLockState(h, ws.Addr, ws.Key)
		}
		fmt.Printf("[Demo] OCC timeout: txHash=%x locks held %v on shard %d without terminal, force unlocking (target)\n",
			h, timeout, rphm.pbftNode.ShardID)
		pool.ClearOcc(h)
	}
}
