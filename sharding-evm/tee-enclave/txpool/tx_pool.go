package txpool


import (
	"errors"
	"github.com/ethereum/go-ethereum/core/types"
)


type TxPool struct {
	ch chan *types.Transaction
}

var GlobalTxPool *TxPool

func NewTxPool(capacity int) *TxPool {
	if capacity <= 0 {
		capacity = 1024
	}
	return &TxPool{ch: make(chan *types.Transaction, capacity)}
}


func (p *TxPool) Enqueue(tx *types.Transaction) error {
	if p == nil || p.ch == nil {
		return errors.New("txpool not initialized")
	}
	p.ch <- tx
	return nil
}


func (p *TxPool) Dequeue() *types.Transaction {
	return <-p.ch
}