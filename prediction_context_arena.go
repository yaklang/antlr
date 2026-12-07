package antlr

import "slices"

type pcID = uint32

const (
	pcEmptyID  pcID = 0
	pcArrayBit pcID = 1 << 31
	pcNilID    pcID = ^pcID(0)
)

type pcSingletonNode struct {
	parent      pcID
	returnState int32
	hash        int32
}

type pcArrayNode struct {
	offset, length uint32
	hash           int32
}

type pcArena struct {
	gen          uint32
	singletons   []pcSingletonNode
	arrays       []pcArrayNode
	arrayParents []pcID
	arrayStates  []int32
	slots        []pcID
	merges       pcMergeCache

	shared        *pcStore
	sharedImports map[pcID]pcID
	sharedIDs     []pcID
	sharedArrays  []pcID

	// Pointer bridges are separate from the scalar node, intern, and merge pools.
	imports map[*PredictionContext]pcID
	exports map[pcID]pcExportedContext
}

type pcExportedContext struct {
	context  *PredictionContext
	cache    *PredictionContextCache
	revision uint64
}

// trimForPool bounds the one retained scalar workspace. An unusually large
// prediction may grow beyond these limits while it runs.
func (a *pcArena) trimForPool() {
	a.singletons = resetArenaSlice(a.singletons, 131072)
	a.arrays = resetArenaSlice(a.arrays, 65536)
	a.arrayParents = resetArenaSlice(a.arrayParents, 262144)
	a.arrayStates = resetArenaSlice(a.arrayStates, 262144)
	a.sharedIDs = resetArenaSlice(a.sharedIDs, 131072)
	a.sharedArrays = resetArenaSlice(a.sharedArrays, 65536)
	if len(a.slots) > 262144 {
		a.slots = nil
	}
	if len(a.merges.slots) > 262144 {
		a.merges.slots = nil
	}
	// Map bucket capacity can stay large even after a generation reset.
	a.imports = nil
	a.exports = nil
}

func (a *pcArena) trimForVictimPool() {
	a.singletons = resetArenaSlice(a.singletons, 8192)
	a.arrays = resetArenaSlice(a.arrays, 4096)
	a.arrayParents = resetArenaSlice(a.arrayParents, 16384)
	a.arrayStates = resetArenaSlice(a.arrayStates, 16384)
	a.sharedIDs = nil
	a.sharedArrays = nil
	a.sharedImports = nil
	if len(a.slots) > 16384 {
		a.slots = nil
	}
	if len(a.merges.slots) > 16384 {
		a.merges.slots = nil
	}
}

// reset invalidates every context ID and reports whether the generation wrapped.
func (a *pcArena) reset() bool {
	a.resetShared(nil)
	a.gen++
	wrapped := a.gen == 0
	if wrapped {
		a.gen = 1
	}
	a.singletons = resetArenaSlice(a.singletons, 131072)
	a.arrays = resetArenaSlice(a.arrays, 65536)
	a.arrayParents = resetArenaSlice(a.arrayParents, 262144)
	a.arrayStates = resetArenaSlice(a.arrayStates, 262144)
	if len(a.slots) > 262144 {
		a.slots = nil
	}
	clear(a.slots)
	if len(a.merges.slots) > 262144 {
		a.merges.slots = nil
	}
	clear(a.merges.slots)
	a.merges.count = 0
	if len(a.imports) > 65536 {
		a.imports = nil
	}
	clear(a.imports)
	if len(a.exports) > 65536 {
		a.exports = nil
	}
	clear(a.exports)
	return wrapped
}

func (a *pcArena) resetShared(store *pcStore) {
	a.shared = store
	if len(a.sharedImports) > 32768 {
		a.sharedImports = nil
	}
	clear(a.sharedImports)
	a.sharedIDs = a.sharedIDs[:0]
	a.sharedArrays = a.sharedArrays[:0]
}

func (a *pcArena) importShared(store *pcStore, id pcID) pcID {
	if id == pcEmptyID || id == pcNilID {
		return id
	}
	if a.shared != store {
		a.resetShared(store)
	}
	if local := a.sharedImports[id]; local != pcEmptyID {
		return local
	}
	var local pcID
	if id&pcArrayBit == 0 {
		node := store.singletons.get(id - 1)
		local = a.internSingleton(a.importShared(store, node.parent), node.returnState)
	} else {
		node := store.arrays.get(id &^ pcArrayBit)
		var parentBuf [16]pcID
		var stateBuf [16]int32
		parents, states := parentBuf[:], stateBuf[:]
		if node.length > uint32(len(parents)) {
			parents, states = make([]pcID, node.length), make([]int32, node.length)
		}
		for i := uint32(0); i < node.length; i++ {
			e := store.entries.get(node.offset + i)
			parents[i], states[i] = a.importShared(store, e.parent), e.state
		}
		local = a.array(parents[:node.length], states[:node.length])
	}
	a.rememberShared(local, id)
	return local
}

func (a *pcArena) rememberShared(local, shared pcID) {
	if a.sharedImports == nil {
		a.sharedImports = make(map[pcID]pcID)
	}
	a.sharedImports[shared] = local
	if local&pcArrayBit == 0 {
		i := int(local - 1)
		if i >= len(a.sharedIDs) {
			a.sharedIDs = append(a.sharedIDs, make([]pcID, i+1-len(a.sharedIDs))...)
		}
		a.sharedIDs[i] = shared
	} else {
		i := int(local &^ pcArrayBit)
		if i >= len(a.sharedArrays) {
			a.sharedArrays = append(a.sharedArrays, make([]pcID, i+1-len(a.sharedArrays))...)
		}
		a.sharedArrays[i] = shared
	}
}

// publishShared runs with store.mu held, allowing an entire DFA state to
// intern its context graph in one critical section.
func (a *pcArena) publishShared(store *pcStore, id pcID) pcID {
	if id == pcEmptyID || id == pcNilID {
		return id
	}
	if a.shared != store {
		a.resetShared(store)
	}
	var shared pcID
	if id&pcArrayBit == 0 {
		i := int(id - 1)
		if i < len(a.sharedIDs) && a.sharedIDs[i] != pcEmptyID {
			return a.sharedIDs[i]
		}
		node := a.singletons[i]
		shared = store.singleton(a.publishShared(store, node.parent), node.returnState, node.hash)
	} else {
		i := int(id &^ pcArrayBit)
		if i < len(a.sharedArrays) && a.sharedArrays[i] != pcEmptyID {
			return a.sharedArrays[i]
		}
		node := a.arrays[i]
		var buf [16]pcID
		parents := buf[:]
		if node.length > uint32(len(parents)) {
			parents = make([]pcID, node.length)
		}
		for j := uint32(0); j < node.length; j++ {
			parents[j] = a.publishShared(store, a.arrayParents[node.offset+j])
		}
		shared = store.array(parents[:node.length], a.arrayStates[node.offset:node.offset+node.length], node.hash)
	}
	a.rememberShared(id, shared)
	return shared
}

func resetArenaSlice[T any](buf []T, maxCap int) []T {
	if cap(buf) > maxCap {
		return nil
	}
	return buf[:0]
}

func (a *pcArena) atWatermark() bool {
	return len(a.singletons)+len(a.arrays)+len(a.imports) > 65536 ||
		len(a.arrayParents) > 131072 || a.merges.count*10 >= 131072*7
}

func (a *pcArena) hash(id pcID) int {
	switch {
	case id == pcNilID:
		return 0
	case id == pcEmptyID:
		return BasePredictionContextEMPTY.Hash()
	case id&pcArrayBit != 0:
		return int(uint32(a.arrays[id&^pcArrayBit].hash))
	default:
		return int(uint32(a.singletons[id-1].hash))
	}
}

func (a *pcArena) isEmpty(id pcID) bool {
	return id == pcEmptyID || (id != pcNilID && id&pcArrayBit != 0 &&
		a.returnState(id, 0) == BasePredictionContextEmptyReturnState)
}

func (a *pcArena) length(id pcID) int {
	if id != pcNilID && id&pcArrayBit != 0 {
		return int(a.arrays[id&^pcArrayBit].length)
	}
	return 1
}

func (a *pcArena) returnState(id pcID, i int) int {
	if id == pcEmptyID {
		return BasePredictionContextEmptyReturnState
	}
	if id&pcArrayBit != 0 {
		return int(a.arrayStates[int(a.arrays[id&^pcArrayBit].offset)+i])
	}
	return int(a.singletons[id-1].returnState)
}

func (a *pcArena) parent(id pcID, i int) pcID {
	if id == pcEmptyID {
		return pcNilID
	}
	if id&pcArrayBit != 0 {
		return a.arrayParents[int(a.arrays[id&^pcArrayBit].offset)+i]
	}
	return a.singletons[id-1].parent
}

func (a *pcArena) hasEmptyPath(id pcID) bool {
	return id != pcNilID && a.returnState(id, a.length(id)-1) == BasePredictionContextEmptyReturnState
}

func pcMix(x uint32) uint32 {
	x ^= x >> 16
	x *= 0x85ebca6b
	return x ^ (x >> 13)
}

// The intern table hashes IDs so that structurally distinct nil-parent nodes,
// which all have the same ANTLR hash, still distribute across the table.
func pcSingletonKey(parent pcID, state int32) uint32 {
	return pcMix(uint32(state)*31 + parent)
}

func pcArrayKey(parents []pcID, states []int32) uint32 {
	h := uint32(1)
	for i, parent := range parents {
		h = (h*31+parent)*31 + uint32(states[i])
	}
	return pcMix(h)
}

func (a *pcArena) growInternTable() {
	if (len(a.singletons)+len(a.arrays)+1)*10 < len(a.slots)*7 {
		return
	}
	old := a.slots
	a.slots = make([]pcID, max(16, len(old)*2))
	mask := uint32(len(a.slots) - 1)
	for _, id := range old {
		if id == pcEmptyID {
			continue
		}
		var key uint32
		if id&pcArrayBit != 0 {
			node := a.arrays[id&^pcArrayBit]
			end := node.offset + node.length
			key = pcArrayKey(a.arrayParents[node.offset:end], a.arrayStates[node.offset:end])
		} else {
			node := a.singletons[id-1]
			key = pcSingletonKey(node.parent, node.returnState)
		}
		i := key & mask
		for a.slots[i] != pcEmptyID {
			i = (i + 1) & mask
		}
		a.slots[i] = id
	}
}

func (a *pcArena) singleton(parent pcID, state int) pcID {
	if parent == pcNilID && state == BasePredictionContextEmptyReturnState {
		return pcEmptyID
	}
	return a.internSingleton(parent, int32(state))
}

func (a *pcArena) internSingleton(parent pcID, state int32) pcID {
	a.growInternTable()
	mask := uint32(len(a.slots) - 1)
	for slot := pcSingletonKey(parent, state) & mask; ; slot = (slot + 1) & mask {
		id := a.slots[slot]
		if id == pcEmptyID {
			h := calculateEmptyHash()
			if parent != pcNilID {
				h = calculateSingletonHash(a.hash(parent), int(state))
			}
			a.singletons = append(a.singletons, pcSingletonNode{parent, state, int32(h)})
			id = pcID(len(a.singletons))
			a.slots[slot] = id
			return id
		}
		if id&pcArrayBit == 0 {
			node := a.singletons[id-1]
			if node.parent == parent && node.returnState == state {
				return id
			}
		}
	}
}

func (a *pcArena) array(parents []pcID, states []int32) pcID {
	a.growInternTable()
	mask := uint32(len(a.slots) - 1)
	for slot := pcArrayKey(parents, states) & mask; ; slot = (slot + 1) & mask {
		id := a.slots[slot]
		if id == pcEmptyID {
			h := murmurInit(1)
			for _, parent := range parents {
				h = murmurUpdate(h, a.hash(parent))
			}
			for _, state := range states {
				h = murmurUpdate(h, int(state))
			}
			h = murmurFinish(h, len(parents)*2)
			id = pcArrayBit | pcID(len(a.arrays))
			a.arrays = append(a.arrays, pcArrayNode{uint32(len(a.arrayParents)), uint32(len(parents)), int32(h)})
			a.arrayParents = append(a.arrayParents, parents...)
			a.arrayStates = append(a.arrayStates, states...)
			a.slots[slot] = id
			return id
		}
		if id&pcArrayBit != 0 {
			node := a.arrays[id&^pcArrayBit]
			end := node.offset + node.length
			if slices.Equal(states, a.arrayStates[node.offset:end]) &&
				slices.Equal(parents, a.arrayParents[node.offset:end]) {
				return id
			}
		}
	}
}

func (a *pcArena) importContext(ctx *PredictionContext) pcID {
	if ctx == nil {
		return pcNilID
	}
	if ctx.pcType == PredictionContextEmpty {
		return pcEmptyID
	}
	if id, ok := a.imports[ctx]; ok {
		return id
	}
	var id pcID
	if ctx.pcType == PredictionContextSingleton {
		// The raw constructor can represent a nil-parent singleton at the
		// empty return state. Preserve its type on import.
		id = a.internSingleton(a.importContext(ctx.parentCtx), int32(ctx.returnState))
	} else {
		var parentsBuf [16]pcID
		var statesBuf [16]int32
		n := len(ctx.returnStates)
		parents, states := parentsBuf[:], statesBuf[:]
		if n > len(parents) {
			parents, states = make([]pcID, n), make([]int32, n)
		}
		for i, state := range ctx.returnStates {
			parents[i], states[i] = a.importContext(ctx.parents[i]), int32(state)
		}
		id = a.array(parents[:n], states[:n])
	}
	if a.imports == nil {
		a.imports = make(map[*PredictionContext]pcID)
	}
	a.imports[ctx] = id
	return id
}

func (a *pcArena) exportContext(id pcID, shared *PredictionContextCache) *PredictionContext {
	switch id {
	case pcNilID:
		return nil
	case pcEmptyID:
		return BasePredictionContextEMPTY
	}
	var revision uint64
	if shared != nil {
		revision = shared.revision.Load()
	}
	entry := a.exports[id]
	ctx := entry.context
	if ctx != nil && (shared == nil || (entry.cache == shared && entry.revision == revision)) {
		return ctx
	}
	if ctx == nil {
		if id&pcArrayBit == 0 {
			node := a.singletons[id-1]
			ctx = NewBaseSingletonPredictionContext(a.exportContext(node.parent, shared), int(node.returnState))
		} else {
			node := a.arrays[id&^pcArrayBit]
			parents := make([]*PredictionContext, node.length)
			states := make([]int, node.length)
			for i := range parents {
				parents[i], states[i] = a.exportContext(a.parent(id, i), shared), a.returnState(id, i)
			}
			ctx = NewArrayPredictionContext(parents, states)
		}
	}
	if shared != nil && !ctx.isEmpty() {
		ctx = shared.add(ctx)
	}
	if a.exports == nil {
		a.exports = make(map[pcID]pcExportedContext)
	}
	if a.imports == nil {
		a.imports = make(map[*PredictionContext]pcID)
	}
	a.exports[id] = pcExportedContext{ctx, shared, revision}
	a.imports[ctx] = id
	return ctx
}

// matches probes an immutable DFA context without interning its graph.
func (a *pcArena) matches(id pcID, ctx *PredictionContext) bool {
	if ctx == nil || id == pcNilID {
		return ctx == nil && id == pcNilID
	}
	if known, ok := a.imports[ctx]; ok {
		return id == known
	}
	if id == pcEmptyID || ctx.pcType == PredictionContextEmpty {
		return a.isEmpty(id) && ctx.isEmpty()
	}
	if a.hash(id) != ctx.cachedHash || (id&pcArrayBit != 0) != (ctx.pcType == PredictionContextArray) {
		return false
	}
	n := a.length(id)
	if n != ctx.length() {
		return false
	}
	for i := 0; i < n; i++ {
		if a.returnState(id, i) != ctx.getReturnState(i) || !a.matches(a.parent(id, i), ctx.GetParent(i)) {
			return false
		}
	}
	return true
}

type pcMergeEntry struct {
	lo, hi pcID
	result pcID
	mode   uint32 // 0 marks an empty slot, 1 is LL, 2 is SLL.
}

type pcMergeCache struct {
	slots []pcMergeEntry
	count int
}

func (c *pcMergeCache) slot(lo, hi pcID, mode uint32) int {
	mask := uint32(len(c.slots) - 1)
	i := pcMix((lo*31+hi)*31+mode) & mask
	for {
		e := c.slots[i]
		if e.mode == 0 || (e.lo == lo && e.hi == hi && e.mode == mode) {
			return int(i)
		}
		i = (i + 1) & mask
	}
}

func (c *pcMergeCache) put(e pcMergeEntry) {
	if (c.count+1)*10 >= len(c.slots)*7 {
		old := c.slots
		c.slots = make([]pcMergeEntry, max(16, 2*len(old)))
		for _, entry := range old {
			if entry.mode != 0 {
				c.slots[c.slot(entry.lo, entry.hi, entry.mode)] = entry
			}
		}
	}
	c.slots[c.slot(e.lo, e.hi, e.mode)] = e
	c.count++
}

func (a *pcArena) merge(lo, hi pcID, wildcard bool) pcID {
	if lo == hi {
		return lo
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	if wildcard {
		if a.isEmpty(lo) {
			return lo
		}
		if a.isEmpty(hi) {
			return hi
		}
	}
	mode := uint32(1)
	if wildcard {
		mode = 2
	}
	if len(a.merges.slots) != 0 {
		e := a.merges.slots[a.merges.slot(lo, hi, mode)]
		if e.mode != 0 {
			return e.result
		}
	}
	result := a.mergePaths(lo, hi, wildcard)
	a.merges.put(pcMergeEntry{lo, hi, result, mode})
	return result
}

func (a *pcArena) mergePaths(left, right pcID, wildcard bool) pcID {
	// Matching singletons only need to merge their parents.
	if left != pcEmptyID && left&pcArrayBit == 0 && right&pcArrayBit == 0 {
		l, r := a.singletons[left-1], a.singletons[right-1]
		if l.returnState == r.returnState {
			parent := a.merge(l.parent, r.parent, wildcard)
			if parent == l.parent {
				return left
			}
			if parent == r.parent {
				return right
			}
			return a.singleton(parent, int(l.returnState))
		}
	}
	l, r := a.length(left), a.length(right)
	var parentsBuf [16]pcID
	var statesBuf [16]int32
	parents, states := parentsBuf[:0], statesBuf[:0]
	if l+r > len(parentsBuf) {
		parents, states = make([]pcID, 0, l+r), make([]int32, 0, l+r)
	}
	for i, j := 0, 0; i < l || j < r; {
		switch {
		case j == r || (i < l && a.returnState(left, i) < a.returnState(right, j)):
			parents = append(parents, a.parent(left, i))
			states = append(states, int32(a.returnState(left, i)))
			i++
		case i == l || a.returnState(right, j) < a.returnState(left, i):
			parents = append(parents, a.parent(right, j))
			states = append(states, int32(a.returnState(right, j)))
			j++
		default:
			parents = append(parents, a.merge(a.parent(left, i), a.parent(right, j), wildcard))
			states = append(states, int32(a.returnState(left, i)))
			i++
			j++
		}
	}
	if len(parents) == 1 {
		return a.singleton(parents[0], int(states[0]))
	}
	return a.array(parents, states)
}
