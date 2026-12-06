// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"sync/atomic"
	"unsafe"
)

var nextDFARevision atomic.Uint64

// DFA represents the Deterministic Finite Automaton used by the recognizer, including all the states it can
// reach and the transitions between them.
type DFA struct {
	// atnStartState is the ATN state in which this was created
	atnStartState DecisionState

	decision int

	// states is all the DFA states. Use Map to get the old state back; Set can only
	// indicate whether it is there. Go maps implement key hash collisions and so on and are very
	// good, but the DFAState is an object and can't be used directly as the key as it can in say Java
	// amd C#, whereby if the hashcode is the same for two objects, then Equals() is called against them
	// to see if they really are the same object. Hence, we have our own map storage.
	//
	states   *JStore[*DFAState, *ObjEqComparator[*DFAState]]
	statesMu RWMutex
	revision atomic.Uint64

	numstates int

	s0 atomic.Pointer[DFAState]

	// precedenceDfa is the backing field for isPrecedenceDfa and setPrecedenceDfa.
	// True if the DFA is for a precedence decision and false otherwise.
	precedenceDfa atomic.Bool
}

func NewDFA(atnStartState DecisionState, decision int) *DFA {
	dfa := &DFA{
		atnStartState: atnStartState,
		decision:      decision,
		states:        nil, // Lazy initialize
	}
	dfa.revision.Store(nextDFARevision.Add(1))
	if s, ok := atnStartState.(*StarLoopEntryState); ok && s.precedenceRuleDecision {
		dfa.precedenceDfa.Store(true)
		s0 := NewDFAState(-1, NewATNConfigSet(false))
		s0.isAcceptState = false
		s0.requiresFullContext = false
		dfa.s0.Store(s0)
	}
	return dfa
}

// getPrecedenceStartState gets the start state for the current precedence and
// returns the start state corresponding to the specified precedence if a start
// state exists for the specified precedence and nil otherwise. d must be a
// precedence DFA. See also isPrecedenceDfa.
func (d *DFA) getPrecedenceStartState(precedence int) *DFAState {
	if !d.getPrecedenceDfa() {
		panic("only precedence DFAs may contain a precedence start state")
	}

	s0 := d.getS0()
	if s0 == nil {
		return nil
	}
	return s0.getExistingEdge(precedence)
}

// setPrecedenceStartState sets the start state for the current precedence. d
// must be a precedence DFA. See also isPrecedenceDfa.
func (d *DFA) setPrecedenceStartState(precedence int, startState *DFAState) {
	if !d.getPrecedenceDfa() {
		panic("only precedence DFAs may contain a precedence start state")
	}

	if precedence < 0 {
		return
	}

	// Synchronization on s0 here is ok. When the DFA is turned into a
	// precedence DFA, s0 will be initialized once and not updated again. s0.edges
	// is never nil for a precedence DFA.
	s0 := d.getS0()
	s0.growEdgesTo(precedence + 1)
	s0.setIthEdge(precedence, startState)
}

func (d *DFA) getPrecedenceDfa() bool {
	return d.precedenceDfa.Load()
}

// setPrecedenceDfa sets whether d is a precedence DFA. If precedenceDfa differs
// from the current DFA configuration, then d.states is cleared, the initial
// state s0 is set to a new DFAState with an empty outgoing DFAState.edges to
// store the start states for individual precedence values if precedenceDfa is
// true or nil otherwise, and d.precedenceDfa is updated.
func (d *DFA) setPrecedenceDfa(precedenceDfa bool) {
	d.statesMu.Lock()
	defer d.statesMu.Unlock()
	if d.getPrecedenceDfa() != precedenceDfa {
		d.revision.Store(nextDFARevision.Add(1))
		d.states = nil // Lazy initialize
		d.numstates = 0

		if precedenceDfa {
			precedenceState := NewDFAState(-1, NewATNConfigSet(false))
			precedenceState.initEdges(0)
			precedenceState.isAcceptState = false
			precedenceState.requiresFullContext = false
			d.setS0(precedenceState)
		} else {
			d.setS0(nil)
		}

		d.precedenceDfa.Store(precedenceDfa)
	}
}

// Len returns the number of states in d. We use this instead of accessing states directly so that we can implement lazy
// instantiation of the states JMap.
func (d *DFA) Len() int {
	d.statesMu.RLock()
	defer d.statesMu.RUnlock()
	if d.states == nil {
		return 0
	}
	return d.states.Len()
}

// ApproxBytes estimates the retained DFA storage, excluding the shared ATN
// and prediction contexts. Edge sizes are sampled from their atomic snapshots.
func (d *DFA) ApproxBytes() int64 {
	if d == nil {
		return 0
	}
	d.statesMu.RLock()
	defer d.statesMu.RUnlock()
	bytes := int64(unsafe.Sizeof(*d))
	if s0 := d.getS0(); s0 != nil && (d.getPrecedenceDfa() || d.states == nil) {
		bytes += s0.approxBytes()
	}
	if d.states != nil {
		bytes += int64(unsafe.Sizeof(*d.states))
		for _, bucket := range d.states.store {
			// Approximate the hash map's key, value, and bucket overhead.
			bytes += int64(unsafe.Sizeof(int(0)) + unsafe.Sizeof(bucket) + 8)
			bytes += int64(cap(bucket)) * int64(unsafe.Sizeof((*DFAState)(nil)))
			for _, state := range bucket {
				bytes += state.approxBytes()
			}
		}
	}
	return bytes
}

func (d *DFAState) approxBytes() int64 {
	bytes := int64(unsafe.Sizeof(*d))
	if edges := d.edges.Load(); edges != nil {
		bytes += int64(unsafe.Sizeof(*edges)) +
			int64(cap(edges.compact))*int64(unsafe.Sizeof(dfaCompactEdge{})) +
			int64(cap(edges.slots))*int64(unsafe.Sizeof(atomic.Pointer[DFAState]{}))
	}
	if configs := d.configs; configs != nil {
		bytes += int64(unsafe.Sizeof(*configs))
		if unsafe.SliceData(configs.configs) != &configs.configsBuf[0] {
			bytes += int64(cap(configs.configs)) * int64(unsafe.Sizeof(ATNConfig{}))
		}
		if alts := configs.conflictingAlts; alts != nil {
			bytes += int64(unsafe.Sizeof(*alts)) + int64(cap(alts.overflow))*int64(unsafe.Sizeof(uint64(0)))
		}
	}
	bytes += int64(cap(d.predicates))*int64(unsafe.Sizeof((*PredPrediction)(nil))) +
		int64(len(d.predicates))*int64(unsafe.Sizeof(PredPrediction{}))
	return bytes
}

// Get returns a state that matches s if it is present in the DFA state set. We defer to this
// function instead of accessing states directly so that we can implement lazy instantiation of the states JMap.
func (d *DFA) Get(s *DFAState) (*DFAState, bool) {
	d.statesMu.RLock()
	defer d.statesMu.RUnlock()
	if d.states == nil {
		return nil, false
	}
	return d.states.Get(s)
}

func (d *DFA) Put(s *DFAState) (*DFAState, bool) {
	d.statesMu.Lock()
	defer d.statesMu.Unlock()
	if d.states == nil {
		d.states = NewJStore[*DFAState, *ObjEqComparator[*DFAState]](dfaStateEqInst, DFAStateCollection, "DFA via DFA.Put")
	}
	return d.states.Put(s)
}

func (d *DFA) findParserState(configs *ATNConfigSet, alt int, conflict bool) *DFAState {
	d.statesMu.RLock()
	defer d.statesMu.RUnlock()
	if d.states == nil {
		return nil
	}
	// The conflict alts, when present, are the union of the configurations'
	// alts and are implied by Compare. There is no need to allocate a BitSet
	// or a candidate DFAState to find the existing state.
	for _, state := range d.states.store[hashDFAConfigs(configs.Hash())] {
		candidate := state.configs
		if candidate.uniqueAlt == alt && (candidate.conflictingAlts != nil) == conflict &&
			candidate.fullCtx == configs.fullCtx &&
			candidate.hasSemanticContext == configs.hasSemanticContext &&
			candidate.dipsIntoOuterContext == configs.dipsIntoOuterContext &&
			configs.Compare(candidate) {
			return state
		}
	}
	return nil
}

func (d *DFA) getS0() *DFAState {
	return d.s0.Load()
}

func (d *DFA) setS0(s *DFAState) {
	d.s0.Store(s)
}

// sortedStates returns the states in d sorted by their state number, or an empty set if d.states is nil.
func (d *DFA) sortedStates() []*DFAState {
	d.statesMu.RLock()
	defer d.statesMu.RUnlock()
	if d.states == nil {
		return []*DFAState{}
	}
	vs := d.states.SortedSlice(func(i, j *DFAState) bool {
		return i.stateNumber < j.stateNumber
	})

	return vs
}

func (d *DFA) String(literalNames []string, symbolicNames []string) string {
	if d.getS0() == nil {
		return ""
	}

	return NewDFASerializer(d, literalNames, symbolicNames).String()
}

func (d *DFA) ToLexerString() string {
	if d.getS0() == nil {
		return ""
	}

	return NewLexerDFASerializer(d).String()
}

// Clear drops cached states and resets the start state while preserving
// decision metadata and precedence configuration.
func (d *DFA) Clear() {
	d.statesMu.Lock()
	defer d.statesMu.Unlock()
	d.revision.Store(nextDFARevision.Add(1))
	d.states = nil
	d.numstates = 0
	if d.getPrecedenceDfa() {
		precedenceState := NewDFAState(-1, NewATNConfigSet(false))
		precedenceState.initEdges(0)
		precedenceState.isAcceptState = false
		precedenceState.requiresFullContext = false
		d.setS0(precedenceState)
	} else {
		d.setS0(nil)
	}
}
