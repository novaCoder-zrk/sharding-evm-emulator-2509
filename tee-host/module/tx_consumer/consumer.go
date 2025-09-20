package tx_consumer

import (
	"fmt"
	// "time"
	"tee-host/module/request/request_enclave"
	"tee-host/module/request/request_chain"
	"tee-host/txpool" // 替换为实际 txpool 包路径
)

// Consumer 表示消费者
type Consumer struct {
	pool *txpool.TxPool
	stop chan struct{}
}

// NewConsumer 创建消费者
func NewConsumer(pool *txpool.TxPool) *Consumer {
	c := &Consumer{
		pool: pool,
		stop: make(chan struct{}),
	}
	go c.Start()
	return c
}

// Start 启动消费者循环
func (c *Consumer) Start() {
	go func() {
		for {
			select {
			case <-c.stop:
				fmt.Println("consumer stopped")
				return
			default:
				tx := c.pool.Dequeue()
				c.processTx(tx)
			}
		}
	}()
}


func (c *Consumer) Stop() {
	close(c.stop)
}


func (c *Consumer) processTx(tx txpool.TxData) {
	// send to tee-enclave
	rw_tx, err := requst_enclave.PutTXVsock(tx.Data)
	if err != nil {
		fmt.Println("Failed to send tx to enclave:", err)
		return
	}
	fmt.Println("Received RWSet from enclave:", rw_tx)


	request_chain.PutRWTx(rw_tx)

	// 把 r w set 发往 blockchain
}
