package listener

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
)

func StartTCPListener(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen tcp %s: %w", addr, err)
	}
	log.Printf("TCP listening on %s", addr)

	// 接收循环
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			// 退出或临时错误
			if errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) {
				return nil
			}
			log.Printf("accept error: %v", err)
			continue
		}
		go handleConn(ctx, conn)
	}
}


