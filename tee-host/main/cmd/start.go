package cmd

import (
	"tee-host/module/conf"
	"tee-host/module/server/chain_server"
	"tee-host/module/server/enclave_server"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"chainmaker.org/chainmaker/logger/v2"
	"github.com/common-nighthawk/go-figure"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	flagNameOfConfigFilepath          = "config"
	flagNameShortHandOfConfigFilepath = "c"
)

var cliLog *logger.CMLogger

// StartCMD returns the start command for the data server
func StartCMD() *cobra.Command {
	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start the data server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			initLocalConfig(cmd)
			mainStart()
			fmt.Println("tee-host exit")
			return nil
		},
	}
	startAttachFlags(startCmd, []string{flagNameOfConfigFilepath})
	return startCmd
}

func mainStart() {
	cliLog = logger.GetLogger("[START]")

	chainServer, err := chain_server.NewRpcServer()
	if err != nil {
		cliLog.Errorf("chain server init failed, %s", err.Error())
		return
	}

	enclaveServer, err := enclave_server.NewRpcServer()
	if err != nil {
		cliLog.Errorf("enclave server init failed, %s", err.Error())
		return
	}
	// new an error channel to receive errors
	errorC := make(chan error, 1)
	// TODO：server 中提供计算存储服务 暂时不实现
	// server.InitServer(errorC)

	// start rpc server and listen in another go routine
	err = chainServer.Start()
	if err != nil {
		errorC <- err
	}

	err = enclaveServer.Start()
	if err != nil {
		errorC <- err
	}

	cliLog.Infof(logo())
	go handleExitSignal(errorC)

	err = <-errorC
	if err != nil {
		cliLog.Error("server encounters error ", err)
	}
	chainServer.Stop()
	enclaveServer.Stop()
	cliLog.Info("All is stopped!")
}

func startAttachFlags(cmd *cobra.Command, flagNames []string) {
	// 获取预定义的flag集合
	flags := startFlagSet()
	// 获取当前命令的flag集合
	cmdFlags := cmd.Flags()

	// 遍历所有需要附加的flag名称
	for _, flagName := range flagNames {
		// 从预定义集合中查找flag
		if flag := flags.Lookup(flagName); flag != nil {
			// 如果找到，则将该flag添加到命令的flag集合中
			cmdFlags.AddFlag(flag)
		}
	}
}

func startFlagSet() *pflag.FlagSet {
	flags := &pflag.FlagSet{}
	flags.StringVarP(&conf.ConfigFilePath, flagNameOfConfigFilepath, flagNameShortHandOfConfigFilepath,
		conf.ConfigFilePath, "specify config file path, if not set, default use ./tcip_chainmaker.yml")
	return flags
}

func initLocalConfig(cmd *cobra.Command) {
	if err := conf.InitLocalConfig(cmd); err != nil {
		fmt.Println(err)
		os.Exit(0)
	}
}

func handleExitSignal(exitC chan<- error) {
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, syscall.SIGTERM, os.Interrupt, syscall.SIGINT)
	defer signal.Stop(signalChan)

	for sig := range signalChan {
		cliLog.Infof("received exit signal: %d (%s)", sig, sig)
		exitC <- nil
	}
}

func logo() string {
	fig := figure.NewFigure("tee-host", "slant", true)
	s := fig.String()
	fragment := "================================================================================================="

	return fmt.Sprintf("\n%s\n%s%s\n%s\n%s\n%s\n%s\n", fragment, s, fragment,
		conf.CurrentBranch, conf.CurrentCommit, conf.BuildTime)
}
