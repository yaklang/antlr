// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"fmt"
	"sync/atomic"
)

// PredPrediction maps a predicate to a predicted alternative.
type PredPrediction struct {
	alt  int
	pred SemanticContext
}

func NewPredPrediction(pred SemanticContext, alt int) *PredPrediction {
	return &PredPrediction{alt: alt, pred: pred}
}

func (p *PredPrediction) String() string {
	return "(" + fmt.Sprint(p.pred) + ", " + fmt.Sprint(p.alt) + ")"
}

// The slots have a fixed length once published. Writers hold the ATN edge lock
// when replacing a table or updating a slot.
type dfaEdgeTable struct {
	slots   []atomic.Pointer[DFAState]
	compact []dfaCompactEdge
	size    int
}

type dfaCompactEdge struct {
	target *DFAState
	idx    int32
}

// DFAState represents a set of possible [ATN] configurations. As Aho, Sethi,
// Ullman p. 117 says: "The DFA uses its state to keep track of all possible
// states the ATN can be in after reading each input symbol. That is to say,
// after reading input a1, a2,..an, the DFA is in a state that represents the
// subset T of the states of the ATN that are reachable from the ATN's start
// state along some path labeled a1a2..an."
//
// In conventional NFA-to-DFA conversion, therefore, the subset T would be a bitset representing the set of
// states the [ATN] could be in. We need to track the alt predicted by each state
// as well, however. More importantly, we need to maintain a stack of states,
// tracking the closure operations as they jump from rule to rule, emulating
// rule invocations (method calls). I have to add a stack to simulate the proper
// lookahead sequences for the underlying LL grammar from which the ATN was
// derived.
//
// I use a set of [ATNConfig] objects, not simple states. An [ATNConfig] is both a
// state (ala normal conversion) and a [RuleContext] describing the chain of rules
// (if any) followed to arrive at that state.
//
// A [DFAState] may have multiple references to a particular state, but with
// different [ATN] contexts (with same or different alts) meaning that state was
// reached via a different set of rule invocations.
type DFAState struct {
	stateNumber   int
	configs       *ATNConfigSet
	parserConfigs dfaParserConfigSpan
	lexerConfigs  *dfaLexerConfigs
	configHash    int
	cacheRevision uint64

	// edges elements point to the target of the symbol. Shift up by 1 so (-1)
	// Token.EOF maps to the first element.
	edges atomic.Pointer[dfaEdgeTable]

	isAcceptState bool
	// Seeded accept leaves retain the count to reproduce GetAltSet without configs.
	seedAcceptCount uint32

	// prediction is the 'ttype' we match or alt we predict if the state is 'accept'.
	// Set to ATN.INVALID_ALT_NUMBER when predicates != nil or
	// requiresFullContext.
	prediction int

	lexerActionExecutor *LexerActionExecutor

	// requiresFullContext indicates it was created during an SLL prediction that
	// discovered a conflict between the configurations in the state. Future
	// ParserATNSimulator.execATN invocations immediately jump doing
	// full context prediction if true.
	requiresFullContext bool

	// predicates is the predicates associated with the ATN configurations of the
	// DFA state during SLL parsing. When we have predicates, requiresFullContext
	// is false, since full context prediction evaluates predicates on-the-fly. If
	// d is
	// not nil, then prediction is ATN.INVALID_ALT_NUMBER.
	//
	// We only use these for non-requiresFullContext but conflicting states. That
	// means we know from the context (it's $ or we don't dip into outer context)
	// that it's an ambiguity not a conflict.
	//
	// This list is computed by
	// ParserATNSimulator.predicateDFAState.
	predicates []*PredPrediction
}

func NewDFAState(stateNumber int, configs *ATNConfigSet) *DFAState {
	if configs == nil {
		configs = NewATNConfigSet(false)
	}

	return &DFAState{configs: configs, stateNumber: stateNumber}
}

// GetAltSet gets the set of all alts mentioned by all ATN configurations in d.
func (d *DFAState) GetAltSet() []int {
	var alts []int
	if d.seedAcceptCount != 0 {
		alts = make([]int, d.seedAcceptCount)
		for i := range alts {
			alts[i] = d.prediction
		}
		return alts
	}

	if span := d.parserConfigs; span.store != nil {
		if span.length == 0 {
			return nil
		}
		alts = make([]int, span.length)
		for i, config := range span.configs() {
			alts[i] = int(config.alt)
		}
		return alts
	}
	if span := d.lexerConfigs; span != nil {
		if len(span.configs) == 0 {
			return nil
		}
		alts = make([]int, len(span.configs))
		for i, config := range span.configs {
			alts[i] = int(config.alt)
		}
		return alts
	}
	if d.configs != nil {
		for i := range d.configs.configs {
			alts = append(alts, d.configs.configAt(i).GetAlt())
		}
	}

	if len(alts) == 0 {
		return nil
	}

	return alts
}

func (d *DFAState) hasEdges() bool {
	return d.edges.Load() != nil
}

func (d *DFAState) numEdges() int {
	tbl := d.edges.Load()
	if tbl == nil {
		return 0
	}
	if tbl.compact != nil {
		return tbl.size
	}
	return len(tbl.slots)
}

func (d *DFAState) getExistingEdge(i int) *DFAState {
	return d.edges.Load().get(i)
}

func (tbl *dfaEdgeTable) get(i int) *DFAState {
	if tbl == nil || i < 0 {
		return nil
	}
	if tbl.compact == nil {
		if i < len(tbl.slots) {
			return tbl.slots[i].Load()
		}
		return nil
	}
	if i < tbl.size {
		for _, edge := range tbl.compact {
			if int(edge.idx) == i {
				return edge.target
			}
		}
	}
	return nil
}

func (tbl *dfaEdgeTable) getDense(i int) *DFAState {
	if tbl == nil || uint(i) >= uint(len(tbl.slots)) {
		return nil
	}
	return tbl.slots[i].Load()
}

func (d *DFAState) getIthEdge(i int) *DFAState {
	return d.getExistingEdge(i)
}

func (d *DFAState) initEdges(n int) {
	d.edges.Store(&dfaEdgeTable{slots: make([]atomic.Pointer[DFAState], n)})
}

func (d *DFAState) growEdgesTo(minLen int) {
	old := d.edges.Load()
	if old != nil {
		if old.compact != nil {
			if minLen > old.size {
				d.edges.Store(&dfaEdgeTable{compact: old.compact, size: minLen})
			}
			return
		}
		if len(old.slots) >= minLen {
			return
		}
	}
	// Grow geometrically so filling consecutive precedence levels takes linear total work.
	if old != nil {
		minLen = max(minLen, 2*len(old.slots))
	}
	newTbl := &dfaEdgeTable{slots: make([]atomic.Pointer[DFAState], minLen)}
	if old != nil {
		for i := range old.slots {
			if edge := old.slots[i].Load(); edge != nil {
				newTbl.slots[i].Store(edge)
			}
		}
	}
	d.edges.Store(newTbl)
}

func (d *DFAState) setIthEdge(i int, edge *DFAState) {
	tbl := d.edges.Load()
	if tbl.compact != nil {
		d.setParserEdge(i, edge, tbl.size)
		return
	}
	tbl.slots[i].Store(edge)
}

// setParserEdge is called with edgeMu held. Readers only see fully initialized
// compact snapshots or dense tables whose slots can be updated atomically.
func (d *DFAState) setParserEdge(i int, target *DFAState, size int) {
	old := d.edges.Load()
	if old != nil && old.compact == nil {
		old.slots[i].Store(target)
		return
	}
	var edges []dfaCompactEdge
	if old != nil {
		edges = old.compact
	}
	pos := 0
	for pos < len(edges) && int(edges[pos].idx) < i {
		pos++
	}
	exists := pos < len(edges) && int(edges[pos].idx) == i
	if exists && edges[pos].target == target {
		return
	}
	if !exists && (len(edges) == 8 || i > 1<<31-1) {
		table := &dfaEdgeTable{slots: make([]atomic.Pointer[DFAState], size)}
		for _, edge := range edges {
			table.slots[edge.idx].Store(edge.target)
		}
		table.slots[i].Store(target)
		d.edges.Store(table)
		return
	}
	n := len(edges)
	if !exists {
		if target == nil {
			return
		}
		n++
	} else if target == nil {
		n--
	}
	capacity := max(2, cap(edges))
	if n > capacity {
		capacity *= 2
	}
	compact := make([]dfaCompactEdge, n, capacity)
	copy(compact, edges[:pos])
	if target == nil {
		copy(compact[pos:], edges[pos+1:])
	} else {
		compact[pos] = dfaCompactEdge{target: target, idx: int32(i)}
		if exists {
			copy(compact[pos+1:], edges[pos+1:])
		} else {
			copy(compact[pos+1:], edges[pos:])
		}
	}
	d.edges.Store(&dfaEdgeTable{compact: compact, size: size})
}

func (d *DFAState) setPrediction(v int) {
	d.prediction = v
}

func (d *DFAState) String() string {
	var s string
	if d.isAcceptState {
		if d.predicates != nil {
			s = "=>" + fmt.Sprint(d.predicates)
		} else {
			s = "=>" + fmt.Sprint(d.prediction)
		}
	}

	return fmt.Sprintf("%d:%s%s", d.stateNumber, fmt.Sprint(d.configSet()), s)
}

func (d *DFAState) Hash() int {
	if d.configs == nil {
		return hashDFAConfigs(d.configHash)
	}
	return hashDFAConfigs(d.configs.Hash())
}

func hashDFAConfigs(configsHash int) int {
	h := murmurInit(7)
	h = murmurUpdate(h, configsHash)
	return murmurFinish(h, 1)
}

// Equals returns whether d equals other. Two DFAStates are equal if their ATN
// configuration sets are the same. This method is used to see if a state
// already exists.
//
// Because the number of alternatives and number of ATN configurations are
// finite, there is a finite number of DFA states that can be processed. This is
// necessary to show that the algorithm terminates.
//
// Cannot test the DFA state numbers here because in
// ParserATNSimulator.addDFAState we need to know if any other state exists that
// has d exact set of ATN configurations. The stateNumber is irrelevant.
func (d *DFAState) Equals(o Collectable[*DFAState]) bool {
	if d == o {
		return true
	}

	other := o.(*DFAState)
	if d.seedAcceptCount != 0 || other.seedAcceptCount != 0 {
		// Elided configurations cannot establish exact public config equality.
		return false
	}
	return d.configSet().Equals(other.configSet())
}
