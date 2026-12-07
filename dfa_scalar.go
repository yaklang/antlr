package antlr

const (
	dfaFullContext uint8 = 1 << iota
	dfaHasSemantics
	dfaDipsOuter
)

type dfaConfigStore struct {
	atn             *ATN
	privateContexts *pcStore
	pages           scalarPages[simConfig]
	page            uint32
	used            int
}

// Each state names a disjoint span in an immutable portion of a configuration
// page. Holding its store makes the span valid even after DFA.Clear.
type dfaParserConfigSpan struct {
	store           *dfaConfigStore
	contexts        *pcStore
	conflictingAlts *BitSet
	page, offset    uint32
	length          uint32
	uniqueAlt       uint16
	flags           uint8
}

func (span *dfaParserConfigSpan) configs() []simConfig {
	return span.store.pages.page(span.page)[span.offset : span.offset+span.length]
}

func (s *dfaConfigStore) append(span *dfaParserConfigSpan, configs []simConfig, arena *pcArena, cache *PredictionContextCache) {
	var page []simConfig
	if s.pages.capacity != 0 {
		page = s.pages.page(s.page)
		if len(configs) > len(page)-s.used {
			s.page++
			page = nil
		}
	}
	if page == nil {
		// A decision that sees only a few inputs needs very little room.
		size := max(len(configs), 32<<min(int(s.page), 5))
		page = s.pages.ensurePage(s.page, size)
		s.used = 0
	}
	end := s.used + len(configs)
	out := page[s.used:end]
	span.store, span.page, span.offset, span.length = s, s.page, uint32(s.used), uint32(len(configs))
	s.used = end
	if cache != nil {
		span.contexts = cache.scalarStore()
	} else {
		if s.privateContexts == nil {
			s.privateContexts = new(pcStore)
		}
		span.contexts = s.privateContexts
	}
	span.contexts.mu.Lock()
	for i, config := range configs {
		config.ctxID = arena.publishShared(span.contexts, config.ctxID)
		out[i] = config
	}
	span.contexts.mu.Unlock()
}

func (s *simConfigSet) dfaFlags() uint8 {
	var flags uint8
	if s.fullCtx {
		flags |= dfaFullContext
	}
	if s.hasSemanticContext {
		flags |= dfaHasSemantics
	}
	if s.dipsIntoOuterContext {
		flags |= dfaDipsOuter
	}
	return flags
}

func newMaterializedSet(n int) *ATNConfigSet {
	s := new(ATNConfigSet)
	if n <= len(s.configsBuf) {
		s.configs = s.configsBuf[:n:n]
	} else {
		s.configs = make([]ATNConfig, n)
	}
	return s
}

func (d *DFAState) configSet() *ATNConfigSet {
	if d.configs != nil {
		return d.configs
	}
	if d.parserConfigs.store != nil {
		span := &d.parserConfigs
		s := newMaterializedSet(int(span.length))
		s.cachedHash, s.hashCached, s.readOnly = d.configHash, true, true
		s.uniqueAlt, s.conflictingAlts = int(span.uniqueAlt), span.conflictingAlts
		s.fullCtx = span.flags&dfaFullContext != 0
		s.hasSemanticContext = span.flags&dfaHasSemantics != 0
		s.dipsIntoOuterContext = span.flags&dfaDipsOuter != 0
		memo := make(map[pcID]*PredictionContext)
		for i, config := range span.configs() {
			s.configs[i] = config.materialize(span.store.atn, span.contexts.materialize(config.ctxID, memo))
		}
		return s
	}
	if d.lexerConfigs != nil {
		return d.lexerConfigs.materialize(d.configHash)
	}
	return nil
}

func (d *DFAState) hasSemanticContext() bool {
	if d.configs != nil {
		return d.configs.hasSemanticContext
	}
	return d.parserConfigs.flags&dfaHasSemantics != 0
}

func (d *DFAState) conflictingAlts() *BitSet {
	if d.configs != nil {
		return d.configs.conflictingAlts
	}
	return d.parserConfigs.conflictingAlts
}

func (d *DFA) cachedState(hash int, equal func(*DFAState) bool) *DFAState {
	if len(d.scalarStates) == 0 {
		return nil
	}
	mask := uint32(len(d.scalarStates) - 1)
	for i := pcMix(uint32(hash)) & mask; ; i = (i + 1) & mask {
		state := d.scalarStates[i]
		if state == nil {
			return nil
		}
		if state.Hash() == hash && equal(state) {
			return state
		}
	}
}

func insertScalarDFAState(slots []*DFAState, state *DFAState) {
	mask := uint32(len(slots) - 1)
	for i := pcMix(uint32(state.Hash())) & mask; ; i = (i + 1) & mask {
		if slots[i] == nil {
			slots[i] = state
			return
		}
	}
}

func (d *DFA) appendScalarState(state *DFAState) {
	if (d.scalarCount+1)*10 >= len(d.scalarStates)*7 {
		old := d.scalarStates
		d.scalarStates = make([]*DFAState, max(16, len(old)*2))
		for _, state := range old {
			if state != nil {
				insertScalarDFAState(d.scalarStates, state)
			}
		}
	}
	state.stateNumber = d.stateCount()
	state.cacheRevision = d.revision.Load()
	insertScalarDFAState(d.scalarStates, state)
	d.scalarCount++
}

func (d *DFA) findParserState(configs *simConfigSet, arena *pcArena, atn *ATN, hash, alt int, conflict bool) *DFAState {
	flags := configs.dfaFlags()
	return d.cachedState(hashDFAConfigs(hash), func(state *DFAState) bool {
		span := &state.parserConfigs
		if span.store == nil || span.store.atn != atn || int(span.uniqueAlt) != alt || (span.conflictingAlts != nil) != conflict ||
			span.flags != flags || int(span.length) != len(configs.configs) {
			return false
		}
		cached := span.configs()
		for i, c := range configs.configs {
			other := cached[i]
			if !c.sameKey(other) || c.suppressesPrecedence() != other.suppressesPrecedence() ||
				c.ctxID != arena.importShared(span.contexts, other.ctxID) {
				return false
			}
		}
		return true
	})
}
