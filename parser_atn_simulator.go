// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
)

// ClosureBusy is a store of ATNConfigs and is a tiny abstraction layer over
// a standard JStore so that we can use Lazy instantiation of the JStore, mostly
// to avoid polluting the stats module with a ton of JStore instances with nothing in them.
type ClosureBusy struct {
	bMap *JStore[*ATNConfig, Comparator[*ATNConfig]]
	desc string
}

// NewClosureBusy creates a new ClosureBusy instance used to avoid infinite recursion for right-recursive rules
func NewClosureBusy(desc string) *ClosureBusy {
	return &ClosureBusy{
		desc: desc,
	}
}

func (c *ClosureBusy) Put(config *ATNConfig) (*ATNConfig, bool) {
	if c.bMap == nil {
		// yaklang fork: 4.13.1 shipped ClosureBusy with aConfEqInst (ObjEq ->
		// ATNConfig.Hash/Equals), which dedups by the *standard* config equality,
		// whereas ATNConfigSet.configLookup uses aConfCompInst (ATNConfigComparator,
		// the *custom* equality). The mismatch lets closureBusy miss duplicates the
		// config set would merge, so the closure re-explores configs exponentially
		// (observed ~400M configs / 17GB for one 19KB PHP mode-switching file ->
		// 2.2x slower than 4.11.1). Use the same custom comparator as configLookup so
		// closureBusy dedups consistently with the set.
		c.bMap = NewJStore[*ATNConfig, Comparator[*ATNConfig]](aConfCompInst, ClosureBusyCollection, c.desc)
	}
	return c.bMap.Put(config)
}

const (
	closureBusyInitCap = 128
	closureBusyMaxCap  = 2048
)

type closureBusyEntry struct {
	config simConfig
	gen    uint32
}

type closureBusyTable struct {
	slots []closureBusyEntry
	used  int
	gen   uint32
}

func (t *closureBusyTable) reset() {
	t.used = 0
	t.gen++
	if t.gen == 0 {
		clear(t.slots)
		t.gen = 1
	}
}

func (t *closureBusyTable) grow(size int) {
	slots := make([]closureBusyEntry, size)
	mask := uint32(size - 1)
	for _, entry := range t.slots {
		if entry.gen != t.gen {
			continue
		}
		i := entry.config.lookupHash() & mask
		for slots[i].gen == t.gen {
			i = (i + 1) & mask
		}
		slots[i] = entry
	}
	t.slots = slots
}

func (t *closureBusyTable) put(c simConfig) bool {
	if t.slots == nil {
		t.slots = make([]closureBusyEntry, closureBusyInitCap)
	} else if (t.used+1)*10 >= len(t.slots)*7 {
		t.grow(len(t.slots) * 2)
	}
	mask := uint32(len(t.slots) - 1)
	for i := c.lookupHash() & mask; ; i = (i + 1) & mask {
		entry := t.slots[i]
		if entry.gen != t.gen {
			t.slots[i] = closureBusyEntry{c, t.gen}
			t.used++
			return false
		}
		if entry.config.sameKey(c) {
			return true
		}
	}
}

type altSubsetEntry struct {
	stateNum int
	ctxID    pcID
	minAlt   int
	gen      uint32
	multi    bool
}

type altSubsetTable struct {
	slots   []altSubsetEntry
	indices []int
	gen     uint32
}

type parserSimScratch struct {
	closureBusy        closureBusyTable
	altSubsetScratch   altSubsetTable
	configSets         [3]simConfigSet
	pcArena            pcArena
	precedenceContexts map[int32]pcID
	llDecisions        []llDecisionEntry
}

var parserSimScratchPool = sync.Pool{
	New: func() any { return new(parserSimScratch) },
}

// Keep one bounded scalar scratch across collections. The sync.Pool absorbs
// simultaneous parses without leaving a large victim buffer per worker.
var parserSimScratchSpare atomic.Pointer[parserSimScratch]

type ParserATNSimulator struct {
	BaseATNSimulator

	parser          Parser
	predictionMode  int
	input           TokenStream
	startIndex      int
	dfa             *DFA
	outerContext    ParserRuleContext
	scratch         *parserSimScratch
	flat            *flatATN
	fcEvaluatedPred bool
}

//goland:noinspection GoUnusedExportedFunction
func NewParserATNSimulator(parser Parser, atn *ATN, decisionToDFA []*DFA, sharedContextCache *PredictionContextCache) *ParserATNSimulator {

	p := &ParserATNSimulator{
		BaseATNSimulator: BaseATNSimulator{
			atn:                atn,
			sharedContextCache: sharedContextCache,
		},
	}

	p.parser = parser
	p.decisionToDFA = decisionToDFA
	// SLL, LL, or LL + exact ambig detection?//
	p.predictionMode = PredictionModeLL
	// LAME globals to avoid parameters!!!!! I need these down deep in predTransition
	p.input = nil
	p.startIndex = 0
	p.outerContext = nil
	p.dfa = nil
	return p
}

func (p *ParserATNSimulator) GetPredictionMode() int {
	return p.predictionMode
}

func (p *ParserATNSimulator) SetPredictionMode(v int) {
	p.predictionMode = v
}

func (p *ParserATNSimulator) ensureScratch() *parserSimScratch {
	if p.scratch == nil {
		p.scratch = parserSimScratchSpare.Swap(nil)
		if p.scratch == nil {
			p.scratch = parserSimScratchPool.Get().(*parserSimScratch)
		}
	}
	return p.scratch
}

func (p *ParserATNSimulator) reset() {
	if p.scratch != nil {
		for i := range p.scratch.configSets {
			p.scratch.configSets[i].reset(false)
		}
	}
}

func (p *ParserATNSimulator) resetContextArena() {
	if p.scratch.pcArena.reset() {
		clear(p.scratch.llDecisions)
	}
}

func (p *ParserATNSimulator) DetachCaches() {
	p.BaseATNSimulator.DetachCaches()
	// A listener can detach during a prediction. Return its scratch only
	// after the active call is done accessing it.
	if p.input == nil {
		p.releaseScratch()
	}
}

func (p *ParserATNSimulator) releaseScratch() {
	s := p.scratch
	if s == nil {
		return
	}
	for i := range s.configSets {
		set := &s.configSets[i]
		set.reset(false)
		set.configs = resetArenaSlice(set.configs, 16384)
		set.lookup = resetArenaSlice(set.lookup, 32768)
	}
	if len(s.closureBusy.slots) > closureBusyMaxCap {
		s.closureBusy = closureBusyTable{}
	} else {
		clear(s.closureBusy.slots)
		s.closureBusy.used = 0
	}
	if len(s.altSubsetScratch.slots) > 4096 {
		s.altSubsetScratch = altSubsetTable{}
	}
	s.altSubsetScratch.indices = resetArenaSlice(s.altSubsetScratch.indices, 4096)
	s.precedenceContexts = nil
	s.pcArena.trimForPool()
	p.resetContextArena()
	p.scratch = nil
	if !parserSimScratchSpare.CompareAndSwap(nil, s) {
		s.pcArena.trimForVictimPool()
		parserSimScratchPool.Put(s)
	}
}

func (p *ParserATNSimulator) needsClonedReportSet() bool {
	return p.parser != nil && !ignoresPredictionReports(p.parser.GetErrorListenerDispatch())
}

func predictionReportDebugEnabled() bool {
	return runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorRetryDebug ||
		runtimeConfig.parserATNSimulatorTraceATNSim || runtimeConfig.parserATNSimulatorDFADebug
}

func (p *ParserATNSimulator) allocTransientConfigSet(fullCtx bool, excludeA, excludeB *simConfigSet) *simConfigSet {
	for i := range p.scratch.configSets {
		s := &p.scratch.configSets[i]
		if s != excludeA && s != excludeB {
			s.reset(fullCtx)
			return s
		}
	}
	panic("no available transient configuration set")
}

func (p *ParserATNSimulator) materializeTransientSet(s *simConfigSet) *ATNConfigSet {
	out := newMaterializedSet(len(s.configs))
	out.fullCtx, out.uniqueAlt = s.fullCtx, s.uniqueAlt
	out.hasSemanticContext, out.dipsIntoOuterContext = s.hasSemanticContext, s.dipsIntoOuterContext
	memo := make(map[pcID]*PredictionContext)
	for i, config := range s.configs {
		out.configs[i] = config.materialize(p.atn, p.scratch.pcArena.materialize(config.ctxID, memo))
	}
	if len(out.configs) > atnConfigInlineLookupCap {
		out.rebuildLookup(nextPowerOfTwo(2 * len(out.configs)))
	}
	return out
}

func (p *ParserATNSimulator) cachedRuleContextID(outerContext RuleContext) pcID {
	if outerContext == nil || outerContext == ParserRuleContextEmpty {
		return pcEmptyID
	}
	parent := outerContext.GetParent()
	if parent == nil {
		return pcEmptyID
	}
	parentID := p.cachedRuleContextID(parent.(RuleContext))
	state := int32(outerContext.GetInvokingState())
	if p.flat != nil {
		return p.scratch.pcArena.singleton(parentID, int(p.flat.edges(state)[0].arg1))
	}
	transition := atnTransitions(p.atn.states[state])[0].(*RuleTransition)
	return p.ensureScratch().pcArena.singleton(parentID, transition.followState.GetStateNumber())
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) AdaptivePredict(parser *BaseParser, input TokenStream, decision int, outerContext ParserRuleContext) int {
	var alt int
	var profile *decisionProfileRun
	if decisionProfileEnabled.Load() {
		run := p.startDecisionProfile(decision)
		profile = &run
		defer func() { run.finish(alt != ATNInvalidAltNumber) }()
	}

	if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorTraceATNSim {
		fmt.Println("adaptivePredict decision " + strconv.Itoa(decision) +
			" exec LA(1)==" + p.getLookaheadName(input) +
			" line " + strconv.Itoa(input.LT(1).GetLine()) + ":" +
			strconv.Itoa(input.LT(1).GetColumn()))
	}
	p.startIndex = input.Index()
	dfa := p.decisionToDFA[decision]
	m := input.Mark()
	index := input.Index()

	scratch := p.ensureScratch()
	if scratch.pcArena.atWatermark() {
		p.resetContextArena()
	}

	p.flat = p.atn.flat.Load()
	p.input = input
	p.outerContext = outerContext
	p.dfa = dfa
	defer func() {
		p.input = nil
		p.dfa = nil
		p.outerContext = nil
		p.flat = nil
		if p.decisionToDFA == nil {
			p.releaseScratch()
		}

		input.Seek(index)
		input.Release(m)
	}()

	// Now we are certain to have a specific decision's DFA
	// But, do we still need an initial state?
	var s0 *DFAState
	if dfa.getPrecedenceDfa() {
		// the start state for a precedence DFA depends on the current
		// parser precedence, and is provided by a DFA method.
		s0 = dfa.getPrecedenceStartState(p.parser.GetPrecedence())
	} else {
		// the start state for a "regular" DFA is just s0
		s0 = dfa.getS0()
	}

	if s0 == nil {
		if outerContext == nil {
			outerContext = ParserRuleContextEmpty
		}
		if runtimeConfig.parserATNSimulatorDebug {
			fmt.Println("predictATN decision " + strconv.Itoa(dfa.decision) +
				" exec LA(1)==" + p.getLookaheadName(input) +
				", outerContext=" + outerContext.String(p.parser.GetRuleNames(), nil))
		}
		fullCtx := false
		s0Closure := p.computeStartState(dfa.atnStartState, ParserRuleContextEmpty, fullCtx, profile)

		p.atn.stateMu.Lock()
		if dfa.getPrecedenceDfa() {
			// Re-check under the lock so concurrent parsers share the same start state.
			if existing := dfa.getPrecedenceStartState(p.parser.GetPrecedence()); existing != nil {
				s0 = existing
			} else {
				// Apply the precedence filter directly to the local s0Closure snapshot
				// rather than mutating the shared dfa.getS0().configs under concurrent reads.
				s0Closure = p.applyPrecedenceFilter(s0Closure)
				if profile != nil {
					profile.addConfigs(len(s0Closure.configs))
				}
				precedence := p.parser.GetPrecedence()
				dfa.statesMu.Lock()
				s0 = p.addDFAStateLocked(dfa, s0Closure, ATNInvalidAltNumber, false)
				p.atn.edgeMu.Lock()
				dfa.setPrecedenceStartState(precedence, s0)
				p.atn.edgeMu.Unlock()
				dfa.statesMu.Unlock()
			}
		} else {
			if existing := dfa.getS0(); existing != nil {
				s0 = existing
			} else {
				dfa.statesMu.Lock()
				s0 = p.addDFAStateLocked(dfa, s0Closure, ATNInvalidAltNumber, false)
				dfa.setS0(s0)
				dfa.statesMu.Unlock()
			}
		}
		p.atn.stateMu.Unlock()
	}

	alt, re := p.execATN(dfa, s0, input, index, outerContext, profile)
	parser.SetError(re)
	if runtimeConfig.parserATNSimulatorDebug {
		fmt.Println("DFA after predictATN: " + dfa.String(p.parser.GetLiteralNames(), nil))
	}
	return alt

}

// execATN performs ATN simulation to compute a predicted alternative based
// upon the remaining input, but also updates the DFA cache to avoid
// having to traverse the ATN again for the same input sequence.
//
// There are some key conditions we're looking for after computing a new
// set of ATN configs (proposed DFA state):
//
//   - If the set is empty, there is no viable alternative for current symbol
//   - Does the state uniquely predict an alternative?
//   - Does the state have a conflict that would prevent us from
//     putting it on the work list?
//
// We also have some key operations to do:
//
//   - Add an edge from previous DFA state to potentially NewDFA state, D,
//   - Upon current symbol but only if adding to work list, which means in all
//     cases except no viable alternative (and possibly non-greedy decisions?)
//   - Collecting predicates and adding semantic context to DFA accept states
//   - adding rule context to context-sensitive DFA accept states
//   - Consuming an input symbol
//   - Reporting a conflict
//   - Reporting an ambiguity
//   - Reporting a context sensitivity
//   - Reporting insufficient predicates
//
// Cover these cases:
//
//   - dead end
//   - single alt
//   - single alt + predicates
//   - conflict
//   - conflict + predicates
//
//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) execATN(dfa *DFA, s0 *DFAState, input TokenStream, startIndex int, outerContext ParserRuleContext, profile *decisionProfileRun) (int, RecognitionException) {

	if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorTraceATNSim {
		fmt.Println("execATN decision " + strconv.Itoa(dfa.decision) +
			", DFA state " + s0.String() +
			", LA(1)==" + p.getLookaheadName(input) +
			" line " + strconv.Itoa(input.LT(1).GetLine()) + ":" + strconv.Itoa(input.LT(1).GetColumn()))
	}

	previousD := s0

	if runtimeConfig.parserATNSimulatorDebug {
		fmt.Println("s0 = " + s0.String())
	}
	t := input.LA(1)
	for { // for more work
		D := p.getExistingTargetState(previousD, t)
		if D == nil {
			D = p.computeTargetState(dfa, previousD, t, profile)
		}
		if D == ATNSimulatorError {
			// if any configs in previous dipped into outer context, that
			// means that input up to t actually finished entry rule
			// at least for SLL decision. Full LL doesn't dip into outer
			// so don't need special case.
			// We will get an error no matter what so delay until after
			// decision better error message. Also, no reachable target
			// ATN states in SLL implies LL will also get nowhere.
			// If conflict in states that dip out, choose min since we
			// will get error no matter what.
			offending := input.LT(1)
			input.Seek(startIndex)
			alt := p.getSynValidOrSemInvalidAltThatFinishedDecisionEntryRule(p.dfaConfigs(previousD), outerContext)
			if alt != ATNInvalidAltNumber {
				return alt, nil
			}
			e := NewNoViableAltException(p.parser, input, input.Get(startIndex), offending, previousD.configSet(), outerContext)
			p.parser.SetError(e)
			return ATNInvalidAltNumber, e
		}
		if D.requiresFullContext && p.predictionMode != PredictionModeSLL {
			// IF PREDS, MIGHT RESOLVE TO SINGLE ALT => SLL (or syntax error)
			conflictingAlts := D.conflictingAlts()
			if D.predicates != nil {
				if runtimeConfig.parserATNSimulatorDebug {
					fmt.Println("DFA state has preds in DFA sim LL fail-over")
				}
				conflictIndex := input.Index()
				if conflictIndex != startIndex {
					input.Seek(startIndex)
				}
				conflictingAlts = p.evalSemanticContext(D.predicates, outerContext, true)
				if conflictingAlts.length() == 1 {
					if runtimeConfig.parserATNSimulatorDebug {
						fmt.Println("Full LL avoided")
					}
					return conflictingAlts.minValue(), nil
				}
				if conflictIndex != startIndex {
					// restore the index so Reporting the fallback to full
					// context occurs with the index at the correct spot
					input.Seek(conflictIndex)
				}
			}
			if runtimeConfig.parserATNSimulatorDFADebug {
				fmt.Println("ctx sensitive state " + outerContext.String(nil, nil) + " in " + D.String())
			}
			report := predictionReportDebugEnabled() || p.needsClonedReportSet()
			var entry llDecisionEntry
			var trace *llDecisionEntry
			if !report && p.canCacheLLDecision(dfa, D) {
				trace = &entry
				entry.gen = p.scratch.pcArena.gen
				entry.revision = D.cacheRevision
				if entry.revision == 0 {
					entry.revision = dfa.revision.Load()
				}
				entry.decision = uint16(dfa.decision)
				entry.dfaState = int32(D.stateNumber)
				entry.outerCtxID = p.cachedRuleContextID(outerContext)
				if alt := p.lookupLLDecision(input, startIndex, entry); alt != ATNInvalidAltNumber {
					if profile != nil {
						profile.counts.FullContextCalls++
					}
					return alt, nil
				}
			}
			p.fcEvaluatedPred = false
			s0Closure := p.computeStartState(dfa.atnStartState, outerContext, true, profile)
			if report {
				p.ReportAttemptingFullContext(dfa, conflictingAlts, D.configSet(), startIndex, input.Index())
			}
			alt, re := p.execATNWithFullContext(dfa, D, s0Closure, input, startIndex, outerContext, profile, trace)
			if trace != nil && re == nil && !p.fcEvaluatedPred {
				p.storeLLDecision(entry, alt, input.Index()-startIndex+1)
			}
			return alt, re
		}
		if D.isAcceptState {
			if D.predicates == nil {
				return D.prediction, nil
			}
			stopIndex := input.Index()
			input.Seek(startIndex)
			alts := p.evalSemanticContext(D.predicates, outerContext, true)

			switch alts.length() {
			case 0:
				return ATNInvalidAltNumber, p.noViableAlt(input, outerContext, D.configSet(), startIndex)
			case 1:
				return alts.minValue(), nil
			default:
				// Report ambiguity after predicate evaluation to make sure the correct set of ambig alts is Reported.
				if predictionReportDebugEnabled() || p.needsClonedReportSet() {
					p.ReportAmbiguity(dfa, D, startIndex, stopIndex, false, alts, D.configSet())
				}
				return alts.minValue(), nil
			}
		}
		previousD = D

		if t != TokenEOF {
			input.Consume()
			t = input.LA(1)
		}
	}
}

// Get an existing target state for an edge in the DFA. If the target state
// for the edge has not yet been computed or is otherwise not available,
// p method returns {@code nil}.
//
// @param previousD The current DFA state
// @param t The next input symbol
// @return The existing target DFA state for the given input symbol
// {@code t}, or {@code nil} if the target state for p edge is not
// already cached

func (p *ParserATNSimulator) getExistingTargetState(previousD *DFAState, t int) *DFAState {
	return previousD.getExistingEdge(t + 1)
}

// Compute a target state for an edge in the DFA, and attempt to add the
// computed state and corresponding edge to the DFA.
//
// @param dfa The DFA
// @param previousD The current DFA state
// @param t The next input symbol
//
// @return The computed target DFA state for the given input symbol
// {@code t}. If {@code t} does not lead to a valid DFA state, p method
// returns {@link //ERROR}.
//
//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) computeTargetState(dfa *DFA, previousD *DFAState, t int, profile *decisionProfileRun) *DFAState {
	reach := p.computeReachSet(p.dfaConfigs(previousD), t, false, profile)

	if reach == nil {
		p.addDFAEdge(dfa, previousD, t, ATNSimulatorError)
		return ATNSimulatorError
	}
	predictedAlt := p.getUniqueAlt(reach)

	if runtimeConfig.parserATNSimulatorDebug {
		altSubSets := p.debugAltSubsets(reach)
		fmt.Println("SLL altSubSets=" + fmt.Sprint(altSubSets) +
			", previous=" + previousD.configSet().String() +
			", configs=" + p.materializeTransientSet(reach).String() +
			", predict=" + strconv.Itoa(predictedAlt) +
			", allSubsetsConflict=" +
			fmt.Sprint(PredictionModeallSubsetsConflict(altSubSets)) +
			", conflictingAlts=" + reach.alts().String())
	}
	conflict := predictedAlt == ATNInvalidAltNumber && p.hasSLLConflictTerminatingPrediction(p.predictionMode, reach)
	p.atn.stateMu.Lock()
	target := p.addDFAState(dfa, reach, predictedAlt, conflict)
	p.atn.stateMu.Unlock()
	return p.addDFAEdge(dfa, previousD, t, target)
}

func (p *ParserATNSimulator) predicateDFAState(dfaState *DFAState, configs *simConfigSet, decisionState DecisionState) {
	// We need to test all predicates, even in DFA states that
	// uniquely predict alternative.
	nalts := p.atn.simEdges(p.flat, int32(decisionState.GetStateNumber())).length()
	// Update DFA so reach becomes accept state with (predicate,alt)
	// pairs if preds found for conflicting alts
	altsToCollectPredsFrom := dfaState.conflictingAlts()
	if configs.uniqueAlt != ATNInvalidAltNumber {
		altsToCollectPredsFrom = NewBitSet()
		altsToCollectPredsFrom.add(configs.uniqueAlt)
	}
	altToPred := p.getPredsForAmbigAlts(altsToCollectPredsFrom, configs, nalts)
	if altToPred != nil {
		dfaState.predicates = p.getPredicatePredictions(altsToCollectPredsFrom, altToPred)
		dfaState.setPrediction(ATNInvalidAltNumber) // make sure we use preds
	} else {
		// There are preds in configs but they might go away
		// when OR'd together like {p}? || NONE == NONE. If neither
		// alt has preds, resolve to min alt
		dfaState.setPrediction(altsToCollectPredsFrom.minValue())
	}
}

// comes back with reach.uniqueAlt set to a valid alt
//
//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) execATNWithFullContext(dfa *DFA, D *DFAState, s0 *simConfigSet, input TokenStream, startIndex int, outerContext ParserRuleContext, profile *decisionProfileRun, trace *llDecisionEntry) (int, RecognitionException) {
	if profile != nil {
		profile.counts.FullContextCalls++
	}

	if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorTraceATNSim {
		fmt.Println("execATNWithFullContext " + p.materializeTransientSet(s0).String())
	}

	fullCtx := true
	foundExactAmbig := false
	var reach *simConfigSet
	previous := s0
	input.Seek(startIndex)
	t := input.LA(1)
	predictedAlt := -1

	for { // for more work
		if trace != nil {
			trace.record(t)
		}
		reach = p.computeReachSet(previous, t, fullCtx, profile)
		if reach == nil {
			if trace != nil {
				trace.k = 0
			}
			// if any configs in previous dipped into outer context, that
			// means that input up to t actually finished entry rule
			// at least for LL decision. Full LL doesn't dip into outer
			// so don't need special case.
			// We will get an error no matter what so delay until after
			// decision better error message. Also, no reachable target
			// ATN states in SLL implies LL will also get nowhere.
			// If conflict in states that dip out, choose min since we
			// will get error no matter what.
			input.Seek(startIndex)
			alt := p.getSynValidOrSemInvalidAltThatFinishedDecisionEntryRule(previous, outerContext)
			if alt != ATNInvalidAltNumber {
				return alt, nil
			}
			return alt, p.noViableAlt(input, outerContext, p.materializeTransientSet(previous), startIndex)
		}
		reach.uniqueAlt = p.getUniqueAlt(reach)
		if runtimeConfig.parserATNSimulatorDebug {
			altSubSets := p.debugAltSubsets(reach)
			fmt.Println("LL altSubSets=" + fmt.Sprint(altSubSets) + ", predict=" +
				strconv.Itoa(PredictionModegetUniqueAlt(altSubSets)) + ", resolvesToJustOneViableAlt=" +
				fmt.Sprint(PredictionModeresolvesToJustOneViableAlt(altSubSets)))
		}
		// unique prediction?
		if reach.uniqueAlt != ATNInvalidAltNumber {
			predictedAlt = reach.uniqueAlt
			break
		}
		if p.predictionMode != PredictionModeLLExactAmbigDetection {
			predictedAlt = p.resolveToSingleViableAlt(reach)
			if predictedAlt != ATNInvalidAltNumber {
				break
			}
		} else {
			// In exact ambiguity mode, we never try to terminate early.
			// Just keeps scarfing until we know what the conflict is
			if alt := p.exactAmbiguousAlt(reach); alt != ATNInvalidAltNumber {
				foundExactAmbig = true
				predictedAlt = alt
				break
			}
			// else there are multiple non-conflicting subsets or
			// we're not sure what the ambiguity is yet.
			// So, keep going.
		}
		previous = reach
		if t != TokenEOF {
			input.Consume()
			t = input.LA(1)
		}
	}
	// If the configuration set uniquely predicts an alternative,
	// without conflict, then we know that it's a full LL decision
	// not SLL.
	if reach.uniqueAlt != ATNInvalidAltNumber {
		if p.needsClonedReportSet() || predictionReportDebugEnabled() {
			p.ReportContextSensitivity(dfa, predictedAlt, p.materializeTransientSet(reach), startIndex, input.Index())
		}
		return predictedAlt, nil
	}
	// We do not check predicates here because we have checked them
	// on-the-fly when doing full context prediction.

	//
	// In non-exact ambiguity detection mode, we might	actually be able to
	// detect an exact ambiguity, but I'm not going to spend the cycles
	// needed to check. We only emit ambiguity warnings in exact ambiguity
	// mode.
	//
	// For example, we might know that we have conflicting configurations.
	// But, that does not mean that there is no way forward without a
	// conflict. It's possible to have non-conflicting alt subsets as in:
	//
	// altSubSets=[{1, 2}, {1, 2}, {1}, {1, 2}]
	//
	// from
	//
	//    [(17,1,[5 $]), (13,1,[5 10 $]), (21,1,[5 10 $]), (11,1,[$]),
	//     (13,2,[5 10 $]), (21,2,[5 10 $]), (11,2,[$])]
	//
	// In p case, (17,1,[5 $]) indicates there is some next sequence that
	// would resolve p without conflict to alternative 1. Any other viable
	// next sequence, however, is associated with a conflict.  We stop
	// looking for input because no amount of further lookahead will alter
	// the fact that we should predict alternative 1.  We just can't say for
	// sure that there is an ambiguity without looking further.

	if predictionReportDebugEnabled() || p.needsClonedReportSet() {
		reportSet := p.materializeTransientSet(reach)
		p.ReportAmbiguity(dfa, D, startIndex, input.Index(), foundExactAmbig, reportSet.Alts(), reportSet)
	}

	return predictedAlt, nil
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) computeReachSet(closure *simConfigSet, t int, fullCtx bool, profile *decisionProfileRun) *simConfigSet {
	if profile != nil {
		profile.closure(fullCtx)
	}
	intermediate := p.allocTransientConfigSet(fullCtx, closure, nil)

	// Configurations already in a rule stop state indicate reaching the end
	// of the decision rule (local context) or end of the start rule (full
	// context). Once reached, these configurations are never updated by a
	// closure operation, so they are handled separately for the performance
	// advantage of having a smaller intermediate set when calling closure.
	//
	// For full-context reach operations, separate handling is required to
	// ensure that the alternative Matching the longest overall sequence is
	// chosen when multiple such configurations can Match the input.

	var skippedBuf [16]simConfig
	skippedStopStates := skippedBuf[:0]

	// First figure out where we can reach on input t.
	arena := &p.scratch.pcArena
	for _, c := range closure.configs {
		if p.isRuleStop(c.state) {
			if fullCtx || t == TokenEOF {
				skippedStopStates = append(skippedStopStates, c)
			}
			continue
		}

		edges := p.atn.simEdges(p.flat, c.state)
		for i := 0; i < edges.length(); i++ {
			if target := edges.matchingTarget(p.flat, i, t, p.atn.maxTokenType); target >= 0 {
				cfg := c
				cfg.state = target
				intermediate.add(cfg, arena)
			}
		}
	}
	// Now figure out where the reach operation can take us...
	var reach *simConfigSet

	// This block optimizes the reach operation for intermediate sets which
	// trivially indicate a termination state for the overall
	// AdaptivePredict operation.
	//
	// The conditions assume that intermediate
	// contains all configurations relevant to the reach set, but p
	// condition is not true when one or more configurations have been
	// withheld in SkippedStopStates, or when the current symbol is EOF.
	//
	if len(skippedStopStates) == 0 && t != TokenEOF {
		if len(intermediate.configs) == 1 {
			// Don't pursue the closure if there is just one state.
			// It can only have one alternative just add to result
			// Also don't pursue the closure if there is unique alternative
			// among the configurations.
			reach = intermediate
		} else if p.getUniqueAlt(intermediate) != ATNInvalidAltNumber {
			// Also don't pursue the closure if there is unique alternative
			// among the configurations.
			reach = intermediate
		}
	}
	// If the reach set could not be trivially determined, perform a closure
	// operation on the intermediate set to compute its initial value.
	//
	if reach == nil {
		if profile != nil {
			profile.addConfigs(len(intermediate.configs))
		}
		reach = p.allocTransientConfigSet(fullCtx, closure, intermediate)
		p.scratch.closureBusy.reset()
		treatEOFAsEpsilon := t == TokenEOF
		amount := len(intermediate.configs)
		for k := 0; k < amount; k++ {
			p.closureCheckingStopState(intermediate.configs[k], reach, false, 0, treatEOFAsEpsilon)
		}
	}
	if t == TokenEOF {
		// After consuming EOF no additional input is possible, so we are
		// only interested in configurations which reached the end of the
		// decision rule (local context) or end of the start rule (full
		// context). Update reach to contain only these configurations. This
		// handles both explicit EOF transitions in the grammar and implicit
		// EOF transitions following the end of the decision or start rule.
		//
		// When reach==intermediate, no closure operation was performed. In
		// p case, removeAllConfigsNotInRuleStopState needs to check for
		// reachable rule stop states as well as configurations already in
		// a rule stop state.
		//
		// This is handled before the configurations in SkippedStopStates,
		// because any configurations potentially added from that list are
		// already guaranteed to meet this condition whether it's
		// required.
		//
		filtered := p.removeAllConfigsNotInRuleStopState(reach, closure, reach.equal(intermediate))
		if profile != nil && filtered != reach {
			profile.addConfigs(len(reach.configs))
		}
		reach = filtered
	}
	// If SkippedStopStates!=nil, then it contains at least one
	// configuration. For full-context reach operations, these
	// configurations reached the end of the start rule, in which case we
	// only add them back to reach if no configuration during the current
	// closure operation reached such a state. This ensures AdaptivePredict
	// chooses an alternative Matching the longest overall sequence when
	// multiple alternatives are viable.
	//
	if len(skippedStopStates) > 0 && ((!fullCtx) || (!p.hasRuleStop(reach))) {
		for l := 0; l < len(skippedStopStates); l++ {
			reach.add(skippedStopStates[l], arena)
		}
	}

	if runtimeConfig.parserATNSimulatorTraceATNSim {
		fmt.Println("computeReachSet " + p.materializeTransientSet(closure).String() + " -> " + p.materializeTransientSet(reach).String())
	}

	if profile != nil {
		profile.addConfigs(len(reach.configs))
	}
	if len(reach.configs) == 0 {
		return nil
	}

	return reach
}

// removeAllConfigsNotInRuleStopState returns a configuration set containing only the configurations from
// configs which are in a [RuleStopState]. If all
// configurations in configs are already in a rule stop state, this
// method simply returns configs.
//
// When lookToEndOfRule is true, this method uses
// [ATN].[NextTokens] for each configuration in configs which is
// not already in a rule stop state to see if a rule stop state is reachable
// from the configuration via epsilon-only transitions.
//
// When lookToEndOfRule is true, this method checks for rule stop states
// reachable by epsilon-only transitions from each configuration in
// configs.
//
// The func returns configs if all configurations in configs are in a
// rule stop state, otherwise it returns a new configuration set containing only
// the configurations from configs which are in a rule stop state
func (p *ParserATNSimulator) removeAllConfigsNotInRuleStopState(configs, closure *simConfigSet, lookToEndOfRule bool) *simConfigSet {
	if p.allRuleStops(configs) {
		return configs
	}
	result := p.allocTransientConfigSet(configs.fullCtx, configs, closure)
	arena := &p.scratch.pcArena
	for _, config := range configs.configs {
		if p.isRuleStop(config.state) {
			result.add(config, arena)
			continue
		}
		if lookToEndOfRule && p.isEpsilonOnly(config.state) {
			state := p.atn.states[config.state]
			if p.atn.NextTokens(state, nil).contains(TokenEpsilon) {
				if p.flat != nil {
					config.state = p.flat.flatStates[config.state].stopState
				} else {
					config.state = int32(p.atn.ruleToStopState[state.GetRuleIndex()].GetStateNumber())
				}
				result.add(config, arena)
			}
		}
	}
	return result
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) computeStartState(a ATNState, ctx RuleContext, fullCtx bool, profile *decisionProfileRun) *simConfigSet {
	if profile != nil {
		profile.closure(fullCtx)
	}
	initialContext := p.cachedRuleContextID(ctx)
	configs := p.allocTransientConfigSet(fullCtx, nil, nil)
	edges := p.atn.simEdges(p.flat, int32(a.GetStateNumber()))
	for i := 0; i < edges.length(); i++ {
		edge, _ := edges.edge(i)
		target := edge.target
		if edge.kind == TransitionEPSILON {
			target = edge.arg2
		}
		c := simConfig{state: target, alt: checkedSimAlt(i + 1), ctxID: initialContext}
		p.scratch.closureBusy.reset()
		p.closureCheckingStopState(c, configs, true, 0, false)
	}
	if profile != nil {
		profile.addConfigs(len(configs.configs))
	}
	return configs
}

// applyPrecedenceFilter transforms the start state computed by
// [computeStartState] to the special start state used by a
// precedence [DFA] for a particular precedence value. The transformation
// process applies the following changes to the start state's configuration
// set.
//
//  1. Evaluate the precedence predicates for each configuration using
//     [SemanticContext].evalPrecedence.
//  2. Remove all configurations which predict an alternative greater than
//     1, for which another configuration that predicts alternative 1 is in the
//     same ATN state with the same prediction context.
//
// Transformation 2 is valid for the following reasons:
//
//   - The closure block cannot contain any epsilon transitions which bypass
//     the body of the closure, so all states reachable via alternative 1 are
//     part of the precedence alternatives of the transformed left-recursive
//     rule.
//   - The "primary" portion of a left recursive rule cannot contain an
//     epsilon transition, so the only way an alternative other than 1 can exist
//     in a state that is also reachable via alternative 1 is by nesting calls
//     to the left-recursive rule, with the outer calls not being at the
//     preferred precedence level.
//
// The prediction context must be considered by this filter to address
// situations like the following:
//
//	grammar TA
//	prog: statement* EOF
//	statement: letterA | statement letterA 'b'
//	letterA: 'a'
//
// In the above grammar, the [ATN] state immediately before the token
// reference 'a' in letterA is reachable from the left edge
// of both the primary and closure blocks of the left-recursive rule
// statement. The prediction context associated with each of these
// configurations distinguishes between them, and prevents the alternative
// which stepped out to prog, and then back in to statement
// from being eliminated by the filter.
//
// The func returns the transformed configuration set representing the start state
// for a precedence [DFA] at a particular precedence level (determined by
// calling [Parser].getPrecedence).
func (p *ParserATNSimulator) applyPrecedenceFilter(configs *simConfigSet) *simConfigSet {

	if p.scratch.precedenceContexts == nil {
		p.scratch.precedenceContexts = make(map[int32]pcID)
	}
	statesFromAlt1 := p.scratch.precedenceContexts
	clear(statesFromAlt1)
	configSet := p.allocTransientConfigSet(configs.fullCtx, configs, nil)

	for _, config := range configs.configs {
		// handle alt 1 first
		if config.alt != 1 {
			continue
		}
		updatedContext := p.atn.simSemantics.get(config.semID).evalPrecedence(p.parser, p.outerContext)
		if updatedContext == nil {
			// the configuration was eliminated
			continue
		}
		statesFromAlt1[config.state] = config.ctxID
		config.semID = p.atn.simSemantics.intern(updatedContext)
		configSet.add(config, &p.scratch.pcArena)
	}
	for _, config := range configs.configs {

		if config.alt == 1 {
			// already handled
			continue
		}
		// In the future, p elimination step could be updated to also
		// filter the prediction context for alternatives predicting alt>1
		// (basically a graph subtraction algorithm).
		if !config.suppressesPrecedence() {
			id, exists := statesFromAlt1[config.state]
			if exists && id == config.ctxID {
				// eliminated
				continue
			}
		}
		configSet.add(config, &p.scratch.pcArena)
	}
	return configSet
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) getPredsForAmbigAlts(ambigAlts *BitSet, configs *simConfigSet, nalts int) []SemanticContext {

	altToPred := make([]SemanticContext, nalts+1)
	for _, c := range configs.configs {
		alt := int(c.alt)
		if ambigAlts.contains(alt) {
			altToPred[alt] = SemanticContextorContext(altToPred[alt], p.atn.simSemantics.get(c.semID))
		}
	}
	nPredAlts := 0
	for i := 1; i <= nalts; i++ {
		pred := altToPred[i]
		if pred == nil {
			altToPred[i] = SemanticContextNone
		} else if pred != SemanticContextNone {
			nPredAlts++
		}
	}
	// unambiguous alts are nil in altToPred
	if nPredAlts == 0 {
		altToPred = nil
	}
	if runtimeConfig.parserATNSimulatorDebug {
		fmt.Println("getPredsForAmbigAlts result " + fmt.Sprint(altToPred))
	}
	return altToPred
}

func (p *ParserATNSimulator) getPredicatePredictions(ambigAlts *BitSet, altToPred []SemanticContext) []*PredPrediction {
	pairs := make([]*PredPrediction, 0)
	containsPredicate := false
	for i := 1; i < len(altToPred); i++ {
		pred := altToPred[i]
		// un-predicated is indicated by SemanticContextNONE
		if ambigAlts != nil && ambigAlts.contains(i) {
			pairs = append(pairs, NewPredPrediction(pred, i))
		}
		if pred != SemanticContextNone {
			containsPredicate = true
		}
	}
	if !containsPredicate {
		return nil
	}
	return pairs
}

// getSynValidOrSemInvalidAltThatFinishedDecisionEntryRule is used to improve the localization of error messages by
// choosing an alternative rather than panic a NoViableAltException in particular prediction scenarios where the
// Error state was reached during [ATN] simulation.
//
// The default implementation of this method uses the following
// algorithm to identify an [ATN] configuration which successfully parsed the
// decision entry rule. Choosing such an alternative ensures that the
// [ParserRuleContext] returned by the calling rule will be complete
// and valid, and the syntax error will be Reported later at a more
// localized location.
//
//   - If a syntactically valid path or paths reach the end of the decision rule, and
//     they are semantically valid if predicated, return the min associated alt.
//   - Else, if a semantically invalid but syntactically valid path exist
//     or paths exist, return the minimum associated alt.
//   - Otherwise, return [ATNInvalidAltNumber].
//
// In some scenarios, the algorithm described above could predict an
// alternative which will result in a [FailedPredicateException] in
// the parser. Specifically, this could occur if the only configuration
// capable of successfully parsing to the end of the decision rule is
// blocked by a semantic predicate. By choosing this alternative within
// [AdaptivePredict] instead of panic a [NoViableAltException], the resulting
// [FailedPredicateException] in the parser will identify the specific
// predicate which is preventing the parser from successfully parsing the
// decision rule, which helps developers identify and correct logic errors
// in semantic predicates.
//
// pass in the configs holding ATN configurations which were valid immediately before
// the ERROR state was reached, outerContext as the initial parser context from the paper
// or the parser stack at the instant before prediction commences.
//
// The func returns the value to return from [AdaptivePredict], or
// [ATNInvalidAltNumber] if a suitable alternative was not
// identified and [AdaptivePredict] should report an error instead.
func (p *ParserATNSimulator) getSynValidOrSemInvalidAltThatFinishedDecisionEntryRule(configs *simConfigSet, outerContext ParserRuleContext) int {
	valid, invalid := 0, 0
	for _, config := range configs.configs {
		// Evaluation order matters for predicates with side effects.
		passes := config.semID == 0 || p.atn.simSemantics.get(config.semID).evaluate(p.parser, outerContext)
		if config.reachesOuter() == 0 && (!p.isRuleStop(config.state) || !p.scratch.pcArena.hasEmptyPath(config.ctxID)) {
			continue
		}
		alt := int(config.alt)
		if passes {
			if valid == 0 || alt < valid {
				valid = alt
			}
		} else if invalid == 0 || alt < invalid {
			invalid = alt
		}
	}
	if valid != 0 {
		return valid
	}
	return invalid
}

func (p *ParserATNSimulator) GetAltThatFinishedDecisionEntryRule(configs *ATNConfigSet) int {
	alts := NewIntervalSet()

	for i := range configs.configs {
		c := configs.configAt(i)
		_, ok := c.GetState().(*RuleStopState)

		if c.GetReachesIntoOuterContext() > 0 || (ok && c.hasEmptyPath()) {
			alts.addOne(c.GetAlt())
		}
	}
	if alts.length() == 0 {
		return ATNInvalidAltNumber
	}

	return alts.first()
}

// Walk the list of configurations and split them according to
//  those that have preds evaluating to true/false.  If no pred, assume
//  true pred and include in succeeded set.  Returns Pair of sets.
//
//  Create a NewSet so as not to alter the incoming parameter.
//
//  Assumption: the input stream has been restored to the starting point
//  prediction, which is where predicates need to evaluate.

type ATNConfigSetPair struct {
	item0, item1 *ATNConfigSet
}

// evalSemanticContext looks through a list of predicate/alt pairs, returning alts for the
// pairs that win. A [SemanticContextNone] predicate indicates an alt containing an
// un-predicated runtimeConfig which behaves as "always true." If !complete
// then we stop at the first predicate that evaluates to true. This
// includes pairs with nil predicates.
//
//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) evalSemanticContext(predPredictions []*PredPrediction, outerContext ParserRuleContext, complete bool) *BitSet {
	predictions := NewBitSet()
	for i := 0; i < len(predPredictions); i++ {
		pair := predPredictions[i]
		if pair.pred == SemanticContextNone {
			predictions.add(pair.alt)
			if !complete {
				break
			}
			continue
		}

		predicateEvaluationResult := pair.pred.evaluate(p.parser, outerContext)
		if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorDFADebug {
			fmt.Println("eval pred " + pair.String() + "=" + fmt.Sprint(predicateEvaluationResult))
		}
		if predicateEvaluationResult {
			if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorDFADebug {
				fmt.Println("PREDICT " + fmt.Sprint(pair.alt))
			}
			predictions.add(pair.alt)
			if !complete {
				break
			}
		}
	}
	return predictions
}

func nextPowerOfTwo(v int) int {
	if v <= 16 {
		return 16
	}
	v--
	v |= v >> 1
	v |= v >> 2
	v |= v >> 4
	v |= v >> 8
	v |= v >> 16
	return v + 1
}

func (p *ParserATNSimulator) closureCheckingStopState(config simConfig, configs *simConfigSet, collectPredicates bool, depth int, treatEOFAsEpsilon bool) {
	arena := &p.scratch.pcArena
	if p.isRuleStop(config.state) {
		if !arena.isEmpty(config.ctxID) {
			for i := 0; i < arena.length(config.ctxID); i++ {
				returnState := arena.returnState(config.ctxID, i)
				if returnState == BasePredictionContextEmptyReturnState {
					if configs.fullCtx {
						c := config
						c.ctxID = pcEmptyID
						configs.add(c, arena)
					} else {
						p.closureWork(config, configs, collectPredicates, depth, treatEOFAsEpsilon)
					}
					continue
				}
				c := config
				c.state, c.ctxID = int32(returnState), arena.parent(config.ctxID, i)
				// Wave 4's rule return starts a fresh config with its outer
				// depth carried over and the precedence suppression reset.
				c.outer = int32(c.reachesOuter())
				p.closureCheckingStopState(c, configs, collectPredicates, depth-1, treatEOFAsEpsilon)
			}
			return
		}
		if configs.fullCtx {
			configs.add(config, arena)
			return
		}
	}
	p.closureWork(config, configs, collectPredicates, depth, treatEOFAsEpsilon)
}

func (p *ParserATNSimulator) closureWork(config simConfig, configs *simConfigSet, collectPredicates bool, depth int, treatEOFAsEpsilon bool) {
	isStop, checkPrecedenceLoop := false, true
	var edges simATNEdges
	if p.flat != nil {
		state := p.flat.flatStates[config.state]
		if state.flags&flatEpsilonCycle != 0 {
			return
		}
		if state.flags&flatEpsilonOnly == 0 {
			configs.add(config, &p.scratch.pcArena)
			if state.flags&flatHasEpsilon == 0 && !treatEOFAsEpsilon {
				return
			}
		}
		isStop = state.stateType == ATNStateRuleStop
		checkPrecedenceLoop = state.flags&flatPrecedenceLoop != 0
		edges.flat = p.flat.flatEdges[state.edgeOffset : state.edgeOffset+uint32(state.edgeCount)]
	} else {
		state := p.atn.states[config.state]
		if !state.GetEpsilonOnlyTransitions() {
			configs.add(config, &p.scratch.pcArena)
		}
		_, isStop = state.(*RuleStopState)
		edges.objects = atnTransitions(state)
	}
	first := 0
	if checkPrecedenceLoop && edges.length() > 0 &&
		p.canDropLoopEntryEdgeInLeftRecursiveRuleValue(p.atn.states[config.state], config.ctxID) {
		first = 1
	}
	for i := first; i < edges.length(); i++ {
		edge, original := edges.edge(i)
		if edge.kind == TransitionEPSILON && !isStop {
			c := config
			c.state = edge.arg2
			p.closureCheckingStopState(c, configs, collectPredicates, depth, treatEOFAsEpsilon)
			continue
		}
		collect := collectPredicates && edge.kind != TransitionACTION
		c, ok := p.getEpsilonTarget(config, edge, original, collect, depth == 0, configs.fullCtx, treatEOFAsEpsilon)
		if !ok {
			continue
		}
		newDepth := depth
		if isStop {
			if p.dfa != nil && p.dfa.getPrecedenceDfa() && int(edge.arg1) == p.dfa.atnStartState.GetRuleIndex() {
				c.outer = int32(uint32(c.outer) | simPrecedenceSuppressed)
			}
			c.advanceOuter()
			busy := c
			busy.state = edge.target
			if p.scratch.closureBusy.put(busy) {
				continue
			}
			configs.dipsIntoOuterContext = true
			newDepth--
		} else {
			if !edge.epsilon && p.scratch.closureBusy.put(c) {
				continue
			}
			if edge.kind == TransitionRULE && newDepth >= 0 {
				newDepth++
			}
		}
		p.closureCheckingStopState(c, configs, collect, newDepth, treatEOFAsEpsilon)
	}
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) canDropLoopEntryEdgeInLeftRecursiveRuleValue(_p ATNState, id pcID) bool {
	if !runtimeConfig.lRLoopEntryBranchOpt {
		return false
	}

	if _p.GetStateType() != ATNStateStarLoopEntry {
		return false
	}
	startLoop, ok := _p.(*StarLoopEntryState)
	if !ok {
		return false
	}
	if !startLoop.precedenceRuleDecision ||
		p.scratch.pcArena.isEmpty(id) ||
		p.scratch.pcArena.hasEmptyPath(id) {
		return false
	}

	numCtxs := p.scratch.pcArena.length(id)
	for i := 0; i < numCtxs; i++ {
		returnState := p.atn.states[p.scratch.pcArena.returnState(id, i)]
		if returnState.GetRuleIndex() != _p.GetRuleIndex() {
			return false
		}
	}
	x := atnTransitions(_p)[0].getTarget()
	decisionStartState := x.(BlockStartState)
	blockEndStateNum := decisionStartState.getEndState().stateNumber
	blockEndState := p.atn.states[blockEndStateNum].(*BlockEndState)

	for i := 0; i < numCtxs; i++ {
		returnStateNumber := p.scratch.pcArena.returnState(id, i)
		returnState := p.atn.states[returnStateNumber]

		if len(atnTransitions(returnState)) != 1 || !atnTransitions(returnState)[0].getIsEpsilon() {
			return false
		}

		returnStateTarget := atnTransitions(returnState)[0].getTarget()
		if returnState.GetStateType() == ATNStateBlockEnd && returnStateTarget == _p {
			continue
		}

		if returnState == blockEndState {
			continue
		}

		if returnStateTarget == blockEndState {
			continue
		}

		if returnStateTarget.GetStateType() == ATNStateBlockEnd &&
			len(atnTransitions(returnStateTarget)) == 1 &&
			atnTransitions(returnStateTarget)[0].getIsEpsilon() &&
			atnTransitions(returnStateTarget)[0].getTarget() == _p {
			continue
		}

		return false
	}

	return true
}

func (p *ParserATNSimulator) getEpsilonTarget(config simConfig, edge flatATNEdge, original Transition, collectPredicates, inContext, fullCtx, treatEOFAsEpsilon bool) (simConfig, bool) {
	config.state = edge.target
	switch edge.kind {
	case TransitionRULE:
		config.ctxID = p.scratch.pcArena.singleton(config.ctxID, int(edge.arg1))
	case TransitionPRECEDENCE, TransitionPREDICATE:
		p.fcEvaluatedPred = p.fcEvaluatedPred || fullCtx
		if collectPredicates && (inContext || (edge.kind == TransitionPREDICATE && !edge.contextDependent)) {
			var pred SemanticContext
			switch {
			case original == nil:
				pred = p.flat.predicates[edge.arg3]
			case edge.kind == TransitionPRECEDENCE:
				pred = original.(*PrecedencePredicateTransition).getPredicate()
			default:
				pred = original.(*PredicateTransition).getPredicate()
			}
			if fullCtx {
				currentPosition := p.input.Index()
				if currentPosition != p.startIndex {
					p.input.Seek(p.startIndex)
				}
				passes := pred.evaluate(p.parser, p.outerContext)
				if currentPosition != p.startIndex {
					p.input.Seek(currentPosition)
				}
				if !passes {
					return simConfig{}, false
				}
			} else {
				config.semID = p.atn.simSemantics.intern(SemanticContextandContext(p.atn.simSemantics.get(config.semID), pred))
			}
		}
	case TransitionEPSILON:
		config.state = edge.arg2
	case TransitionACTION:
	case TransitionATOM, TransitionRANGE, TransitionSET:
		if !treatEOFAsEpsilon {
			return simConfig{}, false
		}
		if original != nil {
			return config, original.Matches(TokenEOF, 0, 1)
		}
		return config, p.flat.matches(edge, TokenEOF, 0, 1)
	default:
		return simConfig{}, false
	}
	return config, true
}

func (p *ParserATNSimulator) GetTokenName(t int) string {
	if t == TokenEOF {
		return "EOF"
	}

	if p.parser != nil && p.parser.GetLiteralNames() != nil && t < len(p.parser.GetLiteralNames()) {
		return p.parser.GetLiteralNames()[t] + "<" + strconv.Itoa(t) + ">"
	}

	if p.parser != nil && p.parser.GetLiteralNames() != nil && t < len(p.parser.GetSymbolicNames()) {
		return p.parser.GetSymbolicNames()[t] + "<" + strconv.Itoa(t) + ">"
	}

	return strconv.Itoa(t)
}

func (p *ParserATNSimulator) getLookaheadName(input TokenStream) string {
	return p.GetTokenName(input.LA(1))
}

// Used for debugging in [AdaptivePredict] around [execATN], but I cut
// it out for clarity now that alg. works well. We can leave this
// "dead" code for a bit.
func (p *ParserATNSimulator) dumpDeadEndConfigs(_ *NoViableAltException) {

	panic("Not implemented")

	//    fmt.Println("dead end configs: ")
	//    var decs = nvae.deadEndConfigs
	//
	//    for i:=0; i<len(decs); i++ {
	//
	//    	c := decs[i]
	//        var trans = "no edges"
	//        if (len(c.state.GetTransitions())>0) {
	//            var t = c.state.GetTransitions()[0]
	//            if t2, ok := t.(*AtomTransition); ok {
	//                trans = "Atom "+ p.GetTokenName(t2.label)
	//            } else if t3, ok := t.(SetTransition); ok {
	//                _, ok := t.(*NotSetTransition)
	//
	//                var s string
	//                if (ok){
	//                    s = "~"
	//                }
	//
	//                trans = s + "Set " + t3.set
	//            }
	//        }
	//        fmt.Errorf(c.String(p.parser, true) + ":" + trans)
	//    }
}

func (p *ParserATNSimulator) noViableAlt(input TokenStream, outerContext ParserRuleContext, configs *ATNConfigSet, startIndex int) *NoViableAltException {
	return NewNoViableAltException(p.parser, input, input.Get(startIndex), input.LT(1), configs, outerContext)
}

func (p *ParserATNSimulator) getUniqueAlt(configs *simConfigSet) int {
	alt := ATNInvalidAltNumber
	for _, c := range configs.configs {
		if alt == ATNInvalidAltNumber {
			alt = int(c.alt) // found first alt
		} else if int(c.alt) != alt {
			return ATNInvalidAltNumber
		}
	}
	return alt
}

// Add an edge to the DFA, if possible. This method calls
// {@link //addDFAState} to ensure the {@code to} state is present in the
// DFA. If {@code from} is {@code nil}, or if {@code t} is outside the
// range of edges that can be represented in the DFA tables, p method
// returns without adding the edge to the DFA.
//
// <p>If {@code to} is {@code nil}, p method returns {@code nil}.
// Otherwise, p method returns the {@link DFAState} returned by calling
// {@link //addDFAState} for the {@code to} state.</p>
//
// @param dfa The DFA
// @param from The source state for the edge
// @param t The input symbol
// @param to The target state for the edge
//
// @return If {@code to} is {@code nil}, p method returns {@code nil}
// otherwise p method returns the result of calling {@link //addDFAState}
// on {@code to}
//
//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) addDFAEdge(dfa *DFA, from *DFAState, t int, to *DFAState) *DFAState {
	if runtimeConfig.parserATNSimulatorDebug {
		fmt.Println("EDGE " + from.String() + " -> " + to.String() + " upon " + p.GetTokenName(t))
	}
	if to == nil {
		return nil
	}
	if from == nil || t < -1 || t > p.atn.maxTokenType {
		return to
	}
	p.atn.edgeMu.Lock()
	from.setParserEdge(t+1, to, p.atn.maxTokenType+2)
	p.atn.edgeMu.Unlock()

	if runtimeConfig.parserATNSimulatorDebug {
		var names []string
		if p.parser != nil {
			names = p.parser.GetLiteralNames()
		}

		fmt.Println("DFA=\n" + dfa.String(names, nil))
	}
	return to
}

// addDFAState is called with stateMu held. The transient set is copied
// only when its equivalent has not already been published.
func (p *ParserATNSimulator) addDFAState(dfa *DFA, configs *simConfigSet, uniqueAlt int, conflict bool) *DFAState {
	dfa.statesMu.Lock()
	defer dfa.statesMu.Unlock()
	return p.addDFAStateLocked(dfa, configs, uniqueAlt, conflict)
}

func (p *ParserATNSimulator) addDFAStateLocked(dfa *DFA, configs *simConfigSet, uniqueAlt int, conflict bool) *DFAState {
	arena := &p.scratch.pcArena
	hash := configs.hash(p.atn, arena)
	if existing := dfa.findParserState(configs, arena, p.atn, hash, uniqueAlt, conflict); existing != nil {
		return existing
	}

	d := &DFAState{configHash: hash, prediction: uniqueAlt}
	d.isAcceptState = uniqueAlt != ATNInvalidAltNumber || conflict
	d.requiresFullContext = conflict
	span := &d.parserConfigs
	span.uniqueAlt, span.flags = checkedSimAlt(uniqueAlt), configs.dfaFlags()
	if conflict {
		span.conflictingAlts = configs.alts()
		d.prediction = span.conflictingAlts.minValue()
	}
	configs.uniqueAlt = uniqueAlt
	if dfa.states != nil && len(dfa.states.store[hashDFAConfigs(hash)]) > 0 {
		legacy := p.materializeTransientSet(configs)
		legacy.conflictingAlts = span.conflictingAlts
		if state, ok := dfa.states.Get(NewDFAState(-1, legacy)); ok {
			return state
		}
	}
	if store := dfa.parserStorage; store == nil || store.atn != p.atn {
		dfa.parserStorage = &dfaConfigStore{atn: p.atn}
	}
	store := dfa.parserStorage
	store.append(span, configs.configs, arena, p.sharedContextCache)
	if d.isAcceptState && configs.hasSemanticContext {
		p.predicateDFAState(d, configs, p.atn.getDecisionState(dfa.decision))
	}
	dfa.appendScalarState(d)

	if runtimeConfig.parserATNSimulatorTraceATNSim {
		fmt.Println("addDFAState new " + d.String())
	}
	return d
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) ReportAttemptingFullContext(dfa *DFA, conflictingAlts *BitSet, configs *ATNConfigSet, startIndex, stopIndex int) {
	if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorRetryDebug {
		interval := NewInterval(startIndex, stopIndex+1)
		fmt.Println("ReportAttemptingFullContext decision=" + strconv.Itoa(dfa.decision) + ":" + configs.String() +
			", input=" + p.parser.GetTokenStream().GetTextFromInterval(interval))
	}
	if p.parser != nil {
		p.parser.GetErrorListenerDispatch().ReportAttemptingFullContext(p.parser, dfa, startIndex, stopIndex, conflictingAlts, configs)
	}
}

//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) ReportContextSensitivity(dfa *DFA, prediction int, configs *ATNConfigSet, startIndex, stopIndex int) {
	if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorRetryDebug {
		interval := NewInterval(startIndex, stopIndex+1)
		fmt.Println("ReportContextSensitivity decision=" + strconv.Itoa(dfa.decision) + ":" + configs.String() +
			", input=" + p.parser.GetTokenStream().GetTextFromInterval(interval))
	}
	if p.parser != nil {
		p.parser.GetErrorListenerDispatch().ReportContextSensitivity(p.parser, dfa, startIndex, stopIndex, prediction, configs)
	}
}

// ReportAmbiguity reports and ambiguity in the parse, which shows that the parser will explore a different route.
//
// If context-sensitive parsing, we know it's an ambiguity not a conflict or error, but we can report it to the developer
// so that they can see that this is happening and can take action if they want to.
//
//goland:noinspection GoBoolExpressions
func (p *ParserATNSimulator) ReportAmbiguity(dfa *DFA, _ *DFAState, startIndex, stopIndex int,
	exact bool, ambigAlts *BitSet, configs *ATNConfigSet) {
	if runtimeConfig.parserATNSimulatorDebug || runtimeConfig.parserATNSimulatorRetryDebug {
		interval := NewInterval(startIndex, stopIndex+1)
		fmt.Println("ReportAmbiguity " + ambigAlts.String() + ":" + configs.String() +
			", input=" + p.parser.GetTokenStream().GetTextFromInterval(interval))
	}
	if p.parser != nil {
		p.parser.GetErrorListenerDispatch().ReportAmbiguity(p.parser, dfa, startIndex, stopIndex, exact, ambigAlts, configs)
	}
}
