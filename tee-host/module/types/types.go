package types


type State struct {
	Addr string `json:"addr"`
	Key  string `json:"key"`
	Value string `json:"value"`
}

type Account struct {
	Addr string `json:"addr"`
	Balance string `json:"balance"`
	Nonce uint64 `json:"nonce"`
	CodeHash []byte `json:"code_hash"`
}



type RWSetTx struct {
	// TxHash 原始交易 hash，由 TEE 写入，作为 rwset ↔ 原始 tx 的唯一索引。
	// 在签名前写入，故被纳入 TEE 签名数据，源链可校验其未被篡改。
	TxHash   []byte   `json:"tx_hash"`
	ReadSet  []State  `json:"read_set"`
	WriteSet []State  `json:"write_set"`
	Accounts []Account `json:"accounts"`
	// Deps 本 tx 依赖的 tx hash 列表：块内执行时，本 tx 读到了某先前 tx 写入的 state
	// （命中 enclave 持久 StateDB 的 dirtyStorage），则该先前 tx 是本 tx 的依赖。
	// 链侧据此做级联回滚：任一依赖 tx 回滚，本 tx 也须回滚。
	Deps     [][]byte `json:"deps"`
	// BlockID 标识本 RWSetTx 所属源区块：同源块所有 RWSetTx 共享。目标分片据此做
	// block-aware 共享锁（同块共 state 共享一把锁，跨块排他）。TEE 按本批 txHash 集合的
	// sha256 生成，全局唯一，无需 blockNumber/shard 透传。签名前写入，纳入签名数据。
	BlockID  string   `json:"block_id"`
	// TxIdx 本 tx 在源块内的执行序（TEE 顺序执行下标）。目标分片据此做 lastApplied 跳过：
	// 仅 TxIdx > state.lastAppliedTxIdx 的写才落值，保证同块多写者按执行序覆盖、最终值=最后已提交写者。
	TxIdx    int      `json:"tx_idx"`
	Sign     []byte   `json:"sign"`
}