package antlr

import "sync/atomic"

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
}

func NewPredictionContextCache() *PredictionContextCache {
	return &PredictionContextCache{}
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
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.slots) == 0 {
		return nil, false
	}
	entry := p.slots[p.slot(ctx)]
	return entry, entry != nil
}

func (p *PredictionContextCache) length() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.count
}

func (p *PredictionContextCache) Clear() {
	p.mu.Lock()
	p.slots = nil
	p.count = 0
	p.revision.Add(1)
	p.mu.Unlock()
}
