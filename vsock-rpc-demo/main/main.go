/*
Copyright (C) THL A29 Limited, a Tencent company. All rights reserved.
SPDX-License-Identifier: Apache-2.0
*/

package main

import (
	"fmt"

	"vsock-rpc/main/cmd"
	"github.com/spf13/cobra"
)

// ./tcip-chainmaker start -c tcip-chainmaker.yml
func main() {
	mainCmd := &cobra.Command{Use: "vosock-rpc"}
	mainCmd.AddCommand(cmd.StartCMD())

	err := mainCmd.Execute()
	if err != nil {
		fmt.Println(err)
	}
}
