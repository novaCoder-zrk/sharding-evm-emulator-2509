/*
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package main

import (
	"fmt"

	"tee-host/module/partition"
	"tee-host/main/cmd"
	"github.com/spf13/cobra"
)

// ./tee-host start -c config/config.yml
func main() {
	mainCmd := &cobra.Command{Use: "tee-host"}
	mainCmd.AddCommand(cmd.StartCMD())

	partition.GlobalMap = partition.NewPartitionMap()

	// enclave pool 在 start.go 中按本节点角色（master/slave）初始化
	err := mainCmd.Execute()
	if err != nil {
		fmt.Println(err)
	}
}
