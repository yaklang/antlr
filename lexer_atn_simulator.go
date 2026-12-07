// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

//goland:noinspection GoUnusedGlobalVariable
var (
	LexerATNSimulatorMinDFAEdge = 0
	LexerATNSimulatorMaxDFAEdge = 127 // forces unicode to stay in ATN

	LexerATNSimulatorMatchCalls = 0
)

type ILexerATNSimulator interface {
	IATNSimulator

	reset()
	Match(input CharStream, mode int) int
	GetCharPositionInLine() int
	GetLine() int
	GetText(input CharStream) string
	Consume(input CharStream)
}

type LexerATNSimulator struct {
	BaseATNSimulator

	recog              Lexer
	scratch            *lexerSimScratch
	flat               *flatATN
	startIndex         int
	Line               int
	CharPositionInLine int
	mode               int
	prevAccept         *SimState
	MatchCalls         int
}

func NewLexerATNSimulator(recog Lexer, atn *ATN, decisionToDFA []*DFA, sharedContextCache *PredictionContextCache) *LexerATNSimulator {
	l := &LexerATNSimulator{
		BaseATNSimulator: BaseATNSimulator{
			atn:                atn,
			sharedContextCache: sharedContextCache,
		},
	}

	l.decisionToDFA = decisionToDFA
	l.recog = recog

	// The current token's starting index into the character stream.
	// Shared across DFA to ATN simulation in case the ATN fails and the
	// DFA did not have a previous accept state. In l case, we use the
	// ATN-generated exception object.
	l.startIndex = -1

	// line number 1..n within the input
	l.Line = 1

	// The index of the character relative to the beginning of the line
	// 0..n-1
	l.CharPositionInLine = 0

	l.mode = LexerDefaultMode

	// Used during DFA/ATN exec to record the most recent accept configuration
	// info
	l.prevAccept = NewSimState()

	return l
}

func (l *LexerATNSimulator) copyState(simulator *LexerATNSimulator) {
	l.CharPositionInLine = simulator.CharPositionInLine
	l.Line = simulator.Line
	l.mode = simulator.mode
	l.startIndex = simulator.startIndex
}

// The built-in streams retain their entire input without markers.
func lexerInputNeedsMark(input CharStream) bool {
	switch input.(type) {
	case *ASCIIInputStream, *InputStream:
		return false
	default:
		return true
	}
}

func (l *LexerATNSimulator) Match(input CharStream, mode int) int {
	l.MatchCalls++
	l.mode = mode
	if lexerInputNeedsMark(input) {
		mark := input.Mark()
		defer input.Release(mark)
	}

	l.startIndex = input.Index()
	l.prevAccept.reset()

	dfa := l.decisionToDFA[mode]

	s0 := dfa.getS0()

	if s0 == nil {
		return l.MatchATN(input)
	}

	if !runtimeConfig.lexerATNSimulatorDebug {
		switch in := input.(type) {
		case *ASCIIInputStream:
			return l.matchCachedLexerEdges(in, s0, &in.index, in.data, nil)
		case *InputStream:
			if in.ascii {
				return l.matchCachedLexerEdges(in, s0, &in.index, in.str, nil)
			}
			if len(in.str) > 0 && in.data == nil {
				return l.matchCachedLexerEdgesUTF8(in, s0)
			}
			return l.matchCachedLexerEdges(in, s0, &in.index, "", in.data)
		}
	}
	return l.execATN(input, s0)
}

func (l *LexerATNSimulator) matchCachedLexerEdgesUTF8(in *InputStream, state *DFAState) int {
	pos, line, column := in.index, l.Line, l.CharPositionInLine
	bOff := in.byteOffset(pos)
	accept := *l.prevAccept
	edges := state.edges.Load()
	var target *DFAState
	var ch int
	for {
		if state.isAcceptState {
			accept = SimState{index: pos, line: line, column: column, dfaState: state}
		}
		if uint(bOff) >= uint(len(in.str)) {
			target = nil
			break
		}
		ch = int(in.str[bOff])
		if ch >= utf8.RuneSelf || ch < LexerATNSimulatorMinDFAEdge || ch > LexerATNSimulatorMaxDFAEdge {
			target = nil
			break
		}
		target = edges.getDense(ch - LexerATNSimulatorMinDFAEdge)
		if target == nil || target == ATNSimulatorError {
			break
		}
		pos++
		bOff++
		if ch == '\n' {
			line++
			column = 0
		} else {
			column++
		}
		if target != state {
			state = target
			edges = state.edges.Load()
		}
	}
	in.cachedRune, in.cachedByte = pos, bOff
	*l.prevAccept = accept
	if target == ATNSimulatorError && accept.dfaState != nil && accept.dfaState.lexerActionExecutor == nil {
		in.index, l.Line, l.CharPositionInLine = accept.index, accept.line, accept.column
		return accept.dfaState.prediction
	}
	in.index, l.Line, l.CharPositionInLine = pos, line, column
	if target == ATNSimulatorError {
		return l.failOrAccept(l.prevAccept, in, state, ch)
	}
	return l.execATN(in, state)
}

// Follow published DFA edges over the stream's string or rune buffer. Commit
// the cursor and last accepting state before predicates or actions can observe
// them. execATN handles cache misses and EOF transitions.
func (l *LexerATNSimulator) matchCachedLexerEdges(input CharStream, state *DFAState, index *int, ascii string, runes []rune) int {
	pos, line, column := *index, l.Line, l.CharPositionInLine
	accept := *l.prevAccept
	edges := state.edges.Load()
	var target *DFAState
	var ch int
	for {
		if state.isAcceptState {
			accept = SimState{index: pos, line: line, column: column, dfaState: state}
		}
		if uint(pos) < uint(len(ascii)) {
			ch = int(ascii[pos])
		} else if uint(pos) < uint(len(runes)) {
			ch = int(runes[pos])
		} else {
			break
		}
		if ch < LexerATNSimulatorMinDFAEdge || ch > LexerATNSimulatorMaxDFAEdge {
			break
		}
		target = edges.getDense(ch - LexerATNSimulatorMinDFAEdge)
		if target == nil || target == ATNSimulatorError {
			break
		}
		pos++
		if ch == '\n' {
			line++
			column = 0
		} else {
			column++
		}
		if target != state {
			state = target
			edges = state.edges.Load()
		}
	}
	*l.prevAccept = accept
	if target == ATNSimulatorError && accept.dfaState != nil && accept.dfaState.lexerActionExecutor == nil {
		// No action can observe the speculative cursor. Restore the longest match directly.
		*index, l.Line, l.CharPositionInLine = accept.index, accept.line, accept.column
		return accept.dfaState.prediction
	}
	*index, l.Line, l.CharPositionInLine = pos, line, column
	if target == ATNSimulatorError {
		return l.failOrAccept(l.prevAccept, input, state, ch)
	}
	return l.execATN(input, state)
}

func (l *LexerATNSimulator) reset() {
	l.prevAccept.reset()
	l.startIndex = -1
	l.Line = 1
	l.CharPositionInLine = 0
	l.mode = LexerDefaultMode
}

func (l *LexerATNSimulator) MatchATN(input CharStream) int {
	startState := l.atn.modeToStartState[l.mode]

	if runtimeConfig.lexerATNSimulatorDebug {
		fmt.Println("MatchATN mode " + strconv.Itoa(l.mode) + " start: " + startState.String())
	}
	oldMode := l.mode
	s0Closure := l.computeStartState(input, startState)
	suppressEdge := s0Closure.predicate

	next := l.addDFAState(s0Closure, suppressEdge)
	s0Closure.reset()

	predict := l.execATN(input, next)

	if runtimeConfig.lexerATNSimulatorDebug {
		fmt.Println("DFA after MatchATN: " + l.decisionToDFA[oldMode].ToLexerString())
	}
	return predict
}

func (l *LexerATNSimulator) execATN(input CharStream, ds0 *DFAState) int {

	if runtimeConfig.lexerATNSimulatorDebug {
		fmt.Println("start state closure=" + ds0.configSet().String())
	}
	if ds0.isAcceptState {
		// allow zero-Length tokens
		l.captureSimState(l.prevAccept, input, ds0)
	}
	t := input.LA(1)
	s := ds0 // s is current/from DFA state

	for { // while more work
		if runtimeConfig.lexerATNSimulatorDebug {
			fmt.Println("execATN loop starting closure: " + s.configSet().String())
		}

		// As we move src->trg, src->trg, we keep track of the previous trg to
		// avoid looking up the DFA state again, which is expensive.
		// If the previous target was already part of the DFA, we might
		// be able to avoid doing a reach operation upon t. If s!=nil,
		// it means that semantic predicates didn't prevent us from
		// creating a DFA state. Once we know s!=nil, we check to see if
		// the DFA state has an edge already for t. If so, we can just reuse
		// it's configuration set there's no point in re-computing it.
		// This is kind of like doing DFA simulation within the ATN
		// simulation because DFA simulation is really just a way to avoid
		// computing reach/closure sets. Technically, once we know that
		// we have a previously added DFA state, we could jump over to
		// the DFA simulator. But, that would mean popping back and forth
		// a lot and making things more complicated algorithmically.
		// This optimization makes a lot of sense for loops within DFA.
		// A character will take us back to an existing DFA state
		// that already has lots of edges out of it. e.g., .* in comments.
		target := l.getExistingTargetState(s, t)
		if target == nil {
			target = l.computeTargetState(input, s, t)
			// print("Computed:" + str(target))
		}
		if target == ATNSimulatorError {
			break
		}
		// If l is a consumable input element, make sure to consume before
		// capturing the accept state so the input index, line, and char
		// position accurately reflect the state of the interpreter at the
		// end of the token.
		if t != TokenEOF {
			l.consume(input, t)
		}
		if target.isAcceptState {
			l.captureSimState(l.prevAccept, input, target)
			if t == TokenEOF {
				break
			}
		}
		t = input.LA(1)
		s = target // flip current DFA target becomes new src/from state
	}

	return l.failOrAccept(l.prevAccept, input, s, t)
}

// Get an existing target state for an edge in the DFA. If the target state
// for the edge has not yet been computed or is otherwise not available,
// l method returns {@code nil}.
//
// @param s The current DFA state
// @param t The next input symbol
// @return The existing target DFA state for the given input symbol
// {@code t}, or {@code nil} if the target state for l edge is not
// already cached
func (l *LexerATNSimulator) getExistingTargetState(s *DFAState, t int) *DFAState {
	if t < LexerATNSimulatorMinDFAEdge || t > LexerATNSimulatorMaxDFAEdge {
		return nil
	}

	target := s.getExistingEdge(t - LexerATNSimulatorMinDFAEdge)
	if runtimeConfig.lexerATNSimulatorDebug && target != nil {
		fmt.Println("reuse state " + strconv.Itoa(s.stateNumber) + " edge to " + strconv.Itoa(target.stateNumber))
	}
	return target
}

// computeTargetState computes a target state for an edge in the [DFA], and attempt to add the
// computed state and corresponding edge to the [DFA].
//
// The func returns the computed target [DFA] state for the given input symbol t.
// If this does not lead to a valid [DFA] state, this method
// returns ATNSimulatorError.
func (l *LexerATNSimulator) computeTargetState(input CharStream, s *DFAState, t int) *DFAState {
	reach := l.beginConfigs()
	l.getReachableConfigSet(input, s, reach, t)

	if len(reach.configs) == 0 {
		if !reach.predicate {
			l.addDFAEdge(s, t, ATNSimulatorError, nil)
		}
		return ATNSimulatorError
	}
	target := l.addDFAEdge(s, t, nil, reach)
	reach.reset()
	return target
}

func (l *LexerATNSimulator) failOrAccept(prevAccept *SimState, input CharStream, state *DFAState, t int) int {
	if l.prevAccept.dfaState != nil {
		lexerActionExecutor := prevAccept.dfaState.lexerActionExecutor
		l.accept(input, lexerActionExecutor, l.startIndex, prevAccept.index, prevAccept.line, prevAccept.column)
		return prevAccept.dfaState.prediction
	}

	// if no accept and EOF is first char, return EOF
	if t == TokenEOF && input.Index() == l.startIndex {
		return TokenEOF
	}

	panic(NewLexerNoViableAltException(l.recog, input, l.startIndex, state.configSet()))
}

// getReachableConfigSet when given a starting configuration set, figures out all [ATN] configurations
// we can reach upon input t.
//
// Parameter reach is a return parameter.
func (l *LexerATNSimulator) getReachableConfigSet(input CharStream, state *DFAState, reach *lexerSimConfigSet, t int) {
	var skipAlt uint32
	arena := &l.scratch.arena
	if span := state.lexerConfigs; span != nil {
		for _, config := range span.configs {
			if config.alt == skipAlt && config.nonGreedy {
				continue
			}
			config.ctxID = arena.importShared(span.contexts, config.ctxID)
			if l.reachConfig(input, config, reach, t, config.alt == skipAlt) {
				skipAlt = config.alt
			}
		}
		return
	}
	// States installed by callers through DFA.Put still use public configs.
	for i := range state.configs.configs {
		cfg := state.configs.configAt(i)
		config := lexerSimConfig{
			state: int32(cfg.state.GetStateNumber()), alt: uint32(cfg.alt),
			ctxID: cfg.contextID(arena), nonGreedy: cfg.passedThroughNonGreedyDecision,
			executor: cfg.lexerActionExecutor,
		}
		if l.reachConfig(input, config, reach, t, config.alt == skipAlt) {
			skipAlt = config.alt
		}
	}
}

func (l *LexerATNSimulator) reachConfig(input CharStream, config lexerSimConfig, reach *lexerSimConfigSet, t int, accepted bool) bool {
	if accepted && config.nonGreedy {
		return false
	}
	reachedAccept := false
	edges := l.atn.simEdges(l.flat, config.state)
	for i := 0; i < edges.length(); i++ {
		target := edges.matchingTarget(l.flat, i, t, LexerMaxCharValue)
		if target < 0 {
			continue
		}
		next := l.moveConfig(config, target)
		if next.executor != nil {
			next.executor = next.executor.fixOffsetBeforeMatch(input.Index() - l.startIndex)
		}
		if l.closure(input, next, reach, accepted, true, t == TokenEOF) {
			reachedAccept = true
		}
	}
	return reachedAccept
}

func (l *LexerATNSimulator) accept(input CharStream, lexerActionExecutor *LexerActionExecutor, startIndex, index, line, charPos int) {
	if runtimeConfig.lexerATNSimulatorDebug {
		fmt.Printf("ACTION %v\n", lexerActionExecutor)
	}
	// seek to after last char in token
	input.Seek(index)
	l.Line = line
	l.CharPositionInLine = charPos
	if lexerActionExecutor != nil && l.recog != nil {
		lexerActionExecutor.execute(l.recog, input, startIndex)
	}
}

func (l *LexerATNSimulator) computeStartState(input CharStream, state ATNState) *lexerSimConfigSet {
	configs := l.beginConfigs()
	edges := l.atn.simEdges(l.flat, int32(state.GetStateNumber()))
	for i := 0; i < edges.length(); i++ {
		edge, _ := edges.edge(i)
		target := edge.target
		if edge.kind == TransitionEPSILON {
			target = edge.arg2
		}
		cfg := lexerSimConfig{state: target, alt: uint32(i + 1), ctxID: pcEmptyID}
		l.closure(input, cfg, configs, false, false, false)
	}
	return configs
}

// closure since the alternatives within any lexer decision are ordered by
// preference, this method stops pursuing the closure as soon as an accept
// state is reached. After the first accept state is reached by depth-first
// search from runtimeConfig, all other (potentially reachable) states for
// this rule would have a lower priority.
//
// The func returns true if an accept state is reached.
func (l *LexerATNSimulator) closure(input CharStream, config lexerSimConfig, configs *lexerSimConfigSet,
	accepted, speculative, treatEOFAsEpsilon bool) bool {
	arena := &l.scratch.arena
	if l.ruleStop(config.state) {
		if config.ctxID == pcNilID || arena.hasEmptyPath(config.ctxID) {
			if config.ctxID == pcNilID || arena.isEmpty(config.ctxID) {
				configs.add(config)
				return true
			}
			empty := l.moveConfig(config, config.state)
			empty.ctxID = pcEmptyID
			configs.add(empty)
			accepted = true
		}
		if config.ctxID != pcNilID && !arena.isEmpty(config.ctxID) {
			for i := 0; i < arena.length(config.ctxID); i++ {
				state := arena.returnState(config.ctxID, i)
				if state != BasePredictionContextEmptyReturnState {
					next := l.moveConfig(config, int32(state))
					next.ctxID = arena.parent(config.ctxID, i)
					accepted = l.closure(input, next, configs, accepted, speculative, treatEOFAsEpsilon)
				}
			}
		}
		return accepted
	}
	var epsilonOnly bool
	if l.flat != nil {
		flags := l.flat.flatStates[config.state].flags
		if flags&flatEpsilonCycle != 0 {
			return accepted
		}
		epsilonOnly = flags&flatEpsilonOnly != 0
	} else {
		epsilonOnly = l.atn.states[config.state].GetEpsilonOnlyTransitions()
	}
	if !epsilonOnly && (!accepted || !config.nonGreedy) {
		configs.add(config)
	}
	edges := l.atn.simEdges(l.flat, config.state)
	for i := 0; i < edges.length(); i++ {
		edge, original := edges.edge(i)
		next, ok := l.getEpsilonTarget(input, config, edge, original, configs, speculative, treatEOFAsEpsilon)
		if ok {
			accepted = l.closure(input, next, configs, accepted, speculative, treatEOFAsEpsilon)
		}
	}
	return accepted
}

// Traversing a predicate suppresses caching the edge even if the predicate fails.
func (l *LexerATNSimulator) getEpsilonTarget(input CharStream, config lexerSimConfig, edge flatATNEdge, original Transition,
	configs *lexerSimConfigSet, speculative, treatEOFAsEpsilon bool) (lexerSimConfig, bool) {
	arena := &l.scratch.arena
	switch edge.kind {
	case TransitionRULE:
		config.ctxID = arena.singleton(config.ctxID, int(edge.arg1))
	case TransitionPRECEDENCE:
		panic("Precedence predicates are not supported in lexers.")
	case TransitionPREDICATE:
		configs.predicate = true
		rule, pred := int(edge.arg1), int(edge.arg2)
		if original != nil {
			t := original.(*PredicateTransition)
			rule, pred = t.ruleIndex, t.predIndex
		}
		if !l.evaluatePredicate(input, rule, pred, speculative) {
			return lexerSimConfig{}, false
		}
	case TransitionACTION:
		if config.ctxID == pcNilID || arena.hasEmptyPath(config.ctxID) {
			config.executor = LexerActionExecutorappend(config.executor, l.atn.lexerActions[edge.arg1])
		}
	case TransitionEPSILON:
		return l.moveConfig(config, edge.arg2), true
	case TransitionATOM, TransitionRANGE, TransitionSET:
		if !treatEOFAsEpsilon {
			return lexerSimConfig{}, false
		}
		var matches bool
		if original != nil {
			matches = original.Matches(TokenEOF, 0, LexerMaxCharValue)
		} else {
			matches = l.flat.matches(edge, TokenEOF, 0, LexerMaxCharValue)
		}
		if !matches {
			return lexerSimConfig{}, false
		}
	default:
		return lexerSimConfig{}, false
	}
	return l.moveConfig(config, edge.target), true
}

// evaluatePredicate eEvaluates a predicate specified in the lexer.
//
// If speculative is true, this method was called before
// [consume] for the Matched character. This method should call
// [consume] before evaluating the predicate to ensure position
// sensitive values, including [GetText], [GetLine],
// and [GetColumn], properly reflect the current
// lexer state. This method should restore input and the simulator
// to the original state before returning, i.e. undo the actions made by the
// call to [Consume].
//
// The func returns true if the specified predicate evaluates to true.
func (l *LexerATNSimulator) evaluatePredicate(input CharStream, ruleIndex, predIndex int, speculative bool) bool {
	// assume true if no recognizer was provided
	if l.recog == nil {
		return true
	}
	if !speculative {
		return l.recog.Sempred(nil, ruleIndex, predIndex)
	}
	savedcolumn := l.CharPositionInLine
	savedLine := l.Line
	index := input.Index()
	marker := input.Mark()

	defer func() {
		l.CharPositionInLine = savedcolumn
		l.Line = savedLine
		input.Seek(index)
		input.Release(marker)
	}()

	l.Consume(input)
	return l.recog.Sempred(nil, ruleIndex, predIndex)
}

func (l *LexerATNSimulator) captureSimState(settings *SimState, input CharStream, dfaState *DFAState) {
	settings.index = input.Index()
	settings.line = l.Line
	settings.column = l.CharPositionInLine
	settings.dfaState = dfaState
}

func (l *LexerATNSimulator) addDFAEdge(from *DFAState, tk int, to *DFAState, cfgs *lexerSimConfigSet) *DFAState {
	if to == nil && cfgs != nil {
		// leading to l call, ATNConfigSet.hasSemanticContext is used as a
		// marker indicating dynamic predicate evaluation makes l edge
		// dependent on the specific input sequence, so the static edge in the
		// DFA should be omitted. The target DFAState is still created since
		// execATN has the ability to reSynchronize with the DFA state cache
		// following the predicate evaluation step.
		//
		// TJP notes: next time through the DFA, we see a pred again and eval.
		// If that gets us to a previously created (but dangling) DFA
		// state, we can continue in pure DFA mode from there.
		//
		suppressEdge := cfgs.predicate
		to = l.addDFAState(cfgs, true)

		if suppressEdge {
			return to
		}
	}
	// add the edge
	if tk < LexerATNSimulatorMinDFAEdge || tk > LexerATNSimulatorMaxDFAEdge {
		// Only track edges within the DFA bounds
		return to
	}
	if runtimeConfig.lexerATNSimulatorDebug {
		fmt.Println("EDGE " + from.String() + " -> " + to.String() + " upon " + strconv.Itoa(tk))
	}
	l.atn.edgeMu.Lock()
	defer l.atn.edgeMu.Unlock()
	if !from.hasEdges() {
		// make room for tokens 1..n and -1 masquerading as index 0
		from.initEdges(LexerATNSimulatorMaxDFAEdge - LexerATNSimulatorMinDFAEdge + 1)
	}
	from.setIthEdge(tk-LexerATNSimulatorMinDFAEdge, to) // connect

	return to
}

// Add a NewDFA state if there isn't one with l set of
// configurations already. This method also detects the first
// configuration containing an ATN rule stop state. Later, when
// traversing the DFA, we will know which rule to accept.
func (l *LexerATNSimulator) addDFAState(configs *lexerSimConfigSet, suppressEdge bool) *DFAState {
	arena := &l.scratch.arena
	semHash := SemanticContextNone.Hash()
	hash := 1
	for _, config := range configs.configs {
		hash = hash*31 + config.hash(arena.hash(config.ctxID), semHash)
	}

	dfa := l.decisionToDFA[l.mode]
	dfa.statesMu.Lock()
	defer dfa.statesMu.Unlock()
	dfaHash := hashDFAConfigs(hash)
	existing := dfa.cachedState(dfaHash, func(state *DFAState) bool {
		span := state.lexerConfigs
		if span == nil || span.atn != l.atn || len(span.configs) != len(configs.configs) {
			return false
		}
		for i, config := range span.configs {
			config.ctxID = arena.importShared(span.contexts, config.ctxID)
			if !config.sameKey(configs.configs[i]) {
				return false
			}
		}
		return true
	})
	if existing == nil && dfa.states != nil && len(dfa.states.store[dfaHash]) > 0 {
		legacy := newMaterializedSet(len(configs.configs))
		legacy.ordered = true
		memo := make(map[pcID]*PredictionContext)
		for i, config := range configs.configs {
			legacy.configs[i] = config.materialize(l.atn, arena.materialize(config.ctxID, memo))
		}
		existing, _ = dfa.states.Get(NewDFAState(-1, legacy))
	}
	if existing != nil {
		if !suppressEdge {
			dfa.setS0(existing)
		}
		return existing
	}

	var store *pcStore
	if l.sharedContextCache != nil {
		store = l.sharedContextCache.scalarStore()
	} else {
		if dfa.lexerContexts == nil {
			dfa.lexerContexts = new(pcStore)
		}
		store = dfa.lexerContexts
	}
	span := &dfaLexerConfigs{atn: l.atn, contexts: store, configs: make([]lexerSimConfig, len(configs.configs))}
	state := &DFAState{configHash: hash, lexerConfigs: span}
	store.mu.Lock()
	for i, config := range configs.configs {
		config.ctxID = arena.publishShared(store, config.ctxID)
		span.configs[i] = config
	}
	store.mu.Unlock()
	for _, config := range configs.configs {
		if l.ruleStop(config.state) {
			state.isAcceptState = true
			state.lexerActionExecutor = config.executor
			state.setPrediction(l.atn.ruleToTokenType[l.atn.states[config.state].GetRuleIndex()])
			break
		}
	}
	dfa.appendScalarState(state)
	if !suppressEdge {
		dfa.setS0(state)
	}
	return state
}

func (l *LexerATNSimulator) getDFA(mode int) *DFA {
	return l.decisionToDFA[mode]
}

// GetText returns the text [Match]ed so far for the current token.
func (l *LexerATNSimulator) GetText(input CharStream) string {
	// index is first lookahead char, don't include.
	return input.GetTextFromInterval(NewInterval(l.startIndex, input.Index()-1))
}

func (l *LexerATNSimulator) Consume(input CharStream) {
	l.consume(input, input.LA(1))
}

func (l *LexerATNSimulator) consume(input CharStream, curChar int) {
	if curChar == int('\n') {
		l.Line++
		l.CharPositionInLine = 0
	} else {
		l.CharPositionInLine++
	}
	input.Consume()
}

func (l *LexerATNSimulator) GetCharPositionInLine() int {
	return l.CharPositionInLine
}

func (l *LexerATNSimulator) GetLine() int {
	return l.Line
}

func (l *LexerATNSimulator) GetTokenName(tt int) string {
	if tt == -1 {
		return "EOF"
	}

	var sb strings.Builder
	sb.Grow(6)
	sb.WriteByte('\'')
	sb.WriteRune(rune(tt))
	sb.WriteByte('\'')

	return sb.String()
}

func resetSimState(sim *SimState) {
	sim.index = -1
	sim.line = 0
	sim.column = -1
	sim.dfaState = nil
}

type SimState struct {
	index    int
	line     int
	column   int
	dfaState *DFAState
}

func NewSimState() *SimState {
	s := new(SimState)
	resetSimState(s)
	return s
}

func (s *SimState) reset() {
	resetSimState(s)
}
