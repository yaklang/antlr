package antlr

import "unsafe"

type pcStoreSlot struct {
	id  pcID
	key uint32
}

type pcArrayEntry struct {
	parent pcID
	state  int32
}

// A cache generation owns its node IDs. DFA states keep that generation alive
// across Clear, and can read nodes without locking or materializing contexts.
type pcStore struct {
	mu         Mutex
	singletons scalarPages[pcSingletonNode]
	arrays     scalarPages[pcArrayNode]
	entries    scalarPages[pcArrayEntry]
	slots      []pcStoreSlot
}

func (s *pcStore) probe(key uint32) uint32 {
	if (uint64(s.singletons.length)+uint64(s.arrays.length)+1)*10 >= uint64(len(s.slots))*7 {
		old := s.slots
		s.slots = make([]pcStoreSlot, max(16, len(old)*2))
		mask := uint32(len(s.slots) - 1)
		for _, entry := range old {
			if entry.id != pcEmptyID {
				i := entry.key & mask
				for s.slots[i].id != pcEmptyID {
					i = (i + 1) & mask
				}
				s.slots[i] = entry
			}
		}
	}
	return key & uint32(len(s.slots)-1)
}

func (s *pcStore) singleton(parent pcID, state int32, hash int32) pcID {
	key := pcSingletonKey(parent, state)
	start := s.probe(key)
	mask := uint32(len(s.slots) - 1)
	for i := start; ; i = (i + 1) & mask {
		entry := s.slots[i]
		if entry.id == pcEmptyID {
			id := s.singletons.append(pcSingletonNode{parent, state, hash}) + 1
			s.slots[i] = pcStoreSlot{id, key}
			return id
		}
		if entry.key == key && entry.id&pcArrayBit == 0 {
			node := s.singletons.get(entry.id - 1)
			if node.parent == parent && node.returnState == state {
				return entry.id
			}
		}
	}
}

func (s *pcStore) array(parents []pcID, states []int32, hash int32) pcID {
	key := pcArrayKey(parents, states)
	start := s.probe(key)
	mask := uint32(len(s.slots) - 1)
	for i := start; ; i = (i + 1) & mask {
		entry := s.slots[i]
		if entry.id == pcEmptyID {
			offset := s.entries.length
			for j, parent := range parents {
				s.entries.append(pcArrayEntry{parent, states[j]})
			}
			id := pcArrayBit | s.arrays.append(pcArrayNode{offset, uint32(len(parents)), hash})
			s.slots[i] = pcStoreSlot{id, key}
			return id
		}
		if entry.key == key && entry.id&pcArrayBit != 0 {
			node := s.arrays.get(entry.id &^ pcArrayBit)
			if node.length == uint32(len(parents)) && s.equalEntries(node.offset, parents, states) {
				return entry.id
			}
		}
	}
}

func (s *pcStore) equalEntries(offset uint32, parents []pcID, states []int32) bool {
	for i, parent := range parents {
		if s.entries.get(offset+uint32(i)) != (pcArrayEntry{parent, states[i]}) {
			return false
		}
	}
	return true
}

// Public cache lookups can still find a context interned by scalar prediction.
// The pointer representation is built only when the caller requests it.
func (s *pcStore) findContext(ctx *PredictionContext) (pcID, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.slots) == 0 {
		return 0, false
	}
	return s.lookupContext(ctx, make(map[*PredictionContext]pcID))
}

func (s *pcStore) lookupContext(ctx *PredictionContext, memo map[*PredictionContext]pcID) (pcID, bool) {
	if ctx == nil {
		return pcNilID, true
	}
	if ctx.pcType == PredictionContextEmpty {
		return pcEmptyID, true
	}
	if id, ok := memo[ctx]; ok {
		return id, true
	}
	mask := uint32(len(s.slots) - 1)
	if ctx.pcType == PredictionContextSingleton {
		parent, ok := s.lookupContext(ctx.parentCtx, memo)
		if !ok || ctx.returnState != int(int32(ctx.returnState)) {
			return 0, false
		}
		state := int32(ctx.returnState)
		key := pcSingletonKey(parent, state)
		for i := key & mask; s.slots[i].id != pcEmptyID; i = (i + 1) & mask {
			entry := s.slots[i]
			if entry.key == key && entry.id&pcArrayBit == 0 {
				node := s.singletons.get(entry.id - 1)
				if node.parent == parent && node.returnState == state {
					memo[ctx] = entry.id
					return entry.id, true
				}
			}
		}
		return 0, false
	}
	var parentBuf [16]pcID
	var stateBuf [16]int32
	parents, states := parentBuf[:], stateBuf[:]
	n := len(ctx.returnStates)
	if n > len(parents) {
		parents, states = make([]pcID, n), make([]int32, n)
	}
	parents, states = parents[:n], states[:n]
	for i, state := range ctx.returnStates {
		parent, ok := s.lookupContext(ctx.parents[i], memo)
		if !ok || state != int(int32(state)) {
			return 0, false
		}
		parents[i], states[i] = parent, int32(state)
	}
	key := pcArrayKey(parents, states)
	for i := key & mask; s.slots[i].id != pcEmptyID; i = (i + 1) & mask {
		entry := s.slots[i]
		if entry.key == key && entry.id&pcArrayBit != 0 {
			node := s.arrays.get(entry.id &^ pcArrayBit)
			if node.length == uint32(n) && s.equalEntries(node.offset, parents, states) {
				memo[ctx] = entry.id
				return entry.id, true
			}
		}
	}
	return 0, false
}

func (s *pcStore) approxBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(unsafe.Sizeof(*s)) +
		s.singletons.approxBytes() + s.arrays.approxBytes() + s.entries.approxBytes() +
		int64(cap(s.slots))*int64(unsafe.Sizeof(pcStoreSlot{}))
}

// The memo belongs to the materialization call, so retained DFA states keep
// no heap context graph even when an observer requests their configurations.
func (s *pcStore) materialize(id pcID, memo map[pcID]*PredictionContext) *PredictionContext {
	return s.materializeWith(id, memo, nil)
}

func (s *pcStore) materializeWith(id pcID, memo map[pcID]*PredictionContext, intern func(*PredictionContext) *PredictionContext) *PredictionContext {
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
		node := s.singletons.get(id - 1)
		ctx = NewBaseSingletonPredictionContext(s.materializeWith(node.parent, memo, intern), int(node.returnState))
	} else {
		node := s.arrays.get(id &^ pcArrayBit)
		parents := make([]*PredictionContext, node.length)
		states := make([]int, node.length)
		for i := range parents {
			entry := s.entries.get(node.offset + uint32(i))
			parents[i], states[i] = s.materializeWith(entry.parent, memo, intern), int(entry.state)
		}
		ctx = NewArrayPredictionContext(parents, states)
	}
	if intern != nil {
		ctx = intern(ctx)
	}
	memo[id] = ctx
	return ctx
}
