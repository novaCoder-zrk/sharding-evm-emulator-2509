package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"tee-enclave/server"
	"tee-enclave/signer"
)

func main() {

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
		fmt.Printf("server encounters error ", err)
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