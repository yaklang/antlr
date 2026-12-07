package antlr

type lexerSimConfig struct {
	state     int32
	ctxID     pcID
	alt       uint32
	nonGreedy bool
	executor  *LexerActionExecutor
}

func (c lexerSimConfig) sameKey(other lexerSimConfig) bool {
	return c.state == other.state && c.ctxID == other.ctxID && c.alt == other.alt &&
		c.nonGreedy == other.nonGreedy &&
		(c.executor == other.executor || c.executor != nil && c.executor.Equals(other.executor))
}

func (c lexerSimConfig) hash(contextHash, semanticHash int) int {
	nonGreedy := 0
	if c.nonGreedy {
		nonGreedy = 1
	}
	h := murmurInit(7)
	h = murmurUpdate(h, int(c.state))
	h = murmurUpdate(h, int(c.alt))
	h = murmurUpdate(h, contextHash)
	h = murmurUpdate(h, semanticHash)
	h = murmurUpdate(h, nonGreedy)
	h = murmurUpdate(h, c.executor.Hash())
	return murmurFinish(h, 6)
}

func (c lexerSimConfig) lookupHash() uint32 {
	return pcMix(((uint32(c.state)*31+c.alt)*31+c.ctxID)*31 + uint32(c.executor.Hash()))
}

type lexerSimConfigSet struct {
	configs   []lexerSimConfig
	lookup    []atnConfigLookupSlot
	predicate bool
}

func (s *lexerSimConfigSet) reset() {
	clear(s.configs)
	s.configs = s.configs[:0]
	s.lookup = s.lookup[:0]
	s.predicate = false
}

func (s *lexerSimConfigSet) rebuild(size int) {
	if cap(s.lookup) < size {
		s.lookup = make([]atnConfigLookupSlot, size)
	} else {
		s.lookup = s.lookup[:size]
		clear(s.lookup)
	}
	mask := uint32(size - 1)
	for i, config := range s.configs {
		hash := config.lookupHash()
		slot := hash & mask
		for s.lookup[slot].idx != 0 {
			slot = (slot + 1) & mask
		}
		s.lookup[slot] = atnConfigLookupSlot{idx: int32(i + 1), hash: hash}
	}
}

func (s *lexerSimConfigSet) add(config lexerSimConfig) {
	if len(s.lookup) == 0 {
		for _, existing := range s.configs {
			if existing.sameKey(config) {
				return
			}
		}
		s.configs = append(s.configs, config)
		if len(s.configs) > atnConfigInlineLookupCap {
			s.rebuild(16)
		}
		return
	}
	hash := config.lookupHash()
	mask := uint32(len(s.lookup) - 1)
	for slot := hash & mask; ; slot = (slot + 1) & mask {
		entry := s.lookup[slot]
		if entry.idx == 0 {
			s.configs = append(s.configs, config)
			s.lookup[slot] = atnConfigLookupSlot{idx: int32(len(s.configs)), hash: hash}
			if len(s.configs)*10 >= len(s.lookup)*7 {
				s.rebuild(len(s.lookup) * 2)
			}
			return
		}
		if entry.hash == hash && s.configs[entry.idx-1].sameKey(config) {
			return
		}
	}
}

type lexerSimScratch struct {
	set   lexerSimConfigSet
	arena pcArena
}

type dfaLexerConfigs struct {
	configs  []lexerSimConfig
	contexts *pcStore
	atn      *ATN
}

func (c lexerSimConfig) materialize(atn *ATN, context *PredictionContext) ATNConfig {
	return ATNConfig{
		state: atn.states[c.state], context: context, alt: int(c.alt),
		semanticContext: SemanticContextNone, cType: lexerConfig,
		lexerActionExecutor: c.executor, passedThroughNonGreedyDecision: c.nonGreedy,
	}
}

func (span *dfaLexerConfigs) materialize(hash int) *ATNConfigSet {
	s := newMaterializedSet(len(span.configs))
	s.cachedHash, s.hashCached, s.readOnly, s.ordered = hash, true, true, true
	memo := make(map[pcID]*PredictionContext)
	for i, config := range span.configs {
		s.configs[i] = config.materialize(span.atn, span.contexts.materialize(config.ctxID, memo))
	}
	return s
}

func (l *LexerATNSimulator) beginConfigs() *lexerSimConfigSet {
	l.flat = l.atn.flat.Load()
	if l.scratch == nil {
		l.scratch = new(lexerSimScratch)
	}
	if l.scratch.arena.atWatermark() {
		l.scratch.arena.reset()
	}
	l.scratch.set.reset()
	return &l.scratch.set
}

func (l *LexerATNSimulator) ruleStop(state int32) bool {
	if l.flat != nil {
		return l.flat.flatStates[state].stateType == ATNStateRuleStop
	}
	_, stop := l.atn.states[state].(*RuleStopState)
	return stop
}

func (l *LexerATNSimulator) moveConfig(config lexerSimConfig, state int32) lexerSimConfig {
	config.state = state
	if !config.nonGreedy {
		if l.flat != nil {
			config.nonGreedy = l.flat.flatStates[state].flags&flatNonGreedy != 0
		} else if decision, ok := l.atn.states[state].(DecisionState); ok {
			config.nonGreedy = decision.getNonGreedy()
		}
	}
	return config
}
