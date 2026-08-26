// Definition of transaction

package core

import (
	"blockEmulator/utils"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"log"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	tee_types "tee-host/module/types" // RWSetTx
)

type Transaction struct {
	Sender    utils.Address
	Recipient utils.Address
	Nonce     uint64
	Signature []byte // not implemented now.
	Value     *big.Int
	TxHash    []byte

	Time time.Time // TimeStamp the tx proposed.

	RawTx    *types.Transaction

	// used in transaction relaying
	Relayed bool

	// for RWSetTx
	RWSendShard uint64 // where the RWSetTx is sent from
	RWRecvShard uint64 // which shard should execute this RWSetTx

	RelayedRW bool // whether the RWSetTx is first time relayed to the target shard

	Locked  bool // whether the states of this tx is locked in the state db

	CommitRw bool // whether the RWSetTx can be committed in the target shard

	RevertRW bool // whether the RWSetTx lock need to be reverted in the target shard

	LockResult string // "locked" | "failed" 

	SendTee bool // whether this tx need to be sent to tee for execution

	// used in broker, if the tx is not a broker1 or broker2 tx, these values should be empty.
	HasBroker      bool
	SenderIsBroker bool
	OriginalSender utils.Address
	FinalRecipient utils.Address
	RawTxHash      []byte
	RWSetTx 	*tee_types.RWSetTx
}

func (tx *Transaction) PrintTx() string {
	vals := []interface{}{
		tx.Sender[:],
		tx.Recipient[:],
		tx.Value,
		string(tx.TxHash[:]),
	}
	res := fmt.Sprintf("%v\n", vals)
	return res
}

// Encode transaction for storing
func (tx *Transaction) Encode() []byte {
	var buff bytes.Buffer

	enc := gob.NewEncoder(&buff)
	err := enc.Encode(tx)
	if err != nil {
		log.Panic(err)
	}

	return buff.Bytes()
}

// Decode transaction
func DecodeTx(to_decode []byte) *Transaction {
	var tx Transaction

	decoder := gob.NewDecoder(bytes.NewReader(to_decode))
	err := decoder.Decode(&tx)
	if err != nil {
		log.Panic(err)
	}

	return &tx
}

// new a transaction
func NewTransaction(rawTx *types.Transaction) *Transaction {
	// to=nil 的合约部署交易没有接收方；Recipient 置空串，
	// 共识分类（pbftInside_module）对空 Recipient 走本地执行分支。
	recipient := ""
	if rawTx.To() != nil {
		recipient = rawTx.To().Hex()
	}
	tx := &Transaction{
		Sender:    rawTx.From().Hex(),
		Recipient: recipient,
		Nonce:     rawTx.Nonce(),
		Value:    rawTx.Value(),
		Time:      time.Now(),
		RawTx:     rawTx,
	}

	hash := sha256.Sum256(tx.Encode())
	tx.TxHash = hash[:]
	tx.Relayed = false
	tx.SendTee = false
	tx.FinalRecipient = ""
	tx.OriginalSender = ""
	tx.RawTxHash = nil
	tx.HasBroker = false
	tx.SenderIsBroker = false
	return tx
}
