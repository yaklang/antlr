package antlr

import "unsafe"

const (
	simPrecedenceSuppressed = uint32(1 << 31)
	simNonGreedy            = uint32(1 << 30)
	simOuterMask            = simNonGreedy - 1
)

type simConfig struct {
	state int32
	ctxID pcID
	alt   uint16
	semID uint16
	outer int32
}

var _ [16]byte = [unsafe.Sizeof(simConfig{})]byte{}

func (c simConfig) reachesOuter() uint32 {
	return uint32(c.outer) & simOuterMask
}

func (c *simConfig) advanceOuter() {
	if c.reachesOuter() < simOuterMask {
		c.outer++
	}
}

func (c simConfig) suppressesPrecedence() bool {
	return uint32(c.outer)&simPrecedenceSuppressed != 0
}

func (c simConfig) lookupHash() uint32 {
	return pcMix((uint32(c.state)*31+uint32(c.alt))*31 + uint32(c.semID))
}

func (c simConfig) sameKey(other simConfig) bool {
	return c.state == other.state && c.alt == other.alt && c.semID == other.semID
}

func checkedSimAlt(alt int) uint16 {
	if alt != int(uint16(alt)) {
		panic("ANTLR simulation alternative exceeds uint16")
	}
	return uint16(alt)
}

// Semantic contexts are interned per ATN so a DFA keeps stable IDs across
// predictions. Zero is the common case and requires neither a lookup nor a
// lock. Composite contexts are compared with the public semantic equality.
type simSemantics struct {
	mu      Mutex
	entries scalarPages[SemanticContext]
	byHash  map[int][]uint16
}

const maxSimSemantics = 1<<16 - 1

func (s *simSemantics) intern(ctx SemanticContext) uint16 {
	if ctx == SemanticContextNone {
		return 0
	}
	hash := ctx.Hash()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.internLocked(ctx, hash)
}

func (s *simSemantics) lookup(ctx SemanticContext, hash int) uint16 {
	for _, id := range s.byHash[hash] {
		if ctx.Equals(s.get(id)) {
			return id
		}
	}
	return 0
}

func (s *simSemantics) internLocked(ctx SemanticContext, hash int) uint16 {
	if id := s.lookup(ctx, hash); id != 0 {
		return id
	}
	if s.entries.length >= maxSimSemantics {
		panic("ANTLR simulation semantic context exceeds uint16")
	}
	id := uint16(s.entries.append(ctx) + 1)
	if s.byHash == nil {
		s.byHash = make(map[int][]uint16)
	}
	s.byHash[hash] = append(s.byHash[hash], id)
	return id
}

func (s *simSemantics) get(id uint16) SemanticContext {
	if id == 0 {
		return SemanticContextNone
	}
	return s.entries.get(uint32(id) - 1)
}

type simConfigSet struct {
	configs              []simConfig
	lookup               []atnConfigLookupSlot
	fullCtx              bool
	hasSemanticContext   bool
	dipsIntoOuterContext bool
	uniqueAlt            int
}

func (s *simConfigSet) reset(fullCtx bool) {
	s.configs = s.configs[:0]
	s.lookup = s.lookup[:0]
	s.fullCtx = fullCtx
	s.hasSemanticContext = false
	s.dipsIntoOuterContext = false
	s.uniqueAlt = ATNInvalidAltNumber
}

func (s *simConfigSet) rebuild(size int) {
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

func (s *simConfigSet) add(config simConfig, arena *pcArena) {
	s.hasSemanticContext = s.hasSemanticContext || config.semID != 0
	s.dipsIntoOuterContext = s.dipsIntoOuterContext || config.reachesOuter() != 0
	if len(s.lookup) == 0 {
		for i := range s.configs {
			if s.configs[i].sameKey(config) {
				s.merge(i, config, arena)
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
			s.merge(int(entry.idx-1), config, arena)
			return
		}
	}
}

func (s *simConfigSet) merge(i int, config simConfig, arena *pcArena) {
	existing := &s.configs[i]
	existing.ctxID = arena.merge(existing.ctxID, config.ctxID, !s.fullCtx)
	flags := uint32(existing.outer|config.outer) &^ simOuterMask
	existing.outer = int32(flags | uint32(max(int(existing.reachesOuter()), int(config.reachesOuter()))))
}

func (c simConfig) materialize(atn *ATN, context *PredictionContext) ATNConfig {
	return ATNConfig{
		state: atn.states[c.state], context: context, alt: int(c.alt),
		semanticContext: atn.simSemantics.get(c.semID), cType: parserConfig,
		reachesIntoOuterContext: int(c.reachesOuter()), precedenceFilterSuppressed: c.suppressesPrecedence(),
		passedThroughNonGreedyDecision: uint32(c.outer)&simNonGreedy != 0,
	}
}

func (s *simConfigSet) alts() *BitSet {
	alts := NewBitSet()
	for _, config := range s.configs {
		alts.add(int(config.alt))
	}
	return alts
}

func (s *simConfigSet) equal(other *simConfigSet) bool {
	if s == other {
		return true
	}
	if len(s.configs) != len(other.configs) || s.dfaFlags() != other.dfaFlags() || s.uniqueAlt != other.uniqueAlt {
		return false
	}
	for i, c := range s.configs {
		d := other.configs[i]
		if !c.sameKey(d) || c.ctxID != d.ctxID || c.suppressesPrecedence() != d.suppressesPrecedence() {
			return false
		}
	}
	return true
}

func (s *simConfigSet) hash(atn *ATN, arena *pcArena) int {
	hash := 1
	for _, config := range s.configs {
		h := murmurInit(7)
		h = murmurUpdate(h, int(config.state))
		h = murmurUpdate(h, int(config.alt))
		h = murmurUpdate(h, arena.hash(config.ctxID))
		h = murmurUpdate(h, atn.simSemantics.get(config.semID).Hash())
		hash = 31*hash + murmurFinish(h, 4)
	}
	return hash
}

func (a *pcArena) materialize(id pcID, memo map[pcID]*PredictionContext) *PredictionContext {
	switch id {
	case pcNilID:
		return nil
	case pcEmptyID:
		return BasePredictionContextEMPTY
	}
	if ctx := memo[id]; ctx != nil {
		return ctx
	}
	var ctx *PredictionContext
	if id&pcArrayBit == 0 {
		node := a.singletons[id-1]
		ctx = NewBaseSingletonPredictionContext(a.materialize(node.parent, memo), int(node.returnState))
	} else {
		node := a.arrays[id&^pcArrayBit]
		parents := make([]*PredictionContext, node.length)
		states := make([]int, node.length)
		for i := range parents {
			parents[i], states[i] = a.materialize(a.parent(id, i), memo), a.returnState(id, i)
		}
		ctx = NewArrayPredictionContext(parents, states)
	}
	memo[id] = ctx
	return ctx
}

func (p *ParserATNSimulator) dfaConfigs(state *DFAState) *simConfigSet {
	arena := &p.scratch.pcArena
	span := &state.parserConfigs
	if span.store != nil {
		set := p.allocTransientConfigSet(span.flags&dfaFullContext != 0, nil, nil)
		set.hasSemanticContext = span.flags&dfaHasSemantics != 0
		set.dipsIntoOuterContext = span.flags&dfaDipsOuter != 0
		for _, config := range span.configs() {
			config.ctxID = arena.importShared(span.contexts, config.ctxID)
			set.configs = append(set.configs, config)
		}
		return set
	}
	legacy := state.configs
	set := p.allocTransientConfigSet(legacy.fullCtx, nil, nil)
	for i := range legacy.configs {
		c := legacy.configAt(i)
		config := simConfig{
			state: int32(c.state.GetStateNumber()), alt: checkedSimAlt(c.alt),
			semID: p.atn.simSemantics.intern(c.semanticContext), ctxID: c.contextID(arena),
			outer: int32(min(max(c.reachesIntoOuterContext, 0), int(simOuterMask))),
		}
		if c.precedenceFilterSuppressed {
			config.outer = int32(uint32(config.outer) | simPrecedenceSuppressed)
		}
		if c.passedThroughNonGreedyDecision {
			config.outer = int32(uint32(config.outer) | simNonGreedy)
		}
		set.add(config, arena)
	}
	return set
}

func (p *ParserATNSimulator) isRuleStop(state int32) bool {
	if p.flat != nil {
		return p.flat.flatStates[state].stateType == ATNStateRuleStop
	}
	_, stop := p.atn.states[state].(*RuleStopState)
	return stop
}

func (p *ParserATNSimulator) isEpsilonOnly(state int32) bool {
	if p.flat != nil {
		return p.flat.flatStates[state].flags&flatEpsilonOnly != 0
	}
	return p.atn.states[state].GetEpsilonOnlyTransitions()
}

func (p *ParserATNSimulator) allRuleStops(configs *simConfigSet) bool {
	for _, config := range configs.configs {
		if !p.isRuleStop(config.state) {
			return false
		}
	}
	return true
}

func (p *ParserATNSimulator) hasRuleStop(configs *simConfigSet) bool {
	for _, config := range configs.configs {
		if p.isRuleStop(config.state) {
			return true
		}
	}
	return false
}

// Exact ambiguity needs the complete alternative sets for each state and
// context. The common SLL and LL modes only need minimums and counts.
func (p *ParserATNSimulator) debugAltSubsets(configs *simConfigSet) []*BitSet {
	type key struct {
		state int32
		ctxID pcID
	}
	sets := make(map[key]*BitSet)
	var subsets []*BitSet
	for _, c := range configs.configs {
		k := key{c.state, c.ctxID}
		alts := sets[k]
		if alts == nil {
			alts = NewBitSet()
			sets[k] = alts
			subsets = append(subsets, alts)
		}
		alts.add(int(c.alt))
	}
	return subsets
}

func (p *ParserATNSimulator) exactAmbiguousAlt(configs *simConfigSet) int {
	subsets := p.debugAltSubsets(configs)
	if PredictionModeallSubsetsConflict(subsets) && PredictionModeallSubsetsEqual(subsets) {
		return PredictionModegetSingleViableAlt(subsets)
	}
	return ATNInvalidAltNumber
}
