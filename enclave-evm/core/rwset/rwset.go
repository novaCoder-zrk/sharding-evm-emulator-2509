package rwset

import (
	"fmt"
	tee_type "tee-host/module/types"
)

// State 表示一个简单的状态结构，包含地址、键和值

// RWSet 模拟一个状态数据库，用于存储和读取状态
type RWSet struct {
	ReadStore  map[string]tee_type.State // 存储从远程数据库读取的状态
	WriteStore map[string]tee_type.State // 存储本地修改后的状态
	AccountAddrs []string 
}

var GlobalRWset *RWSet

// NewRWSet 创建一个新的 RWSet 实例
func NewRWSet() *RWSet {
	return &RWSet{
		ReadStore:  make(map[string]tee_type.State),
		WriteStore: make(map[string]tee_type.State),
		AccountAddrs: []string{},
	}
}

// Read
func (rw *RWSet) AddReadState(addr, key, value string) {
	stateKey := fmt.Sprintf("%s:%s", addr, key)

	state := tee_type.State{
		Addr:  addr,
		Key:   key,
		Value: value,
	}
	rw.ReadStore[stateKey] = state
}


// Write
func (rw *RWSet) AddWriteState(addr, key, value string) {

	stateKey := fmt.Sprintf("%s:%s", addr, key)
	if _, exists := rw.ReadStore[stateKey]; exists {
		readState := rw.ReadStore[stateKey]
		if readState.Value == value {
			// no need write back
			delete(rw.WriteStore, stateKey)
			return
		}
	}
	state := tee_type.State{
		Addr:  addr,
		Key:   key,
		Value: value,
	}
	rw.WriteStore[stateKey] = state
}

func (rw *RWSet) AddAccountAddr(addr string){
	rw.AccountAddrs = append(rw.AccountAddrs, addr)
}

// func (rw *RWSet) GenReadWriteTx() tee_type.RWSetTx {


// 	return rwTx

// }