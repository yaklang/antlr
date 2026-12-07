package antlr

import (
	"fmt"
	"slices"
	"sync/atomic"
)

const (
	seedAccept = 1 << (iota + 3)
	seedConflict
	seedPredicated
	seedStateFlags = dfaFullContext | dfaHasSemantics | dfaDipsOuter | seedAccept | seedConflict | seedPredicated
)

type seedDFA struct {
	index, atnState int
	precedence      bool
	starts          []seedEdge
	states          []seedState
	configs         []simConfig
	predictions     []seedPrediction
	edges           []seedEdge
}

type seedState struct {
	prediction, configCount, edgeCount, predicateCount int
	altCount                                           uint32
	leafHash                                           int32
	flags                                              uint8
}

func (s seedState) elidesConfigs() bool {
	return s.flags&(seedAccept|seedConflict|seedPredicated) == seedAccept
}

type seedPrediction struct {
	alt, semantic int
}

type seedEdge struct {
	index, target int
}

type seedContext struct {
	array   bool
	parents []pcID
	states  []int32
}

// ExportSeedDFA snapshots populated parser decisions, including symbolic
// predicates. States reference the cache generation that owns their contexts,
// so exporting still works after cache.Clear.
func ExportSeedDFA(serializedATN []int32, dfas []*DFA, cache *PredictionContextCache) ([]byte, error) {
	var atn *ATN
	contexts := seedContextIndex{ids: make(map[pcID]pcID)}
	semantics := seedSemanticIndex{ids: make(map[int][]uint16)}
	var decisions []seedDFA
	for i, dfa := range dfas {
		if dfa == nil || dfa.atnStartState == nil {
			continue
		}
		owner := dfa.atnStartState.GetATN()
		if owner == nil || owner.grammarType != ATNTypeParser {
			continue
		}
		decision := snapshotSeedDFA(i, dfa, owner, &contexts, &semantics)
		if decision == nil {
			continue
		}
		if (atn != nil && owner != atn) || dfa.decision != i ||
			i >= len(owner.DecisionToState) || owner.getDecisionState(i) != dfa.atnStartState {
			return nil, fmt.Errorf("seed DFA: decision %d does not belong to the supplied parser DFA table", i)
		}
		atn = owner
		decisions = append(decisions, *decision)
	}
	if semantics.overflow {
		return nil, fmt.Errorf("seed DFA: too many symbolic semantic contexts")
	}
	return encodeSeedDFA(serializedATN, contexts.nodes, semantics.nodes, decisions), nil
}

func snapshotSeedDFA(index int, dfa *DFA, atn *ATN, contexts *seedContextIndex, semantics *seedSemanticIndex) *seedDFA {
	dfa.statesMu.RLock()
	defer dfa.statesMu.RUnlock()
	root := dfa.getS0()
	if root == nil || dfa.scalarCount == 0 || dfa.states != nil {
		return nil
	}
	atn.edgeMu.RLock()
	defer atn.edgeMu.RUnlock()
	ids := make(map[*DFAState]int, dfa.scalarCount)
	for _, state := range dfa.scalarStates {
		if state == nil {
			continue
		}
		span := state.parserConfigs
		if state.seedAcceptCount == 0 && (span.store == nil || span.store.atn != atn || span.length == 0) {
			return nil
		}
		ids[state] = -1
	}
	// Number reachable states by their start and edge order. Runtime state
	// numbers depend on which inputs warmed the DFA first.
	states := make([]*DFAState, 0, dfa.scalarCount)
	stateID := func(state *DFAState) (int, bool) {
		id, ok := ids[state]
		if ok && id < 0 {
			id = len(states)
			ids[state] = id
			states = append(states, state)
		}
		return id, ok
	}

	out := &seedDFA{index: index, atnState: dfa.atnStartState.GetStateNumber(), precedence: dfa.getPrecedenceDfa()}
	if out.precedence {
		out.starts = appendSeedEdges(nil, root, stateID)
	} else if id, ok := stateID(root); ok {
		out.starts = []seedEdge{{index: 0, target: id}}
	}
	if len(out.starts) == 0 {
		return nil
	}
	for i := 0; i < len(states); i++ {
		state := states[i]
		span := state.parserConfigs
		column := seedState{prediction: state.prediction, flags: span.flags}
		if state.isAcceptState {
			column.flags |= seedAccept
		}
		if state.requiresFullContext {
			column.flags |= seedConflict
		}
		if len(state.predicates) != 0 {
			column.flags |= seedPredicated
			column.predicateCount = len(state.predicates)
			for _, pred := range state.predicates {
				out.predictions = append(out.predictions, seedPrediction{pred.alt, int(semantics.add(pred.pred))})
			}
		}
		if column.elidesConfigs() {
			column.altCount = span.length
			if state.seedAcceptCount != 0 {
				column.altCount = state.seedAcceptCount
			}
			column.leafHash = int32(state.configHash)
		} else {
			column.configCount = int(span.length)
			for _, config := range span.configs() {
				config.ctxID = contexts.add(span.contexts, config.ctxID)
				config.semID = semantics.add(atn.simSemantics.get(config.semID))
				out.configs = append(out.configs, config)
			}
			end := len(out.edges)
			out.edges = appendSeedEdges(out.edges, state, stateID)
			column.edgeCount = len(out.edges) - end
		}
		out.states = append(out.states, column)
	}
	return out
}

func appendSeedEdges(out []seedEdge, state *DFAState, stateID func(*DFAState) (int, bool)) []seedEdge {
	appendEdge := func(index int, target *DFAState) {
		if target == ATNSimulatorError {
			out = append(out, seedEdge{index, -1})
		} else if id, ok := stateID(target); ok {
			out = append(out, seedEdge{index, id})
		}
	}
	if table := state.edges.Load(); table != nil {
		if table.compact != nil {
			for _, edge := range table.compact {
				appendEdge(int(edge.idx), edge.target)
			}
		} else {
			for i := range table.slots {
				appendEdge(i, table.slots[i].Load())
			}
		}
	}
	return out
}

type seedContextIndex struct {
	arena pcArena
	ids   map[pcID]pcID
	nodes []seedContext
}

func (c *seedContextIndex) add(store *pcStore, id pcID) pcID {
	return c.addLocal(c.arena.importShared(store, id))
}

func (c *seedContextIndex) addLocal(local pcID) pcID {
	if local == pcEmptyID || local == pcNilID {
		return local
	}
	if id := c.ids[local]; id != 0 {
		return id
	}
	n := c.arena.length(local)
	node := seedContext{array: local&pcArrayBit != 0, parents: make([]pcID, n), states: make([]int32, n)}
	for i := range node.parents {
		node.parents[i] = c.addLocal(c.arena.parent(local, i))
		node.states[i] = int32(c.arena.returnState(local, i))
	}
	c.nodes = append(c.nodes, node)
	id := pcID(len(c.nodes))
	c.ids[local] = id
	return id
}

// ImportSeedDFA seeds empty parser decisions in place. It reports whether it
// installed any decisions. An empty seed or an ATN fingerprint mismatch is a
// cache miss. Malformed data leaves the DFA table and context cache untouched.
func ImportSeedDFA(serializedATN []int32, dfas []*DFA, cache *PredictionContextCache, data []byte) (bool, error) {
	contexts, semantics, decisions, err := decodeSeedDFA(serializedATN, data, len(dfas))
	if err != nil || len(decisions) == 0 {
		return false, err
	}
	var atn *ATN
	for _, seed := range decisions {
		dfa := dfas[seed.index]
		if dfa == nil || dfa.atnStartState == nil || dfa.decision != seed.index ||
			dfa.atnStartState.GetStateNumber() != seed.atnState || dfa.getPrecedenceDfa() != seed.precedence {
			return false, fmt.Errorf("seed DFA: incompatible decision %d", seed.index)
		}
		owner := dfa.atnStartState.GetATN()
		if owner == nil || owner.grammarType != ATNTypeParser || (atn != nil && atn != owner) || seed.index >= len(owner.DecisionToState) ||
			owner.getDecisionState(seed.index) != dfa.atnStartState || !validSeedDecision(seed, owner) {
			return false, fmt.Errorf("seed DFA: invalid states or edges for decision %d", seed.index)
		}
		atn = owner
	}
	for _, node := range contexts {
		for i, state := range node.states {
			if state == BasePredictionContextEmptyReturnState && node.parents[i] == pcNilID {
				continue
			}
			if !seedATNState(atn, state) {
				return false, fmt.Errorf("seed DFA: invalid context return state %d", state)
			}
		}
	}

	// Build the compact context DAG only after the entire seed has validated.
	var arena pcArena
	local := make([]pcID, len(contexts)+1)
	for i, node := range contexts {
		for j, parent := range node.parents {
			node.parents[j] = remapSeedContext(local, parent)
		}
		if node.array {
			local[i+1] = arena.array(node.parents, node.states)
		} else {
			local[i+1] = arena.internSingleton(node.parents[0], node.states[0])
		}
	}
	var store *pcStore
	var semanticIDs []uint16
	installed := false
	for _, seed := range decisions {
		dfa := dfas[seed.index]
		dfa.statesMu.Lock()
		if dfa.stateCount() == 0 && dfa.getPrecedenceDfa() == seed.precedence {
			if store == nil {
				var ok bool
				semanticIDs, ok = atn.simSemantics.internSeed(semantics)
				if !ok {
					dfa.statesMu.Unlock()
					return false, fmt.Errorf("seed DFA: too many symbolic semantic contexts")
				}
				store = new(pcStore)
				if cache != nil && len(contexts) != 0 {
					store = cache.scalarStore()
				}
			}
			installSeedDFA(dfa, seed, atn, &arena, local, store, semanticIDs)
			installed = true
		}
		dfa.statesMu.Unlock()
	}
	return installed, nil
}

func seedATNState(atn *ATN, state int32) bool {
	return state >= 0 && int(state) < len(atn.states) && atn.states[state] != nil
}

func validSeedDecision(seed seedDFA, atn *ATN) bool {
	for _, edge := range seed.starts {
		if edge.target < 0 || seed.states[edge.target].flags&seedAccept != 0 {
			return false
		}
	}
	if !seed.precedence && (len(seed.starts) != 1 || seed.starts[0].index != 0) {
		return false
	}
	nalts := len(atnTransitions(atn.getDecisionState(seed.index)))
	configOffset, edgeOffset, predicateOffset := 0, 0, 0
	for _, state := range seed.states {
		accept := state.flags&seedAccept != 0
		conflict := state.flags&seedConflict != 0
		predicated := state.flags&seedPredicated != 0
		if (state.prediction > 0) != (accept && !predicated) || state.prediction > nalts ||
			((conflict || predicated) && !accept) || (accept && state.edgeCount != 0) {
			return false
		}
		if state.elidesConfigs() {
			if state.configCount != 0 || state.altCount == 0 || uint64(state.altCount) > uint64(len(atn.states))*uint64(nalts) {
				return false
			}
		} else if state.configCount == 0 || state.altCount != 0 {
			return false
		}
		configs := seed.configs[configOffset : configOffset+state.configCount]
		minAlt, multiple, semantic := 0, false, false
		for _, config := range configs {
			if !seedATNState(atn, config.state) || config.alt == 0 || int(config.alt) > nalts {
				return false
			}
			alt := int(config.alt)
			semantic = semantic || config.semID != 0
			multiple = multiple || (minAlt != 0 && alt != minAlt)
			if minAlt == 0 || alt < minAlt {
				minAlt = alt
			}
		}
		if !state.elidesConfigs() && semantic != (state.flags&dfaHasSemantics != 0) {
			return false
		}
		if conflict && (!multiple || (!predicated && minAlt != state.prediction)) {
			return false
		}
		if predicated {
			if !semantic || state.predicateCount == 0 || (!conflict && (multiple || state.predicateCount != 1)) {
				return false
			}
			previousAlt, hasPredicate := 0, false
			for _, pred := range seed.predictions[predicateOffset : predicateOffset+state.predicateCount] {
				if pred.alt <= previousAlt || pred.alt > nalts || !slices.ContainsFunc(configs, func(c simConfig) bool { return int(c.alt) == pred.alt }) {
					return false
				}
				previousAlt = pred.alt
				hasPredicate = hasPredicate || pred.semantic != 0
			}
			if !hasPredicate {
				return false
			}
		}
		for _, edge := range seed.edges[edgeOffset : edgeOffset+state.edgeCount] {
			if edge.index > atn.maxTokenType+1 {
				return false
			}
		}
		configOffset += state.configCount
		edgeOffset += state.edgeCount
		predicateOffset += state.predicateCount
	}
	return true
}

func remapSeedContext(ids []pcID, id pcID) pcID {
	if id == pcNilID {
		return pcNilID
	}
	return ids[id]
}

// The caller holds statesMu. Publish the start only after all state spans
// and edge tables are initialized, so predictors can continue lock-free.
func installSeedDFA(dfa *DFA, seed seedDFA, atn *ATN, arena *pcArena, ids []pcID, contexts *pcStore, semanticIDs []uint16) {
	states := make([]*DFAState, len(seed.states))
	storage := &dfaConfigStore{atn: atn}
	dfa.parserStorage = storage
	configOffset, predicateOffset := 0, 0
	contexts.mu.Lock()
	for i, column := range seed.states {
		state := &DFAState{
			prediction: column.prediction, isAcceptState: column.flags&seedAccept != 0,
			requiresFullContext: column.flags&seedConflict != 0, seedAcceptCount: column.altCount,
		}
		span := &state.parserConfigs
		span.flags = column.flags & (dfaFullContext | dfaHasSemantics | dfaDipsOuter)
		if column.altCount != 0 {
			span.uniqueAlt = uint16(column.prediction)
			state.configHash = int(uint32(column.leafHash))
		} else {
			configs := seed.configs[configOffset : configOffset+column.configCount]
			configOffset += column.configCount
			out := storage.reserve(span, len(configs))
			span.contexts = contexts
			for j := range configs {
				config := &configs[j]
				config.ctxID = remapSeedContext(ids, config.ctxID)
				config.semID = semanticIDs[config.semID]
				out[j] = *config
				out[j].ctxID = arena.publishShared(contexts, config.ctxID)
			}
			set := simConfigSet{configs: configs}
			state.configHash = set.hash(atn, arena)
			if state.requiresFullContext {
				span.conflictingAlts = set.alts()
			} else if state.isAcceptState {
				span.uniqueAlt = configs[0].alt
			}
		}
		if column.predicateCount != 0 {
			predictions := seed.predictions[predicateOffset : predicateOffset+column.predicateCount]
			predicateOffset += column.predicateCount
			values := make([]PredPrediction, len(predictions))
			state.predicates = make([]*PredPrediction, len(predictions))
			for j, pred := range predictions {
				values[j] = PredPrediction{alt: pred.alt, pred: atn.simSemantics.get(semanticIDs[pred.semantic])}
				state.predicates[j] = &values[j]
			}
		}
		dfa.appendScalarState(state)
		states[i] = state
	}
	contexts.mu.Unlock()
	edgeOffset := 0
	for i, column := range seed.states {
		if column.edgeCount > 0 {
			end := edgeOffset + column.edgeCount
			states[i].edges.Store(seedEdgeTable(seed.edges[edgeOffset:end], states, atn.maxTokenType+2, false))
			edgeOffset = end
		}
	}
	root := states[seed.starts[0].target]
	if seed.precedence {
		root = NewDFAState(-1, nil)
		size := seed.starts[len(seed.starts)-1].index + 1
		root.edges.Store(seedEdgeTable(seed.starts, states, size, true))
	}
	dfa.setS0(root)
}

func seedEdgeTable(edges []seedEdge, states []*DFAState, size int, precedence bool) *dfaEdgeTable {
	target := func(index int) *DFAState {
		if index < 0 {
			return ATNSimulatorError
		}
		return states[index]
	}
	table := &dfaEdgeTable{size: size}
	if len(edges) <= 8 || precedence {
		table.compact = make([]dfaCompactEdge, len(edges))
		for i, edge := range edges {
			table.compact[i] = dfaCompactEdge{idx: int32(edge.index), target: target(edge.target)}
		}
	} else {
		table.slots = make([]atomic.Pointer[DFAState], size)
		for _, edge := range edges {
			table.slots[edge.index].Store(target(edge.target))
		}
	}
	return table
}
