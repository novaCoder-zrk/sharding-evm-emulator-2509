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

// ./tcip-chainmaker start -c tcip-chainmaker.yml
func main() {
	mainCmd := &cobra.Command{Use: "tee-host"}
	mainCmd.AddCommand(cmd.StartCMD())

	partition.GlobalMap = partition.NewPartitionMap()

	err := mainCmd.Execute()
	if err != nil {
		fmt.Println(err)
	}
}
