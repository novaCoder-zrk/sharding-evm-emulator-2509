/*
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package main

import (
	"fmt"

	"tee-host/module/block_pool"
	"tee-host/module/partition"
	"tee-host/main/cmd"
	"github.com/spf13/cobra"
)

// ./tcip-chainmaker start -c tcip-chainmaker.yml
func main() {
	mainCmd := &cobra.Command{Use: "tee-host"}
	mainCmd.AddCommand(cmd.StartCMD())

	partition.GlobalMap = partition.NewPartitionMap()

	// 初始化区块池：2 个 worker，缓冲 64 个区块
	block_pool.GlobalBlockPool = block_pool.NewBlockPool(2, 64)

	err := mainCmd.Execute()
	if err != nil {
		fmt.Println(err)
	}
}
