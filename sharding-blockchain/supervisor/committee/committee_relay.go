package committee

import (
	"blockEmulator/core"
	"blockEmulator/message"
	"blockEmulator/networks"
	"blockEmulator/params"
	"blockEmulator/supervisor/signal"
	"blockEmulator/supervisor/supervisor_log"
	"blockEmulator/utils"
	"fmt"

	// "encoding/csv"
	"encoding/json"
	// "io"
	"log"
	// "math/big"
	"os"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
)

type RelayCommitteeModule struct {
	txPath      string
	dataTotalNum int
	nowDataNum   int
	batchDataNum int
	IpNodeTable  map[uint64]map[uint64]string
	sl           *supervisor_log.SupervisorLog
	Ss           *signal.StopSignal // to control the stop message sending
}

func NewRelayCommitteeModule(Ip_nodeTable map[uint64]map[uint64]string, Ss *signal.StopSignal, slog *supervisor_log.SupervisorLog, txFilePath string, dataNum, batchNum int) *RelayCommitteeModule {
	return &RelayCommitteeModule{
		txPath:      txFilePath,
		dataTotalNum: dataNum,
		batchDataNum: batchNum,
		nowDataNum:   0,
		IpNodeTable:  Ip_nodeTable,
		Ss:           Ss,
		sl:           slog,
	}
}


func (rthm *RelayCommitteeModule) HandleOtherMessage([]byte) {}

func (rthm *RelayCommitteeModule) txSending(txlist []*core.Transaction) {
	// the txs will be sent
	sendToShard := make(map[uint64][]*core.Transaction)
	rthm.sl.Slog.Printf("start sending %d txs\n", len(txlist))

	for idx := 0; idx <= len(txlist); idx++ {
		if idx > 0 && (idx%params.InjectSpeed == 0 || idx == len(txlist)) {
			// send to shard
			for sid := uint64(0); sid < uint64(params.ShardNum); sid++ {
				it := message.InjectTxs{
					Txs:       sendToShard[sid],
					ToShardID: sid,
				}
				itByte, err := json.Marshal(it)
				if err != nil {
					log.Panic(err)
				}
				send_msg := message.MergeMessage(message.CInject, itByte)
				go networks.TcpDial(send_msg, rthm.IpNodeTable[sid][0])
				rthm.sl.Slog.Printf("S%d : sent %d txs to shard %d\n", 0, len(sendToShard[sid]), sid)
			}
			sendToShard = make(map[uint64][]*core.Transaction)
			time.Sleep(time.Second)
		}
		if idx == len(txlist) {
			break
		}
		tx := txlist[idx]
		sendersid := uint64(utils.Addr2Shard(tx.Sender))
		fmt.Printf("[Demo] Account mapped to shard: account=%s -> shard=%d (rule: last8hex(addr) %% ShardNum)\n", tx.Sender, sendersid)
		if tx.Recipient != "" {
			rsid := uint64(utils.Addr2Shard(tx.Recipient))
			fmt.Printf("[Demo] Account mapped to shard: account=%s -> shard=%d\n", tx.Recipient, rsid)
		}
		sendToShard[sendersid] = append(sendToShard[sendersid], tx)
	}
}

// read transactions, the Number of the transactions is - batchDataNum
func (rthm *RelayCommitteeModule) MsgSendingControl() {

	data, err := os.ReadFile(rthm.txPath)
	var rawTxs  []*types.Transaction
	txlist := make([]*core.Transaction, 0) 
	if err != nil {
		log.Panic(err)
	}
	if err := json.Unmarshal(data, &rawTxs); err != nil {
		log.Panic(err)
		return 
	}
	fmt.Printf("the total number of transactions: %d\n", len(rawTxs))
	rthm.nowDataNum = 0
	fmt.Println("batchDataNum: ", rthm.batchDataNum)
	for {
		rawTx := rawTxs[rthm.nowDataNum]
		tx := core.NewTransaction(rawTx)
		txlist = append(txlist, tx)
		rthm.nowDataNum++
		// re-shard condition, enough edges
		if len(txlist) == int(rthm.batchDataNum) || rthm.nowDataNum == rthm.dataTotalNum || rthm.nowDataNum >= len(rawTxs){
			fmt.Println("nowDataNum: ", rthm.nowDataNum, " / ", rthm.dataTotalNum, "starting sending txs")
			rthm.txSending(txlist)
			// reset the variants about tx sending
			txlist = make([]*core.Transaction, 0)
			rthm.Ss.StopGap_Reset()
		}

		if rthm.nowDataNum == rthm.dataTotalNum || rthm.nowDataNum >= len(rawTxs){
			break
		}
	}
}

// no operation here
func (rthm *RelayCommitteeModule) HandleBlockInfo(b *message.BlockInfoMsg) {
	rthm.sl.Slog.Printf("received from shard %d in epoch %d.\n", b.SenderShardID, b.Epoch)
}
