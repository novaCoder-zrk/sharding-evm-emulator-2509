package main

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"net"
	"time"
	"tee-enclave/listener"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"math/big"
)


// ---- Client ----
type Client struct {
	conn   net.Conn
	enc    *json.Encoder
	sc     *bufio.Scanner
	cancel context.CancelFunc
	cctx   context.Context
}

// NewClient 创建客户端并连接到服务器
func NewClient(ctx context.Context, addr string) (*Client, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}

	// 子上下文，便于控制
	cctx, cancel := context.WithCancel(ctx)

	c := &Client{
		conn:   conn,
		enc:    json.NewEncoder(conn),
		sc:     bufio.NewScanner(conn),
		cancel: cancel,
		cctx:   cctx,
	}

	// 启动一个后台 goroutine 读取响应
	// go c.readLoop(cctx)

	return c, nil
}

// SendMessage 发送一条消息
func (c *Client) SendMessage(msg listener.Message) error {
	return c.enc.Encode(msg)
}

// readLoop 读取服务端响应
func (c *Client) readLoopLine() string{
	for {
		select {
		case <-c.cctx.Done():
			return ""
		default:
			if !c.sc.Scan() {
				if err := c.sc.Err(); err != nil {
					log.Printf("read error: %v", err)
				}
				return ""
			}
			line := c.sc.Text()
			log.Printf("收到响应: %+v", line)
			return line
		}
	}
}

// Close 关闭连接
func (c *Client) Close() {
	c.cancel()
	_ = c.conn.Close()
}


func test_send_tx() {
	
	addr := "localhost:11988"

	ctx := context.Background()
	client, err := NewClient(ctx, addr)
	if err != nil {
		log.Fatalf("连接失败: %v", err)
	}
	defer client.Close()

	var tx types.Transaction
	to := common.HexToAddress("0x7810ac40B03384290f988bBd20158c192B457571")
	from := common.HexToAddress("0xe4cd3d9937d6368564d8ea85f59acf8f5b109957")
	tx = *types.NewTestTransaction(1, &to, big.NewInt(1000), 21000, big.NewInt(1), nil, &from)
	// 序列化交易
	txData, err := tx.MarshalBinary()
	if err != nil {
		log.Fatalf("交易序列化失败: %v", err)
		return
	}

	log.Printf("连接成功，发送测试消息 len: %d   content: %v", len(txData), txData )
	// 例子1: 发送一笔交易
	txMsg := listener.Message{
		Type:  "tx",
		TxHash: "1",
		Data: txData,
	}
	_ = client.SendMessage(txMsg)

	client.readLoopLine()
}


func test_send_() {

}

func main() {


	test_send_tx()
}