package antlr

import (
	"strings"
	"sync"
	"testing"
	"unsafe"
)

func TestASCIIInputStreamEquivalenceAndZeroCopy(t *testing.T) {
	asciiSamples := []string{
		"",
		"a",
		"alert tcp any any -> any 80 (msg:\"test\"; sid:1; rev:1;)\n",
		"0123456789abcdef\t\r\n!@#$%^&*()_+",
	}
	for _, sample := range asciiSamples {
		zeroCopy := NewZeroCopyInputStream(sample)
		ais, ok := zeroCopy.(*ASCIIInputStream)
		if !ok {
			t.Fatalf("expected *ASCIIInputStream for ASCII sample %q, got %T", sample, zeroCopy)
		}
		ref := NewInputStream(sample)
		if ais.Size() != ref.Size() {
			t.Fatalf("size mismatch: got %d want %d", ais.Size(), ref.Size())
		}
		for pos := 0; pos <= len(sample); pos++ {
			ais.Seek(pos)
			ref.Seek(pos)
			for _, off := range []int{-3, -2, -1, 0, 1, 2, 5, 100} {
				if got, want := ais.LA(off), ref.LA(off); got != want {
					t.Fatalf("LA(%d) at pos=%d for %q: got %d want %d", off, pos, sample, got, want)
				}
				if got, want := ais.LT(off), ref.LT(off); got != want {
					t.Fatalf("LT(%d) at pos=%d for %q: got %d want %d", off, pos, sample, got, want)
				}
			}
		}
		ais.Seek(0)
		ref.Seek(0)
		for i := 0; i < len(sample); i++ {
			ais.Consume()
			ref.Consume()
			if ais.Index() != ref.Index() {
				t.Fatalf("index mismatch after consume %d: got %d want %d", i, ais.Index(), ref.Index())
			}
		}
		if len(sample) > 0 {
			if got, want := ais.GetText(0, len(sample)-1), ref.GetText(0, len(sample)-1); got != want {
				t.Fatalf("GetText full mismatch: got %q want %q", got, want)
			}
			if got, want := ais.GetText(0, len(sample)+10), ref.GetText(0, len(sample)+10); got != want {
				t.Fatalf("GetText clamped mismatch: got %q want %q", got, want)
			}
		}
		ais.ResetString("xyz")
		if ais.Index() != 0 || ais.Size() != 3 || ais.String() != "xyz" {
			t.Fatalf("ResetString failed: idx=%d size=%d str=%q", ais.Index(), ais.Size(), ais.String())
		}
	}

	nonASCII := "alert tcp any any -> any 80 (msg:\"中文\";)"
	cs := NewZeroCopyInputStream(nonASCII)
	if _, ok := cs.(*InputStream); !ok {
		t.Fatalf("expected *InputStream fallback for non-ASCII, got %T", cs)
	}
	if got := cs.GetText(0, cs.Size()-1); got != nonASCII {
		t.Fatalf("non-ASCII GetText mismatch: got %q want %q", got, nonASCII)
	}
}

func TestArenaTokenFactoryReuseAndType(t *testing.T) {
	arena := NewArenaTokenFactory(4)
	src := &TokenSourceCharStreamPair{charStream: NewASCIIInputStream("abcdefghijkl")}

	firstBatch := make([]*CommonToken, 0, 12)
	for i := 0; i < 12; i++ {
		tok := arena.Create(src, i+1, "", TokenDefaultChannel, i, i, 1, i)
		ct, ok := tok.(*CommonToken)
		if !ok {
			t.Fatalf("expected *CommonToken, got %T", tok)
		}
		firstBatch = append(firstBatch, ct)
		if ct.GetTokenType() != i+1 || ct.GetStart() != i || ct.GetStop() != i {
			t.Fatalf("unexpected token metadata at %d: %+v", i, ct)
		}
	}

	arena.Reset()
	for i, prev := range firstBatch {
		if prev.source != nil || prev.text != "" || prev.tokenType != 0 {
			t.Fatalf("expected cleared slot after Reset at %d, got %+v", i, prev)
		}
	}

	// Second run must reuse the exact same *CommonToken addresses without extra slab allocation.
	for i := 0; i < 12; i++ {
		tok := arena.Create(src, 100+i, "x", TokenHiddenChannel, 0, 0, 2, i)
		ct := tok.(*CommonToken)
		if ct != firstBatch[i] {
			t.Fatalf("expected reused token address at %d (%p != %p)", i, ct, firstBatch[i])
		}
		if ct.GetChannel() != TokenHiddenChannel || ct.GetText() != "x" || ct.GetLine() != 2 {
			t.Fatalf("unexpected reused token fields: %+v", ct)
		}
	}
}

type sliceStubLexer struct {
	*BaseLexer
	count int
}

func (s *sliceStubLexer) GetLine() int               { return 1 }
func (s *sliceStubLexer) GetCharPositionInLine() int { return s.count }

func (s *sliceStubLexer) NextToken() Token {
	pair := &TokenSourceCharStreamPair{tokenSource: s, charStream: s.GetInputStream()}
	if s.count >= 5 {
		return s.GetTokenFactory().Create(pair, TokenEOF, "", TokenDefaultChannel, 5, 4, 1, 5)
	}
	s.count++
	return s.GetTokenFactory().Create(pair, s.count, "a", TokenDefaultChannel, s.count-1, s.count-1, 1, s.count-1)
}

func TestCommonTokenStreamReusesBackingSlice(t *testing.T) {
	lex := &sliceStubLexer{BaseLexer: NewBaseLexer(NewASCIIInputStream("abcde"))}
	ts := NewCommonTokenStream(lex, TokenDefaultChannel)
	if len(ts.BorrowTokens()) != 0 || lex.count != 0 {
		t.Fatal("borrowing an empty stream fetched tokens")
	}
	ts.Fill()
	view := ts.BorrowTokens()
	if len(view) != 6 || view[5].GetTokenType() != TokenEOF {
		t.Fatal("expected 6 borrowed tokens including EOF")
	}
	origCap, origPtr := cap(view), &view[0]

	lex2 := &sliceStubLexer{BaseLexer: NewBaseLexer(NewASCIIInputStream("abcde"))}
	ts.SetTokenSource(lex2)
	if len(ts.tokens) != 0 || cap(ts.tokens) != origCap {
		t.Fatalf("SetTokenSource did not preserve slice capacity: len=%d cap=%d origCap=%d", len(ts.tokens), cap(ts.tokens), origCap)
	}
	ts.Fill()
	if &ts.BorrowTokens()[0] != origPtr {
		t.Fatalf("SetTokenSource reallocated backing array")
	}
}

func TestDFAStateLockFreeEdgesConcurrentRace(t *testing.T) {
	atn := NewATN(ATNTypeParser, 32)
	sim := NewParserATNSimulator(nil, atn, nil, nil)
	dfa := NewDFA(NewStarLoopEntryState(), 0)
	dfa.setPrecedenceDfa(true)

	states := make([]*DFAState, 16)
	for i := range states {
		states[i] = NewDFAState(i, NewATNConfigSet(true))
	}

	var wg sync.WaitGroup
	// Concurrent writer updating edges and precedence start states under edgeMu/stateMu
	wg.Add(1)
	go func() {
		defer wg.Done()
		for round := 0; round < 400; round++ {
			prec := round % 12
			atn.edgeMu.Lock()
			dfa.setPrecedenceStartState(prec, states[prec%len(states)])
			if !states[0].hasEdges() {
				states[0].initEdges(34)
			}
			symbol := round % 30
			states[0].setIthEdge(symbol+1, states[symbol%len(states)])
			atn.edgeMu.Unlock()
		}
	}()

	// Concurrent lock-free readers hitting hot path
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := 0; round < 2000; round++ {
				prec := round % 12
				if got := dfa.getPrecedenceStartState(prec); got != nil && got != states[prec] {
					t.Errorf("precedence %d returned %p, want %p", prec, got, states[prec])
					return
				}
				symbol := (round + id) % 30
				if got := sim.getExistingTargetState(states[0], symbol); got != nil && got != states[symbol%len(states)] {
					t.Errorf("symbol %d returned the wrong cached edge", symbol)
					return
				}
			}
		}(r)
	}
	wg.Wait()
	for prec := 0; prec < 12; prec++ {
		if dfa.getPrecedenceStartState(prec) != states[prec] {
			t.Fatalf("lost precedence %d during growth", prec)
		}
	}
	for symbol := 0; symbol < 30; symbol++ {
		if sim.getExistingTargetState(states[0], symbol) != states[symbol%len(states)] {
			t.Fatalf("lost cached edge for symbol %d", symbol)
		}
	}
}

func TestPredictionContextArena(t *testing.T) {
	var arena pcArena
	shared := NewPredictionContextCache()
	if arena.importContext(nil) != pcNilID || arena.importContext(BasePredictionContextEMPTY) != pcEmptyID ||
		arena.exportContext(pcNilID, shared) != nil || arena.exportContext(pcEmptyID, shared) != BasePredictionContextEMPTY {
		t.Fatal("nil and empty must remain distinct")
	}
	if arena.singleton(pcNilID, BasePredictionContextEmptyReturnState) != pcEmptyID {
		t.Fatal("singleton factory did not normalize the empty return state")
	}
	nilParent := NewBaseSingletonPredictionContext(nil, 4)
	emptyParent := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 4)
	if arena.importContext(nilParent) == arena.importContext(emptyParent) {
		t.Fatal("nil and empty singleton parents were conflated")
	}

	check := func(ctx *PredictionContext) pcID {
		t.Helper()
		id := arena.importContext(ctx)
		copy := arena.exportContext(id, shared)
		if !ctx.Equals(copy) || arena.hash(id) != ctx.Hash() || copy.Hash() != ctx.Hash() {
			t.Fatalf("context round trip changed hash or equality: input=%v export=%v arena hash=%x", ctx, copy, arena.hash(id))
		}
		if arena.importContext(copy) != id {
			t.Fatal("materialized context did not have its original ID")
		}
		return id
	}
	check(BasePredictionContextEMPTY)
	check(nilParent)
	check(emptyParent)

	left, right := emptyParent, NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 5)
	leftCopy := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 4)
	for i := 0; i < 80; i++ {
		left = NewBaseSingletonPredictionContext(left, i)
		right = NewBaseSingletonPredictionContext(right, i)
		leftCopy = NewBaseSingletonPredictionContext(leftCopy, i)
	}
	l, r := check(left), check(right)
	if check(leftCopy) != l {
		t.Fatal("equal graphs built independently were assigned different IDs")
	}
	for _, wildcard := range []bool{false, true} {
		want := merge(left, right, wildcard, nil)
		if got := arena.merge(l, r, wildcard); got != check(want) || arena.merge(r, l, wildcard) != got {
			t.Fatalf("deep merge diverged (wildcard=%t)", wildcard)
		}
	}

	full := NewArrayPredictionContext([]*PredictionContext{left, nil}, []int{7, BasePredictionContextEmptyReturnState})
	fullID := check(full)
	if materialized := arena.exportContext(fullID, shared); materialized.GetParent(1) != nil || !materialized.hasEmptyPath() {
		t.Fatalf("lost the full-context empty return slot: %v", materialized)
	}
	fullRight := NewArrayPredictionContext([]*PredictionContext{right, nil}, []int{7, BasePredictionContextEmptyReturnState})
	fr := check(fullRight)
	if got := arena.merge(fullID, fr, false); got != check(merge(full, fullRight, false, nil)) {
		t.Fatal("array merge with empty return slot diverged")
	}
	if arena.merge(pcEmptyID, l, true) != pcEmptyID || arena.merge(pcEmptyID, l, false) == pcEmptyID {
		t.Fatal("merge modes shared a result for an empty root")
	}
	mixedRoot := arena.exportContext(arena.merge(pcEmptyID, l, false), shared)
	if !mixedRoot.hasEmptyPath() || mixedRoot.GetParent(mixedRoot.length()-1) != nil {
		t.Fatal("full-context merge dropped the empty return path")
	}

	parents := make([]*PredictionContext, 32)
	states := make([]int, len(parents))
	for i := range states {
		parents[i], states[i] = left, i
	}
	wide := NewArrayPredictionContext(parents, states)
	w := check(wide)
	if arena.merge(w, fullID, false) != check(merge(wide, full, false, nil)) {
		t.Fatal("wide array merge diverged")
	}
	permanent := arena.exportContext(w, shared)
	generation := arena.gen
	internSlots, mergeSlots := len(arena.slots), len(arena.merges.slots)
	arena.reset()
	if arena.gen == generation || len(arena.slots) != internSlots || len(arena.merges.slots) != mergeSlots ||
		len(arena.singletons) != 0 || len(arena.arrays) != 0 || len(arena.imports) != 0 || len(arena.exports) != 0 ||
		arena.merges.count != 0 || arena.atWatermark() ||
		permanent.Hash() != wide.Hash() || !wide.Equals(permanent) {
		t.Fatal("arena reset lost capacity, retained entries, or changed an exported context")
	}
	for _, id := range arena.slots {
		if id != 0 {
			t.Fatal("arena reset retained an intern entry")
		}
	}
	for _, entry := range arena.merges.slots {
		if entry.mode != 0 {
			t.Fatal("arena reset retained a merge entry")
		}
	}
}

func perfTokens(tokenTypes ...int) *CommonTokenStream {
	stream := &CommonTokenStream{fetchedEOF: true}
	for i, kind := range append(tokenTypes, TokenEOF) {
		token := NewCommonToken(emptyTokenSourcePair, kind, TokenDefaultChannel, i, i)
		token.SetTokenIndex(i)
		stream.tokens = append(stream.tokens, token)
	}
	return stream
}

func perfAddStates(atn *ATN, states ...ATNState) {
	for _, state := range states {
		state.SetRuleIndex(0)
		atn.addState(state)
	}
}

type countedAtomTransition struct {
	*AtomTransition
	matches int
}

func (t *countedAtomTransition) Matches(symbol, minVocab, maxVocab int) bool {
	t.matches++
	return t.AtomTransition.Matches(symbol, minVocab, maxVocab)
}

// Use a shared SLL conflict edge to exercise LL independently of the SLL
// conflict heuristic. The LL ATN must inspect the token after this edge.
func perfLLDecision(predicate func(ATNState) Transition) (*ATN, *DFA, *DFAState, *countedAtomTransition, [2]ParserRuleContext) {
	atn := NewATN(ATNTypeParser, 4)
	decision := NewBasicBlockStartState()
	left, right := NewBasicState(), NewBasicState()
	leftTail, rightTail := NewBasicState(), NewBasicState()
	gate := NewBasicState()
	stop := NewRuleStopState()
	rule := NewRuleStartState()
	callA, callB, follow := NewBasicState(), NewBasicState(), NewBasicState()
	perfAddStates(atn, decision, left, right, leftTail, rightTail, gate, stop, rule, callA, callB, follow)
	decision.AddTransition(NewEpsilonTransition(left, -1), -1)
	decision.AddTransition(NewEpsilonTransition(right, -1), -1)
	counter := &countedAtomTransition{AtomTransition: NewAtomTransition(leftTail, 1)}
	if predicate != nil {
		counter.AtomTransition = NewAtomTransition(gate, 1)
		gate.AddTransition(predicate(leftTail), -1)
	}
	left.AddTransition(counter, -1)
	right.AddTransition(NewAtomTransition(rightTail, 1), -1)
	leftTail.AddTransition(NewAtomTransition(stop, 2), -1)
	rightTail.AddTransition(NewAtomTransition(stop, 3), -1)
	callA.AddTransition(NewRuleTransition(rule, 0, 0, follow), -1)
	callB.AddTransition(NewRuleTransition(rule, 0, 0, follow), -1)
	atn.defineDecisionState(decision)
	dfa := NewDFA(decision, 0)
	conflict := NewDFAState(1, nil)
	conflict.configs.finalizeReadOnly()
	conflict.requiresFullContext = true
	start := NewDFAState(0, nil)
	start.configs.finalizeReadOnly()
	start.setParserEdge(2, conflict, atn.maxTokenType+2)
	dfa.setS0(start)

	root := NewBaseParserRuleContext(nil, -1)
	contexts := [2]ParserRuleContext{
		NewBaseParserRuleContext(root, callA.GetStateNumber()),
		NewBaseParserRuleContext(root, callB.GetStateNumber()),
	}
	return atn, dfa, conflict, counter, contexts
}

func TestLLDecisionCacheVerifiesLookahead(t *testing.T) {
	atn, dfa, conflict, calls, contexts := perfLLDecision(nil)
	stream := perfTokens(1, 2, 1, 3)
	parser := NewBaseParser(stream)
	sim := NewParserATNSimulator(parser, atn, []*DFA{dfa}, NewPredictionContextCache())
	parser.Interpreter = sim
	if sim.scratch != nil {
		t.Fatal("constructor acquired prediction scratch")
	}
	ctxID := sim.cachedRuleContextID(contexts[0])
	if ctxID == pcEmptyID || sim.cachedRuleContextID(contexts[1]) != ctxID || dfa.getS0().getExistingEdge(2) != conflict {
		t.Fatal("call sites must share a non-empty context ID and a conflict state")
	}

	predict := func(index, site, want, wantRuns int) {
		t.Helper()
		stream.Seek(index)
		if got := sim.AdaptivePredict(parser, stream, 0, contexts[site]); got != want || stream.Index() != index || parser.HasError() {
			t.Fatalf("prediction at %d returned %d, want %d, index=%d, error=%v", index, got, want, stream.Index(), parser.GetError())
		}
		if calls.matches != wantRuns {
			t.Fatalf("after prediction at %d, LL ran %d times, want %d", index, calls.matches, wantRuns)
		}
	}
	predict(0, 0, 1, 1)
	predict(0, 1, 1, 1)
	predict(2, 1, 2, 2)
	predict(2, 0, 2, 2)
	predict(0, 0, 1, 3)
	predict(0, 0, 1, 3)

	key := llDecisionEntry{gen: sim.scratch.pcArena.gen, revision: dfa.revision.Load(), decision: 0, dfaState: 1, outerCtxID: ctxID}
	entry := sim.scratch.llDecisions[key.slot()]
	if entry.k != 2 || entry.tokens[0] != 1 || entry.tokens[1] != 2 {
		t.Fatalf("stored the wrong prefix: %+v", entry)
	}
	if got := testing.AllocsPerRun(100, func() { sim.AdaptivePredict(parser, stream, 0, contexts[0]) }); got != 0 {
		t.Fatalf("cached LL prediction allocated %.2f objects per call", got)
	}

	sim.resetContextArena()
	predict(0, 0, 1, 4)
	start := dfa.getS0()
	dfa.Clear()
	dfa.setS0(start)
	predict(0, 0, 1, 5)
	sim.scratch.pcArena.gen = ^uint32(0)
	sim.resetContextArena()
	if sim.scratch.pcArena.gen != 1 || sim.scratch.llDecisions[key.slot()].k != 0 {
		t.Fatal("arena generation wrap failed to invalidate cached decisions")
	}
	sim.DetachCaches()
	if sim.scratch != nil {
		t.Fatal("detaching retained prediction scratch")
	}
}

type perfSyntaxErrorOnlyListener struct {
	DefaultErrorListener
}

func (*perfSyntaxErrorOnlyListener) IgnoresPredictionReports() bool { return true }

func TestSyntaxErrorOnlyListenersEnableLLCache(t *testing.T) {
	atn, dfa, _, calls, contexts := perfLLDecision(nil)
	stream := perfTokens(1, 2)
	parser := NewBaseParser(stream)
	sim := NewParserATNSimulator(parser, atn, []*DFA{dfa}, NewPredictionContextCache())
	parser.Interpreter = sim
	defer sim.DetachCaches()

	syntaxOnly := &perfSyntaxErrorOnlyListener{}
	proxy := NewProxyErrorListener([]ErrorListener{syntaxOnly, nil, &DefaultErrorListener{}})
	if !proxy.IgnoresPredictionReports() {
		t.Fatal("syntax-only proxy requested prediction reports")
	}
	parser.AddErrorListener(proxy)
	for i := 0; i < 2; i++ {
		if got := sim.AdaptivePredict(parser, stream, 0, contexts[0]); got != 1 {
			t.Fatalf("prediction returned %d, want 1", got)
		}
	}
	if calls.matches != 1 {
		t.Fatalf("syntax-only listeners prevented LL memoization: %d LL calls", calls.matches)
	}

	diagnostic := NewDiagnosticErrorListener(false)
	mixed := NewProxyErrorListener([]ErrorListener{syntaxOnly, nil, diagnostic})
	if mixed.IgnoresPredictionReports() {
		t.Fatal("proxy suppressed a diagnostic listener")
	}
	parser.RemoveErrorListeners()
	parser.AddErrorListener(mixed)
	if got := sim.AdaptivePredict(parser, stream, 0, contexts[0]); got != 1 || calls.matches != 2 || parser._SyntaxErrors != 2 {
		t.Fatalf("diagnostic listener failed to receive prediction reports: alt=%d, LL calls=%d, reports=%d",
			got, calls.matches, parser._SyntaxErrors)
	}
}

type perfListener struct {
	*DefaultErrorListener
	fallbacks int
	report    *ATNConfigSet
}

func (l *perfListener) ReportContextSensitivity(_ Parser, _ *DFA, _, _, _ int, configs *ATNConfigSet) {
	if l.report == nil {
		l.report = configs
	}
}

func (l *perfListener) ReportAttemptingFullContext(_ Parser, _ *DFA, _, _ int, _ *BitSet, _ *ATNConfigSet) {
	l.fallbacks++
}

func TestLLDecisionCacheExclusions(t *testing.T) {
	for _, test := range []struct {
		name      string
		predicate func(ATNState) Transition
		mode      int
		listener  bool
	}{
		{name: "semantic predicate", mode: PredictionModeLL, predicate: func(target ATNState) Transition {
			return NewPredicateTransition(target, 0, 0, false)
		}},
		{name: "precedence predicate", mode: PredictionModeLL, predicate: func(target ATNState) Transition {
			return NewPrecedencePredicateTransition(target, 1)
		}},
		{name: "exact ambiguity detection", mode: PredictionModeLLExactAmbigDetection},
		{name: "custom listener", mode: PredictionModeLL, listener: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			atn, dfa, _, calls, contexts := perfLLDecision(test.predicate)
			stream := perfTokens(1, 2)
			parser := NewBaseParser(stream)
			sim := NewParserATNSimulator(parser, atn, []*DFA{dfa}, NewPredictionContextCache())
			parser.Interpreter = sim
			sim.SetPredictionMode(test.mode)
			listener := &perfListener{DefaultErrorListener: &DefaultErrorListener{}}
			if test.listener {
				parser.AddErrorListener(listener)
			}
			for i := 0; i < 2; i++ {
				if got := sim.AdaptivePredict(parser, stream, 0, contexts[0]); got != 1 {
					t.Fatalf("prediction returned %d, want 1", got)
				}
			}
			if calls.matches != 2 || (test.listener && listener.fallbacks != 2) {
				t.Fatalf("cached an excluded prediction: LL calls=%d, reports=%d", calls.matches, listener.fallbacks)
			}
			for _, entry := range sim.scratch.llDecisions {
				if entry.k != 0 && entry.gen == sim.scratch.pcArena.gen {
					t.Fatal("stored an excluded prediction")
				}
			}
			if test.listener {
				sim.DetachCaches()
				if listener.report == nil || len(listener.report.configs) == 0 ||
					listener.report.configs[0].contextArena != nil || listener.report.configs[0].GetContext() == nil {
					t.Fatal("retained report lost its configurations after arena reset")
				}
			}
		})
	}

	var sim ParserATNSimulator
	for _, test := range []struct{ count, token, span, alt int }{
		{17, 1, 17, 1}, {1, 32768, 1, 1}, {1, 1, 17, 1}, {1, 1, 1, 32768}, {0, 1, 1, 1},
	} {
		var entry llDecisionEntry
		for i := 0; i < test.count; i++ {
			entry.record(test.token)
		}
		sim.storeLLDecision(entry, test.alt, test.span)
		if sim.scratch != nil {
			t.Fatalf("accepted an out-of-range prediction: %+v", test)
		}
	}
}

func TestParserDFASparsePromotionAndAllocations(t *testing.T) {
	atn := NewATN(ATNTypeParser, 17)
	decision := NewBasicBlockStartState()
	rule := NewRuleStartState()
	call, body, follow, other := NewBasicState(), NewBasicState(), NewBasicState(), NewBasicState()
	stop := NewRuleStopState()
	perfAddStates(atn, decision, rule, call, body, follow, other, stop)
	decision.AddTransition(NewEpsilonTransition(call, -1), -1)
	decision.AddTransition(NewEpsilonTransition(other, -1), -1)
	call.AddTransition(NewRuleTransition(rule, 0, 0, follow), -1)
	rule.AddTransition(NewEpsilonTransition(body, -1), -1)
	body.AddTransition(NewRangeTransition(stop, 1, 16), -1)
	other.AddTransition(NewAtomTransition(stop, 17), -1)
	atn.defineDecisionState(decision)
	dfa := NewDFA(decision, 0)
	cache := NewPredictionContextCache()
	newPredictor := func(token int) (*BaseParser, *ParserATNSimulator, *CommonTokenStream) {
		stream := perfTokens(token)
		parser := NewBaseParser(stream)
		sim := NewParserATNSimulator(parser, atn, []*DFA{dfa}, cache)
		parser.Interpreter = sim
		sim.SetPredictionMode(PredictionModeSLL)
		return parser, sim, stream
	}
	parser, sim, stream := newPredictor(1)
	for token := 1; token <= 8; token++ {
		stream.tokens[0].(*CommonToken).tokenType = token
		if alt := sim.AdaptivePredict(parser, stream, 0, ParserRuleContextEmpty); alt != 1 {
			t.Fatalf("sparse edge %d predicted %d", token, alt)
		}
	}
	start := dfa.getS0()
	sparse := start.edges.Load()
	if len(sparse.compact) != 8 || len(sparse.slots) != 0 || !strings.Contains(dfa.String(nil, nil), "-8->") {
		t.Fatal("eight outgoing symbols should remain sparse and serializable")
	}

	exerciseEdges := func(token int) {
		parser, sim, stream := newPredictor(token)
		want := 1
		if token == 17 {
			want = 2
		}
		for i := 0; i < 20; i++ {
			if alt := sim.AdaptivePredict(parser, stream, 0, ParserRuleContextEmpty); alt != want {
				t.Errorf("edge %d predicted %d, want %d", token, alt, want)
			}
			_ = dfa.String(nil, nil)
		}
	}
	var workers sync.WaitGroup
	for token := 9; token <= 17; token++ {
		if unsafe.Sizeof(atn.stateMu) == 0 {
			// antlr.nomutex only supports serial access to shared caches.
			exerciseEdges(token)
			continue
		}
		workers.Add(1)
		go func(token int) {
			defer workers.Done()
			exerciseEdges(token)
		}(token)
	}
	workers.Wait()

	dense := start.edges.Load()
	if len(dense.slots) != 19 || dense.compact != nil || sparse.get(10) != nil {
		t.Fatal("promotion failed or mutated the preceding sparse snapshot")
	}
	target := start.getExistingEdge(2)
	for i := 2; i <= 17; i++ {
		if start.getIthEdge(i) != target {
			t.Fatalf("edge %d lost its canonical target", i)
		}
	}
	if dfa.Len() != 3 || target.configs != nil || target.parserConfigs.contexts != cache.scalar.Load() ||
		cache.length() != 0 {
		t.Fatal("shared configs did not retain their contexts in the scalar cache")
	}
	materialized := target.configSet()
	if materialized.configs[0].GetContext() == nil ||
		hashDFAConfigs(materialized.hashCodeConfigs()) != target.Hash() ||
		target.GetAltSet()[0] != 1 {
		t.Fatal("DFA inspection did not recover the public configuration")
	}
	if n := testing.AllocsPerRun(100, func() { sim.AdaptivePredict(parser, stream, 0, ParserRuleContextEmpty) }); n != 0 {
		t.Fatalf("warm SLL prediction allocated %.2f objects per call", n)
	}
	if n := testing.AllocsPerRun(100, func() {
		if got := sim.computeTargetState(dfa, start, 1, nil); got != target {
			panic("duplicate DFA target")
		}
	}); n != 0 {
		t.Fatalf("SLL simulation with existing DFA target allocated %.2f objects per call", n)
	}
}

func TestATNConfigSetPreservesPublicAddIdentity(t *testing.T) {
	state := NewBasicState()
	left := NewATNConfig6(state, 1, NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 8))
	right := NewATNConfig6(state, 1, NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 9))
	set := NewATNConfigSet(true)
	set.Add(left, nil)
	set.Add(right, nil)
	if left.GetContext().length() != 2 || set.Hash() != 31+left.Hash() || !set.ContainsFast(right) {
		t.Fatal("merging an added configuration did not update the caller's configuration")
	}
	left.SetContext(BasePredictionContextEMPTY)
	if set.Hash() != 31+left.Hash() {
		t.Fatal("external mutation of the added configuration stopped being visible")
	}
}

func TestParseTreeSlimPreservesTextAndSpans(t *testing.T) {
	source := &TokenSourceCharStreamPair{charStream: NewInputStream("hello")}
	token := NewCommonToken(source, 1, TokenDefaultChannel, 0, 4)
	token.SetTokenIndex(4)
	root := NewBaseParserRuleContext(nil, -1)
	rule := NewBaseParserRuleContext(root, 1)
	rule.SetStart(token)
	rule.SetStop(token)
	node := rule.AddTokenNode(token)
	want := rule.GetSourceInterval()
	rule.Slim()
	node.DetachParseState()
	if rule.GetParent() != nil || node.GetParent() != nil || token.GetInputStream() != nil ||
		rule.GetSourceInterval() != want || rule.GetText() != "hello" || rule.GetChildCount() != 1 {
		t.Fatal("slimming changed tree text or spans, or retained parse state")
	}
}

func TestDetachCachesTrimsParserScratch(t *testing.T) {
	parserSimScratchSpare.Swap(nil)
	simulator := NewParserATNSimulator(nil, nil, nil, nil)
	scratch := &parserSimScratch{
		closureBusy:      closureBusyTable{slots: make([]closureBusyEntry, 8192)},
		altSubsetScratch: altSubsetTable{slots: make([]altSubsetEntry, 8192)},
		pcArena: pcArena{
			singletons:   make([]pcSingletonNode, 65536),
			arrays:       make([]pcArrayNode, 4096),
			arrayParents: make([]pcID, 131072),
			arrayStates:  make([]int32, 32768),
			slots:        make([]pcID, 131072),
		},
	}
	scratch.pcArena.merges.slots = make([]pcMergeEntry, 131072)
	simulator.scratch = scratch
	simulator.resetContextArena()
	if cap(scratch.pcArena.singletons) != 65536 || len(scratch.pcArena.merges.slots) != 131072 {
		t.Fatal("active parses should retain large arena buffers across resets")
	}
	simulator.DetachCaches()
	if simulator.scratch != nil {
		t.Fatal("detached simulator still owns scratch")
	}
	if parserSimScratchSpare.Load() != scratch || cap(scratch.pcArena.arrays) != 4096 ||
		cap(scratch.pcArena.singletons) != 65536 || cap(scratch.pcArena.arrayParents) != 131072 ||
		cap(scratch.pcArena.arrayStates) != 32768 || len(scratch.pcArena.slots) != 131072 ||
		len(scratch.pcArena.merges.slots) != 131072 || len(scratch.closureBusy.slots) != 0 ||
		len(scratch.altSubsetScratch.slots) != 0 {
		t.Fatal("detached scratch did not retain the bounded scalar buffers")
	}
}
