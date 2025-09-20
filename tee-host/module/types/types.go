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
	ReadSet []State `json:"read_set"`
	WriteSet []State `json:"write_set"`
	Accounts []Account `json:"accounts"`
	Sign []byte `json:"sign"`
}