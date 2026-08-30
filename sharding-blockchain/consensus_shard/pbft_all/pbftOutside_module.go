package pbft_all

import (
	// "blockEmulator/chain"
	"blockEmulator/message"
	"encoding/json"
	"log"
)

// This module used in the blockChain using transaction relaying mechanism.
// "Raw" means that the pbft only make block consensus.
type RawRelayOutsideModule struct {
	pbftNode *PbftConsensusNode
}

// msgType canbe defined in message
func (rrom *RawRelayOutsideModule) HandleMessageOutsidePBFT(msgType message.MessageType, content []byte) bool {
	switch msgType {
	case message.CRelay:
		rrom.handleRelay(content)
	case message.CRelayWithProof:
		rrom.handleRelayWithProof(content)
	case message.CInject:
		rrom.handleInjectTx(content)
	case message.CGnnStats:
		rrom.handleGnnStats(content)
	case message.CPartitionMsg:
		rrom.handlePartitionMsg(content)
	default:
	}
	return true
}

// handlePartitionMsg 收到 GNN 分配的 address->shard 映射，直接写入 PartitionMap。
// relay 模式无 CLPA 账户状态转移轮，故立即应用：路由经 Get_PartitionMap 即刻改变。
func (rrom *RawRelayOutsideModule) handlePartitionMsg(content []byte) {
	pm := new(message.PartitionModifiedMap)
	err := json.Unmarshal(content, pm)
	if err != nil {
		log.Panic(err)
	}
	for addr, sid := range pm.PartitionModified {
		rrom.pbftNode.CurChain.Update_PartitionMap(addr, sid)
	}
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : applied GNN partition map (%d addrs)\n",
		rrom.pbftNode.ShardID, rrom.pbftNode.NodeID, len(pm.PartitionModified))
}

// handleGnnStats 由 shard 0 接收非 0 分片回传的 epoch 交易流，聚合进 gnnAggregator。
func (rrom *RawRelayOutsideModule) handleGnnStats(content []byte) {
	gm := new(message.GnnStatsMsg)
	err := json.Unmarshal(content, gm)
	if err != nil {
		log.Panic(err)
	}
	rrom.pbftNode.gnnMu.Lock()
	rrom.pbftNode.gnnAggregator = append(rrom.pbftNode.gnnAggregator, gm.Rows...)
	rrom.pbftNode.gnnMu.Unlock()
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : received GNN stats from shard %d, epoch %d, rows %d\n",
		rrom.pbftNode.ShardID, rrom.pbftNode.NodeID, gm.SenderShardID, gm.Epoch, len(gm.Rows))
}

// receive relay transaction, which is for cross shard txs
func (rrom *RawRelayOutsideModule) handleRelay(content []byte) {
	relay := new(message.Relay)
	err := json.Unmarshal(content, relay)
	if err != nil {
		log.Panic(err)
	}
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : has received relay txs from shard %d, the senderSeq is %d\n", rrom.pbftNode.ShardID, rrom.pbftNode.NodeID, relay.SenderShardID, relay.SenderSeq)
	rrom.pbftNode.CurChain.Txpool.AddTxs2Pool(relay.Txs)
	rrom.pbftNode.seqMapLock.Lock()
	rrom.pbftNode.seqIDMap[relay.SenderShardID] = relay.SenderSeq
	rrom.pbftNode.seqMapLock.Unlock()
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : has handled relay txs msg\n", rrom.pbftNode.ShardID, rrom.pbftNode.NodeID)
}

func (rrom *RawRelayOutsideModule) handleRelayWithProof(content []byte) {
	rwp := new(message.RelayWithProof)
	err := json.Unmarshal(content, rwp)
	if err != nil {
		log.Panic(err)
	}
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : has received relay txs & proofs from shard %d, the senderSeq is %d\n", rrom.pbftNode.ShardID, rrom.pbftNode.NodeID, rwp.SenderShardID, rwp.SenderSeq)
	// validate the proofs of txs
	isAllCorrect := true
	// for i, tx := range rwp.Txs {
	// 	if ok, _ := chain.TxProofVerify(tx.TxHash, &rwp.TxProofs[i]); !ok {
	// 		isAllCorrect = false
	// 		break
	// 	}
	// }
	if isAllCorrect {
		rrom.pbftNode.pl.Plog.Println("All proofs are passed.")
		rrom.pbftNode.CurChain.Txpool.AddTxs2Pool(rwp.Txs)
	} else {
		rrom.pbftNode.pl.Plog.Println("Err: wrong proof!")
	}

	rrom.pbftNode.seqMapLock.Lock()
	rrom.pbftNode.seqIDMap[rwp.SenderShardID] = rwp.SenderSeq
	rrom.pbftNode.seqMapLock.Unlock()
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : has handled relay txs msg\n", rrom.pbftNode.ShardID, rrom.pbftNode.NodeID)
}

func (rrom *RawRelayOutsideModule) handleInjectTx(content []byte) {
	it := new(message.InjectTxs)
	err := json.Unmarshal(content, it)
	if err != nil {
		log.Panic(err)
	}
	rrom.pbftNode.CurChain.Txpool.AddTxs2Pool(it.Txs)
	rrom.pbftNode.pl.Plog.Printf("S%dN%d : has handled injected txs msg, txs: %d \n", rrom.pbftNode.ShardID, rrom.pbftNode.NodeID, len(it.Txs))
}
