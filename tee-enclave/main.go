package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ethereum/go-ethereum/core/request"
	"tee-enclave/attestation"
	"tee-enclave/conf"
	"tee-enclave/server"
	"tee-enclave/signer"
)

func main() {
	// 读取配置文件，决定监听方式（tcp / vsock）
	cfgPath := flag.String("c", "./config/config.yml", "config file path")
	// 可选 flag 覆盖：便于一条命令起一个 pool 成员（enclave pool 多实例部署）。
	// 不传则走 -c 配置文件。执行行为不变，仅覆盖监听/回连地址。
	listenOverride := flag.String("listen", "", "override tcp_listen (e.g. 0.0.0.0:50052)")
	hostOverride := flag.String("host", "", "override host_tcp (e.g. 127.0.0.1:5006)")
	flag.Parse()

	if err := conf.Load(*cfgPath); err != nil {
		fmt.Printf("load config failed, %s\n", err.Error())
		return
	}
	if *listenOverride != "" {
		conf.Config.TcpListen = *listenOverride
	}
	if *hostOverride != "" {
		conf.Config.HostTcp = *hostOverride
	}
	fmt.Printf("enclave config loaded: mode=%s tcp_listen=%s vsock_port=%d host_tcp=%s\n",
		conf.Config.Mode, conf.Config.TcpListen, conf.Config.VsockPort, conf.Config.HostTcp)

	// 按配置注入 enclave→host 取状态的后端（tcp/vsock）；
	// verify_merkle=true 时读取携带 Merkle proof 并在 enclave 内验证（论文 §IV-B2）。
	switch conf.Config.Mode {
	case "vsock":
		request.SetBackend(&request.VsockBackend{CID: conf.Config.HostVsockCID, Port: conf.Config.HostVsockPort,
			VerifyMerkle: conf.Config.VerifyMerkle})
		fmt.Printf("request backend: vsock cid=%d port=%d verify_merkle=%v\n",
			conf.Config.HostVsockCID, conf.Config.HostVsockPort, conf.Config.VerifyMerkle)
	default:
		request.SetBackend(&request.TcpBackend{Addr: conf.Config.HostTcp, VerifyMerkle: conf.Config.VerifyMerkle})
		fmt.Printf("request backend: tcp %s verify_merkle=%v\n", conf.Config.HostTcp, conf.Config.VerifyMerkle)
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

	// 生成远程证明 ρ（DCAP v3 quote；provider=sim 时为占位证明），其 report
	// data 绑定上述签名公钥 pk_o；写出后由注册流程（demotool -quotes 目录）
	// 读取并上链，经链上 AutomataDcapV3Attestation 合约验证。
	// 生成失败不阻断 enclave 启动（演示路径默认 sim 占位证明）。
	{
		ac := conf.Config.Attestation
		var provider attestation.Provider
		if ac.Provider == "file" {
			provider = &attestation.FileQuoteProvider{Path: ac.QuoteFile}
		} else {
			provider = &attestation.SimQuoteProvider{EnclaveID: ac.EnclaveID}
		}
		if att, err := attestation.Generate(provider, pub); err != nil {
			fmt.Printf("attestation generate failed: %s (continue without quote output)\n", err.Error())
		} else if ac.QuoteOut != "" {
			if err := attestation.SaveToFile(ac.QuoteOut, att); err != nil {
				fmt.Printf("attestation write %s failed: %s\n", ac.QuoteOut, err.Error())
			} else {
				fmt.Printf("attestation (provider=%s) written to %s\n", ac.Provider, ac.QuoteOut)
			}
		}
	}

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
