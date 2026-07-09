package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ethereum/go-ethereum/core/request"
	"tee-enclave/conf"
	"tee-enclave/server"
	"tee-enclave/signer"
)

func main() {
	// 读取配置文件，决定监听方式（tcp / vsock）
	cfgPath := flag.String("c", "./config/config.yml", "config file path")
	flag.Parse()

	if err := conf.Load(*cfgPath); err != nil {
		fmt.Printf("load config failed, %s\n", err.Error())
		return
	}
	fmt.Printf("enclave config loaded: mode=%s tcp_listen=%s vsock_port=%d\n",
		conf.Config.Mode, conf.Config.TcpListen, conf.Config.VsockPort)

	// 按配置注入 enclave→host 取状态的后端（tcp/vsock）
	switch conf.Config.Mode {
	case "vsock":
		request.SetBackend(&request.VsockBackend{CID: conf.Config.HostVsockCID, Port: conf.Config.HostVsockPort})
		fmt.Printf("request backend: vsock cid=%d port=%d\n", conf.Config.HostVsockCID, conf.Config.HostVsockPort)
	default:
		request.SetBackend(&request.TcpBackend{Addr: conf.Config.HostTcp})
		fmt.Printf("request backend: tcp %s\n", conf.Config.HostTcp)
	}

	priv, pub, err := signer.GenKeyPair()
	if err != nil {
		fmt.Printf("gen key pair failed, %s", err.Error())
		return
	}
	signer.GlobalKeyPair = signer.KeyPair{
		PrivateKey: priv,
		PublicKey:  pub,
	}
	fmt.Println("gen key pair successfully")
	fmt.Printf("public key: %s\n", pub)

	rpcServer, err := server.NewRpcServer()
	if err != nil {
		fmt.Printf("rpc server init failed, %s", err.Error())
		return
	}

	// new an error channel to receive errors
	errorC := make(chan error, 1)

	err = rpcServer.Start()
	if err != nil {
		errorC <- err
	}
	go handleExitSignal(errorC)

	err = <-errorC
	if err != nil {
		fmt.Printf("server encounters error %v\n", err)
	}
	rpcServer.Stop()
	fmt.Printf("All is stopped!")
}

func handleExitSignal(exitC chan<- error) {
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, syscall.SIGTERM, os.Interrupt, syscall.SIGINT)
	defer signal.Stop(signalChan)

	for sig := range signalChan {
		fmt.Printf("received exit signal: %d (%s)", sig, sig)
		exitC <- nil
	}
}
