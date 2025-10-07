package listener

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	// "tee-enclave/evm"
	// "time"
	"github.com/ethereum/go-ethereum/core/types"
	// "github.com/ethereum/go-ethereum/core"

)


type MessageType string

const (
	Tx        MessageType = "tx"
	State     MessageType = "state"
	Ping 	  MessageType = "ping"
)


type Message struct {
	Type    string          `json:"type"`             // "tx" | "ping" | ...
	TxHash  string          `json:"txhash"`           // 可选：请求标识
	Data    []byte        	`json:"data"`   // 可选：原始数据
}


func handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	remote := conn.RemoteAddr().String()
	log.Printf("new connection from %s", remote)

	sc := bufio.NewScanner(conn)
	// 放大默认缓冲，支持较长 JSON 行
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 10*1024*1024)

	for {
		select {
		case <-ctx.Done():
			log.Printf("closing connection of %s due to context cancel", remote)
			return
		default:
		}

		if !sc.Scan() {
			if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
				log.Printf("scan error from %s: %v", remote, err)
			}
			return
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}

		var msg Message
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			log.Printf("invalid message from %s: %v", remote, err)
			continue
		}

		switch strings.ToLower(msg.Type) {
			case "tx":
				log.Printf("received tx message from %s: %s", remote, msg.TxHash)
				log.Printf("tx data size: %d bytes", len(msg.Data))
				var tx types.Transaction
    			err := tx.UnmarshalBinary(msg.Data)
				if err != nil {
					log.Printf("failed to unmarshal tx: %v", err)
					continue
				}

				log.Printf("received tx %s from %s", tx.Hash().Hex(), remote)
				res := "received tx " + tx.Hash().Hex() + "\n"
				conn.Write([]byte(res))
				
			case "state":
				conn.Write([]byte("State from Host"))
			default:
				conn.Write([]byte("Ping from Host"))
		}
	}
}

// 这里设计成什么样子？
// func ProcessTx(tx types.Transaction){
// 	log.Printf("Processing tx %s in enclave", tx.Hash().Hex())
// 	evm_engine, err := evm.BuilEVM()
// 	if err != nil {
// 		log.Printf("failed to build EVM: %v", err)
// 		return
// 	}

// 	var (
// 		txIndex = 0
// 		gaspool     = new(gethCore.GasPool)
// 		blockHash   = common.Hash{0x13, 0x37}
// 		gasUsed     = uint64(0)
// 		receipts    = make(types.Receipts, 0)
// 		signer      = new(types.Signer)
// 	)
// 	gaspool.AddGas(10000000)
// 	msg, err := core.TransactionToMessage(tx, *signer, one, senderIn, receiverIn)

// }