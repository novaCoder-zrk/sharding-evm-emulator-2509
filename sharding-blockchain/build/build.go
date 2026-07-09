package build

import (
	"blockEmulator/consensus_shard/pbft_all"
	"blockEmulator/networks"
	"blockEmulator/params"
	"blockEmulator/rpc_server"
	"blockEmulator/supervisor"
	"log"
	"time"
)

func initConfig(nid, nnm, sid, snm uint64) *params.ChainConfig {
	// Read the contents of ipTable.json
	ipMap := readIpTable("./ipTable.json")
	params.IPmap_nodeTable = ipMap
	params.SupervisorAddr = params.IPmap_nodeTable[params.SupervisorShard][0]

	// check the correctness of params
	if len(ipMap)-1 < int(snm) {
		log.Panicf("Input ShardNumber = %d, but only %d shards in ipTable.json.\n", snm, len(ipMap)-1)
	}
	for shardID := 0; shardID < len(ipMap)-1; shardID++ {
		if len(ipMap[uint64(shardID)]) < int(nnm) {
			log.Panicf("Input NodeNumber = %d, but only %d nodes in Shard %d.\n", nnm, len(ipMap[uint64(shardID)]), shardID)
		}
	}

	params.NodesInShard = int(nnm)
	params.ShardNum = int(snm)
	params.ShardID = int(sid) // 供 SendBlockTxsToTee 填入 TxsRequest.shard_id，tee-host 据此回推 RWSetTx 到源分片

	// init the network layer
	networks.InitNetworkTools()

	pcc := &params.ChainConfig{
		ChainID:        sid,
		NodeID:         nid,
		ShardID:        sid,
		Nodes_perShard: uint64(params.NodesInShard),
		ShardNums:      snm,
		BlockSize:      uint64(params.MaxBlockSize_global),
		BlockInterval:  uint64(params.Block_Interval),
		InjectSpeed:    uint64(params.InjectSpeed),
	}
	return pcc
}

func BuildSupervisor(nnm, snm uint64) {
	var measureMod []string
	measureMod = params.MeasureRelayMod
	measureMod = append(measureMod, "Tx_Details")
	lsn := new(supervisor.Supervisor)
	lsn.NewSupervisor(params.SupervisorAddr, initConfig(123, nnm, 123, snm), "Relay", measureMod...)
	go lsn.TcpListen()
	time.Sleep(5000 * time.Millisecond)
	lsn.SupervisorTxHandling()
}

func BuildNewPbftNode(nid, nnm, sid, snm uint64) {

	worker := pbft_all.NewPbftNode(sid, nid, initConfig(nid, nnm, sid, snm), "Relay")
	go worker.TcpListen()

	// 启动分片查询 rpc_server：仅每个分片的 node0 提供（状态经 PBFT 复制，副本一致）。
	// 端口 = 12886 + shardID，与 tee-host config.yml 的 shard_endpoints 对齐。
	// 必须在 worker.Propose()（阻塞）之前启动；GlobalChain 已在 NewPbftNode 内赋值。
	if nid == 0 {
		querySrv, err := rpc_server.NewRpcServer(12886 + int(sid))
		if err != nil {
			log.Panicf("new query rpc server (shard %d) failed: %v", sid, err)
		}
		go func() {
			if err := querySrv.Start(); err != nil {
				log.Panicf("query rpc server (shard %d) start failed: %v", sid, err)
			}
		}()
	}

	worker.Propose()
}
