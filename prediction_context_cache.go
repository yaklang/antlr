package antlr

var BasePredictionContextEMPTY = &PredictionContext{
	cachedHash:  calculateEmptyHash(),
	pcType:      PredictionContextEmpty,
	returnState: BasePredictionContextEmptyReturnState,
}

// PredictionContextCache is Used to cache [PredictionContext] objects. It is used for the shared
// context cash associated with contexts in DFA states. This cache
// can be used for both lexers and parsers.
type PredictionContextCache struct {
	mu    RWMutex
	cache *JMap[*PredictionContext, *PredictionContext, Comparator[*PredictionContext]]
}

func NewPredictionContextCache() *PredictionContextCache {
	return &PredictionContextCache{
		cache: NewJMap[*PredictionContext, *PredictionContext, Comparator[*PredictionContext]](pContextEqInst, PredictionContextCacheCollection, "NewPredictionContextCache()"),
	}
}

// Add a context to the cache and return it. If the context already exists,
// return that one instead and do not add a new context to the cache.
// Protect shared cache from unsafe thread access.
func (p *PredictionContextCache) add(ctx *PredictionContext) *PredictionContext {
	if ctx.isEmpty() {
		return BasePredictionContextEMPTY
	}

	p.mu.RLock()
	existing, present := p.cache.Get(ctx)
	p.mu.RUnlock()
	if present {
		return existing
	}

	p.mu.Lock()
	existing, present = p.cache.Get(ctx)
	if present {
		p.mu.Unlock()
		return existing
	}
	p.cache.Put(ctx, ctx)
	p.mu.Unlock()
	return ctx
}

func (p *PredictionContextCache) Get(ctx *PredictionContext) (*PredictionContext, bool) {
	p.mu.RLock()
	pc, exists := p.cache.Get(ctx)
	p.mu.RUnlock()
	return pc, exists
}

func (p *PredictionContextCache) length() int {
	p.mu.RLock()
	n := p.cache.Len()
	p.mu.RUnlock()
	return n
}

func (p *PredictionContextCache) Clear() {
	p.mu.Lock()
	p.cache.Clear()
	p.mu.Unlock()
}
