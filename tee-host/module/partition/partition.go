package partition
import (
	"sync"
)


type PartitionMap struct {
	Address2Sahrd map[string]string 
	mutex 	   sync.RWMutex
}

var GlobalMap *PartitionMap

func NewPartitionMap() *PartitionMap {
	pmap := &PartitionMap{
		Address2Sahrd: make(map[string]string),
		mutex: sync.RWMutex{},
	}

	return pmap
}


func (p *PartitionMap) AddPartition(address string, shardIP string) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	p.Address2Sahrd[address] = shardIP
}

func (p *PartitionMap) GetPartition(address string) (string, bool) {
	p.mutex.RLock()
	defer p.mutex.RUnlock()
	shardIP, ok := p.Address2Sahrd[address]
	return shardIP, ok
}

func (p *PartitionMap) DelPartition(address string) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	delete(p.Address2Sahrd, address)
}