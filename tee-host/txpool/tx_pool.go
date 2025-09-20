package txpool


import (
	"errors"
)

type TxData struct {
	Data []byte
}

type TxPool struct {
	ch chan TxData
}

var GlobalTxPool *TxPool

func NewTxPool(capacity int) *TxPool {
	if capacity <= 0 {
		capacity = 1024
	}
	return &TxPool{ch: make(chan TxData, capacity)}
}


func (p *TxPool) Enqueue(tx TxData) error {
	if p == nil || p.ch == nil {
		return errors.New("txpool not initialized")
	}
	p.ch <- tx
	return nil
}


func (p *TxPool) Dequeue() TxData {
	return <-p.ch
}