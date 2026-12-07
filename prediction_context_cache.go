package antlr

import (
	"sync/atomic"
	"unsafe"
)

var BasePredictionContextEMPTY = &PredictionContext{
	cachedHash:  calculateEmptyHash(),
	pcType:      PredictionContextEmpty,
	returnState: BasePredictionContextEmptyReturnState,
}

// PredictionContextCache is the shared cache of immutable DFA contexts.
type PredictionContextCache struct {
	mu       RWMutex
	slots    []*PredictionContext
	count    int
	revision atomic.Uint64
	scalar   atomic.Pointer[pcStore]
}

func NewPredictionContextCache() *PredictionContextCache {
	return &PredictionContextCache{}
}

func (p *PredictionContextCache) scalarStore() *pcStore {
	if store := p.scalar.Load(); store != nil {
		return store
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	store := p.scalar.Load()
	if store == nil {
		store = new(pcStore)
		p.scalar.Store(store)
	}
	return store
}

func (p *PredictionContextCache) slot(ctx *PredictionContext) int {
	mask := uint32(len(p.slots) - 1)
	for i := pcMix(uint32(ctx.Hash())) & mask; ; i = (i + 1) & mask {
		entry := p.slots[i]
		if entry == nil || (entry.cachedHash == ctx.cachedHash && ctx.Equals(entry)) {
			return int(i)
		}
	}
}

func (p *PredictionContextCache) add(ctx *PredictionContext) *PredictionContext {
	if ctx.isEmpty() {
		return BasePredictionContextEMPTY
	}
	if existing, ok := p.Get(ctx); ok {
		return existing
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	return p.addPointerLocked(ctx)
}

func (p *PredictionContextCache) addPointerLocked(ctx *PredictionContext) *PredictionContext {
	if len(p.slots) != 0 {
		if existing := p.slots[p.slot(ctx)]; existing != nil {
			return existing
		}
	}
	if (p.count+1)*10 >= len(p.slots)*7 {
		old := p.slots
		p.slots = make([]*PredictionContext, max(16, len(old)*2))
		for _, entry := range old {
			if entry != nil {
				p.slots[p.slot(entry)] = entry
			}
		}
	}
	p.slots[p.slot(ctx)] = ctx
	p.count++
	return ctx
}

func (p *PredictionContextCache) Get(ctx *PredictionContext) (*PredictionContext, bool) {
	if ctx == nil {
		return nil, false
	}
	p.mu.RLock()
	var entry *PredictionContext
	if len(p.slots) != 0 {
		entry = p.slots[p.slot(ctx)]
	}
	p.mu.RUnlock()
	if entry != nil {
		return entry, true
	}
	store := p.scalar.Load()
	if store == nil || ctx.isEmpty() {
		return nil, false
	}
	id, ok := store.findContext(ctx)
	if !ok {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if store != p.scalar.Load() {
		return nil, false
	}
	return store.materializeWith(id, make(map[pcID]*PredictionContext), p.addPointerLocked), true
}

func (p *PredictionContextCache) length() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.count
}

// ApproxBytes estimates the storage for the table and the contexts it interns.
// Shared parent contexts are counted through their own table entries.
func (p *PredictionContextCache) ApproxBytes() int64 {
	if p == nil {
		return 0
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	bytes := int64(unsafe.Sizeof(*p)) +
		int64(cap(p.slots))*int64(unsafe.Sizeof((*PredictionContext)(nil))) +
		int64(p.count)*int64(unsafe.Sizeof(PredictionContext{}))
	for _, ctx := range p.slots {
		if ctx != nil {
			bytes += int64(cap(ctx.parents))*int64(unsafe.Sizeof((*PredictionContext)(nil))) +
				int64(cap(ctx.returnStates))*int64(unsafe.Sizeof(int(0)))
		}
	}
	if store := p.scalar.Load(); store != nil {
		bytes += store.approxBytes()
	}
	return bytes
}

func (p *PredictionContextCache) Clear() {
	p.mu.Lock()
	p.slots = nil
	p.count = 0
	p.scalar.Store(nil)
	p.revision.Add(1)
	p.mu.Unlock()
}
