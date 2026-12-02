// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"fmt"
)

const (
	atnConfigInlineLookupCap = 6
	atnConfigInlineSliceCap  = 8
	atnConfigArenaChunkSize  = 256
	atnConfigArenaMaxChunks  = 4
)

type atnConfigArena struct {
	chunks   [][]ATNConfig
	chunkIdx int
	offset   int
}

func (a *atnConfigArena) allocCopy(v ATNConfig) *ATNConfig {
	if a.chunkIdx < len(a.chunks) {
		ch := a.chunks[a.chunkIdx]
		if a.offset < len(ch) {
			ptr := &ch[a.offset]
			a.offset++
			*ptr = v
			return ptr
		}
		a.chunkIdx++
		a.offset = 0
		if a.chunkIdx < len(a.chunks) {
			ch = a.chunks[a.chunkIdx]
			ptr := &ch[0]
			a.offset = 1
			*ptr = v
			return ptr
		}
	}
	ch := make([]ATNConfig, atnConfigArenaChunkSize)
	a.chunks = append(a.chunks, ch)
	a.chunkIdx = len(a.chunks) - 1
	a.offset = 1
	ch[0] = v
	return &ch[0]
}

func (a *atnConfigArena) reset() {
	for i := 0; i < len(a.chunks); i++ {
		used := len(a.chunks[i])
		if i == a.chunkIdx {
			used = a.offset
		} else if i > a.chunkIdx {
			break
		}
		if used > 0 {
			clear(a.chunks[i][:used])
		}
	}
	if len(a.chunks) > atnConfigArenaMaxChunks {
		clear(a.chunks[atnConfigArenaMaxChunks:])
		a.chunks = a.chunks[:atnConfigArenaMaxChunks]
	}
	a.chunkIdx = 0
	a.offset = 0
}

type atnConfigLookupSlot struct {
	idx  int32 // 1-based index into configs, 0 = empty
	hash uint32
}

// ATNConfigSet is a specialized set of ATNConfig that tracks information
// about its elements and can combine similar configurations using a
// graph-structured stack.
type ATNConfigSet struct {
	cachedHash int
	hashCached bool

	// configs is the added elements that did not match an existing key
	configs    []*ATNConfig
	configsBuf [atnConfigInlineSliceCap]*ATNConfig

	lookup []atnConfigLookupSlot
	arena  *atnConfigArena

	// TODO: These fields make me pretty uncomfortable, but it is nice to pack up
	// info together because it saves re-computation. Can we track conflicts as they
	// are added to save scanning configs later?
	conflictingAlts *BitSet

	// dipsIntoOuterContext is used by parsers and lexers. In a lexer, it indicates
	// we hit a pred while computing a closure operation. Do not make a DFA state
	// from the ATNConfigSet in this case. TODO: How is this used by parsers?
	dipsIntoOuterContext bool

	// fullCtx is whether it is part of a full context LL prediction. Used to
	// determine how to merge $. It is a wildcard with SLL, but not for an LL
	// context merge.
	fullCtx bool

	// Used in parser and lexer. In lexer, it indicates we hit a pred
	// while computing a closure operation. Don't make a DFA state from this set.
	hasSemanticContext bool

	// readOnly is whether it is read-only. Do not
	// allow any code to manipulate the set if true because DFA states will point at
	// sets and those must not change. It not, protect other fields; conflictingAlts
	// in particular, which is assigned after readOnly.
	readOnly bool

	ordered bool

	// TODO: These fields make me pretty uncomfortable, but it is nice to pack up
	// info together because it saves re-computation. Can we track conflicts as they
	// are added to save scanning configs later?
	uniqueAlt int
}

// Alts returns the combined set of alts for all the configurations in this set.
func (b *ATNConfigSet) Alts() *BitSet {
	alts := NewBitSet()
	for _, it := range b.configs {
		alts.add(it.GetAlt())
	}
	return alts
}

// NewATNConfigSet creates a new ATNConfigSet instance.
func NewATNConfigSet(fullCtx bool) *ATNConfigSet {
	s := &ATNConfigSet{
		cachedHash: -1,
		fullCtx:    fullCtx,
	}
	s.configs = s.configsBuf[:0]
	return s
}

func atnConfigLookupHash(c *ATNConfig, ordered bool) uint32 {
	var h int
	if ordered {
		h = c.Hash()
	} else {
		hash := 7
		hash = 31*hash + c.state.GetStateNumber()
		hash = 31*hash + c.alt
		hash = 31*hash + c.semanticContext.Hash()
		h = hash
	}
	x := uint32(h)
	x ^= x >> 16
	x *= 0x85ebca6b
	x ^= x >> 13
	return x
}

func atnConfigLookupEqual(a, b *ATNConfig, ordered bool) bool {
	if a == b {
		return true
	}
	if ordered {
		return a.Equals(b)
	}
	if a.state.GetStateNumber() != b.state.GetStateNumber() || a.alt != b.alt {
		return false
	}
	return a.semanticContext == b.semanticContext || a.semanticContext.Equals(b.semanticContext)
}

func (b *ATNConfigSet) rebuildLookup(newCap int) {
	var lookup []atnConfigLookupSlot
	if cap(b.lookup) >= newCap {
		lookup = b.lookup[:newCap]
		clear(lookup)
	} else {
		lookup = make([]atnConfigLookupSlot, newCap)
	}
	mask := uint32(newCap - 1)
	for i, cfg := range b.configs {
		hv := atnConfigLookupHash(cfg, b.ordered)
		idx := hv & mask
		for lookup[idx].idx != 0 {
			idx = (idx + 1) & mask
		}
		lookup[idx] = atnConfigLookupSlot{idx: int32(i + 1), hash: hv}
	}
	b.lookup = lookup
}

func (b *ATNConfigSet) resetForReuse(fullCtx bool, arena *atnConfigArena) {
	if cap(b.configs) > 4096 {
		b.configs = b.configsBuf[:0]
	} else {
		clear(b.configs)
		b.configs = b.configs[:0]
	}
	if len(b.lookup) > 4096 {
		b.lookup = nil
	} else if len(b.lookup) > 0 {
		clear(b.lookup)
		b.lookup = b.lookup[:0]
	}
	b.cachedHash = -1
	b.hashCached = false
	b.conflictingAlts = nil
	b.dipsIntoOuterContext = false
	b.hasSemanticContext = false
	b.readOnly = false
	b.ordered = false
	b.uniqueAlt = 0
	b.fullCtx = fullCtx
	b.arena = arena
}

func (b *ATNConfigSet) cloneSet() *ATNConfigSet {
	out := &ATNConfigSet{
		cachedHash:           b.cachedHash,
		hashCached:           b.hashCached,
		dipsIntoOuterContext: b.dipsIntoOuterContext,
		fullCtx:              b.fullCtx,
		hasSemanticContext:   b.hasSemanticContext,
		readOnly:             b.readOnly,
		ordered:              b.ordered,
		uniqueAlt:            b.uniqueAlt,
		conflictingAlts:      b.conflictingAlts,
	}
	if len(b.configs) <= len(out.configsBuf) {
		out.configs = out.configsBuf[:len(b.configs)]
	} else {
		out.configs = make([]*ATNConfig, len(b.configs))
	}
	for i, cfg := range b.configs {
		out.configs[i] = cfg.clone()
	}
	return out
}

func (b *ATNConfigSet) lookupIndex(target *ATNConfig) (existingIdx int, hv uint32, emptySlot int) {
	if len(b.lookup) == 0 {
		for i, existing := range b.configs {
			if atnConfigLookupEqual(existing, target, b.ordered) {
				return i, 0, -1
			}
		}
		return -1, 0, -1
	}
	hv = atnConfigLookupHash(target, b.ordered)
	mask := uint32(len(b.lookup) - 1)
	slot := hv & mask
	for {
		entry := b.lookup[slot]
		if entry.idx == 0 {
			return -1, hv, int(slot)
		}
		if entry.hash == hv {
			existing := b.configs[entry.idx-1]
			if atnConfigLookupEqual(existing, target, b.ordered) {
				return int(entry.idx - 1), hv, -1
			}
		}
		slot = (slot + 1) & mask
	}
}

// Add merges contexts with existing configs for (s, i, pi, _),
// where 's' is the ATNConfig.state, 'i' is the ATNConfig.alt, and
// 'pi' is the [ATNConfig].semanticContext.
//
// We use (s,i,pi) as the key.
// Updates dipsIntoOuterContext and hasSemanticContext when necessary.
func (b *ATNConfigSet) Add(config *ATNConfig, mergeCache *JPCMap2) bool {
	return b.addConfigPtrOrVal(config, ATNConfig{}, mergeCache)
}

// addConfigValue avoids heap-allocating an ATNConfig when its key is already
// present in the set (merging context directly into the existing entry).
func (b *ATNConfigSet) addConfigValue(cfg ATNConfig, mergeCache *JPCMap2) bool {
	return b.addConfigPtrOrVal(nil, cfg, mergeCache)
}

func (b *ATNConfigSet) addConfigPtrOrVal(config *ATNConfig, val ATNConfig, mergeCache *JPCMap2) bool {
	if b.readOnly {
		panic("set is read-only")
	}

	probe := config
	if probe == nil {
		probe = &val
	}

	if probe.semanticContext != SemanticContextNone {
		b.hasSemanticContext = true
	}

	if probe.reachesIntoOuterContext > 0 {
		b.dipsIntoOuterContext = true
	}

	existingIdx, hv, emptySlot := b.lookupIndex(probe)
	if existingIdx < 0 {
		b.cachedHash = -1
		b.hashCached = false
		if config == nil {
			if b.arena != nil {
				config = b.arena.allocCopy(val)
			} else {
				heapCfg := val
				config = &heapCfg
			}
		}
		if len(b.lookup) == 0 {
			if len(b.configs) < atnConfigInlineLookupCap {
				b.configs = append(b.configs, config)
				return true
			}
			b.configs = append(b.configs, config)
			b.rebuildLookup(16)
			return true
		}
		b.configs = append(b.configs, config)
		b.lookup[emptySlot] = atnConfigLookupSlot{idx: int32(len(b.configs)), hash: hv}
		if len(b.configs)*10 >= len(b.lookup)*7 {
			b.rebuildLookup(len(b.lookup) * 2)
		}
		return true
	}

	existing := b.configs[existingIdx]
	rootIsWildcard := !b.fullCtx
	merged := merge(existing.GetContext(), probe.GetContext(), rootIsWildcard, mergeCache)

	existing.SetReachesIntoOuterContext(intMax(existing.GetReachesIntoOuterContext(), probe.GetReachesIntoOuterContext()))

	if probe.getPrecedenceFilterSuppressed() {
		existing.setPrecedenceFilterSuppressed(true)
	}

	existing.SetContext(merged)
	return true
}

func (b *ATNConfigSet) finalizeReadOnly() {
	if b.readOnly {
		return
	}
	b.cachedHash = b.hashCodeConfigs()
	b.hashCached = true
	b.readOnly = true
	b.lookup = nil
}

// GetStates returns the set of states represented by all configurations in this config set
func (b *ATNConfigSet) GetStates() *JStore[ATNState, Comparator[ATNState]] {

	// states uses the standard comparator and Hash() provided by the ATNState instance
	//
	states := NewJStore[ATNState, Comparator[ATNState]](aStateEqInst, ATNStateCollection, "ATNConfigSet.GetStates()")

	for i := 0; i < len(b.configs); i++ {
		states.Put(b.configs[i].GetState())
	}

	return states
}

func (b *ATNConfigSet) GetPredicates() []SemanticContext {
	predicates := make([]SemanticContext, 0)

	for i := 0; i < len(b.configs); i++ {
		c := b.configs[i].GetSemanticContext()

		if c != SemanticContextNone {
			predicates = append(predicates, c)
		}
	}

	return predicates
}

func (b *ATNConfigSet) OptimizeConfigs(interpreter *BaseATNSimulator) {
	if b.readOnly {
		panic("set is read-only")
	}

	if interpreter == nil || interpreter.sharedContextCache == nil || len(b.configs) == 0 {
		return
	}

	visited := NewVisitRecord()
	defer visited.Release()
	for i := 0; i < len(b.configs); i++ {
		config := b.configs[i]
		config.SetContext(getCachedBasePredictionContext(config.GetContext(), interpreter.sharedContextCache, visited))
	}
}

func (b *ATNConfigSet) AddAll(coll []*ATNConfig) bool {
	for i := 0; i < len(coll); i++ {
		b.Add(coll[i], nil)
	}

	return false
}

// Compare The configs are only equal if they are in the same order and their Equals function returns true.
// Java uses ArrayList.equals(), which requires the same order.
func (b *ATNConfigSet) Compare(bs *ATNConfigSet) bool {
	if len(b.configs) != len(bs.configs) {
		return false
	}
	for i := 0; i < len(b.configs); i++ {
		if !b.configs[i].Equals(bs.configs[i]) {
			return false
		}
	}

	return true
}

func (b *ATNConfigSet) Equals(other Collectable[ATNConfig]) bool {
	if b == other {
		return true
	} else if _, ok := other.(*ATNConfigSet); !ok {
		return false
	}

	other2 := other.(*ATNConfigSet)
	var eca bool
	switch {
	case b.conflictingAlts == nil && other2.conflictingAlts == nil:
		eca = true
	case b.conflictingAlts != nil && other2.conflictingAlts != nil:
		eca = b.conflictingAlts.equals(other2.conflictingAlts)
	}
	return b.fullCtx == other2.fullCtx &&
		b.uniqueAlt == other2.uniqueAlt &&
		eca &&
		b.hasSemanticContext == other2.hasSemanticContext &&
		b.dipsIntoOuterContext == other2.dipsIntoOuterContext &&
		b.Compare(other2)
}

func (b *ATNConfigSet) Hash() int {
	if b.hashCached {
		return b.cachedHash
	}
	return b.hashCodeConfigs()
}

func (b *ATNConfigSet) hashCodeConfigs() int {
	h := 1
	for _, config := range b.configs {
		h = 31*h + config.Hash()
	}
	return h
}

func (b *ATNConfigSet) Contains(item *ATNConfig) bool {
	if b.readOnly {
		panic("not implemented for read-only sets")
	}
	if len(b.configs) == 0 {
		return false
	}
	idx, _, _ := b.lookupIndex(item)
	return idx >= 0
}

func (b *ATNConfigSet) ContainsFast(item *ATNConfig) bool {
	return b.Contains(item)
}

func (b *ATNConfigSet) Clear() {
	if b.readOnly {
		panic("set is read-only")
	}
	clear(b.configs)
	b.configs = b.configsBuf[:0]
	b.lookup = nil
	b.cachedHash = -1
	b.hashCached = false
}

func (b *ATNConfigSet) String() string {

	s := "["

	for i, c := range b.configs {
		s += c.String()

		if i != len(b.configs)-1 {
			s += ", "
		}
	}

	s += "]"

	if b.hasSemanticContext {
		s += ",hasSemanticContext=" + fmt.Sprint(b.hasSemanticContext)
	}

	if b.uniqueAlt != ATNInvalidAltNumber {
		s += ",uniqueAlt=" + fmt.Sprint(b.uniqueAlt)
	}

	if b.conflictingAlts != nil {
		s += ",conflictingAlts=" + b.conflictingAlts.String()
	}

	if b.dipsIntoOuterContext {
		s += ",dipsIntoOuterContext"
	}

	return s
}

// NewOrderedATNConfigSet creates a config set with a slightly different Hash/Equal pair
// for use in lexers.
func NewOrderedATNConfigSet() *ATNConfigSet {
	s := &ATNConfigSet{
		cachedHash: -1,
		ordered:    true,
		fullCtx:    false,
	}
	s.configs = s.configsBuf[:0]
	return s
}
