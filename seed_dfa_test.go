package antlr

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"slices"
	"sync"
	"testing"
	"unsafe"
)

var seedTestATNData = []int32{4, ATNTypeParser, 5, -1}

// Both alternatives consume 1 inside a shared subrule. Distinct callers of
// that rule create a singleton and a merged array context in the DFA start.
func seedTestATN(precedence bool) (*ATN, *DFA) {
	atn := NewATN(ATNTypeParser, 5)
	var start DecisionState = NewBasicBlockStartState()
	if precedence {
		entry := NewStarLoopEntryState()
		entry.precedenceRuleDecision = true
		start = entry
	}
	split, left, right, other := NewBasicState(), NewBasicState(), NewBasicState(), NewBasicState()
	follow := []*BasicState{NewBasicState(), NewBasicState(), NewBasicState()}
	sub, subStop, stop := NewRuleStartState(), NewRuleStopState(), NewRuleStopState()
	perfAddStates(atn, start, split, left, right, other, follow[0], follow[1], follow[2], sub, subStop, stop)
	sub.SetRuleIndex(1)
	subStop.SetRuleIndex(1)
	atn.defineDecisionState(start)
	start.AddTransition(NewEpsilonTransition(split, -1), -1)
	start.AddTransition(NewEpsilonTransition(other, -1), -1)
	split.AddTransition(NewEpsilonTransition(left, -1), -1)
	split.AddTransition(NewEpsilonTransition(right, -1), -1)
	for i, call := range []*BasicState{left, right, other} {
		call.AddTransition(NewRuleTransition(sub, 1, 0, follow[i]), -1)
	}
	sub.AddTransition(NewAtomTransition(subStop, 1), -1)
	follow[0].AddTransition(NewAtomTransition(stop, 2), -1)
	follow[1].AddTransition(NewAtomTransition(stop, 4), -1)
	follow[2].AddTransition(NewAtomTransition(stop, 3), -1)
	return atn, NewDFA(start, 0)
}

func seedTestParser(atn *ATN, dfa *DFA, cache *PredictionContextCache, mode int) *BaseParser {
	parser := NewBaseParser(nil)
	parser.RuleNames = []string{"choice", "subrule"}
	parser.RemoveErrorListeners()
	parser.Interpreter = NewParserATNSimulator(parser, atn, []*DFA{dfa}, cache)
	parser.Interpreter.SetPredictionMode(mode)
	return parser
}

func seedTestPredict(parser *BaseParser, precedence int, tokenTypes ...int) int {
	stream := &fixedTokenStream{}
	for i, tokenType := range append(slices.Clone(tokenTypes), TokenEOF) {
		stream.tokens = append(stream.tokens, NewCommonToken(&TokenSourceCharStreamPair{}, tokenType, TokenDefaultChannel, i, i))
	}
	parser.SetTokenStream(stream)
	parser.precedenceStack[0] = precedence
	return parser.Interpreter.AdaptivePredict(parser, stream, 0, ParserRuleContextEmpty)
}

func TestSeedDFARegularAndPrecedence(t *testing.T) {
	for _, test := range []struct {
		name       string
		precedence bool
	}{
		{"regular", false},
		{"precedence", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			atn, warm := seedTestATN(test.precedence)
			cache := NewPredictionContextCache()
			parser := seedTestParser(atn, warm, cache, PredictionModeLL)
			for _, precedence := range []int{0, 3, 7} {
				if got := seedTestPredict(parser, precedence, 1, 2); got != 1 {
					t.Fatalf("warm prediction got %d, error %v", got, parser.GetError())
				}
			}
			cache.Clear() // State spans still own the original context generation.
			data, err := ExportSeedDFA(seedTestATNData, []*DFA{warm}, cache)
			if err != nil {
				t.Fatal(err)
			}
			nodes, _, decisions, err := decodeSeedDFA(seedTestATNData, data, 1)
			if err != nil || len(decisions) != 1 {
				t.Fatalf("decode returned %d decisions, %v", len(decisions), err)
			}
			if !slices.ContainsFunc(nodes, func(n seedContext) bool { return n.array && len(n.parents) == 2 }) {
				t.Fatal("seed lost a merged start context")
			}
			expectedStarts := 1
			if test.precedence {
				expectedStarts = 3
			}
			if got := len(decisions[0].starts); got != expectedStarts {
				t.Fatalf("got %d starts, want %d", got, expectedStarts)
			}

			coldATN, imported := seedTestATN(test.precedence)
			if ok, err := ImportSeedDFA(seedTestATNData, []*DFA{imported}, cache, data); !ok || err != nil {
				t.Fatalf("import returned %v, %v", ok, err)
			}
			roundTrip, err := ExportSeedDFA(seedTestATNData, []*DFA{imported}, cache)
			if err != nil || !bytes.Equal(data, roundTrip) {
				t.Fatalf("re-export changed the seed, error %v", err)
			}
			warmStates, importedStates := warm.sortedStates(), imported.sortedStates()
			for i, state := range importedStates {
				if !slices.Equal(state.GetAltSet(), warmStates[i].GetAltSet()) {
					t.Fatalf("state %d alternatives changed", i)
				}
			}
			root := imported.getS0()
			if test.precedence {
				root = imported.getPrecedenceStartState(7)
				if imported.getPrecedenceStartState(5) != nil {
					t.Fatal("precedence gap became a cached start")
				}
			}
			interior := root.getExistingEdge(2)
			leaf := interior.getExistingEdge(3)
			if leaf.seedAcceptCount == 0 || leaf.parserConfigs.store != nil {
				t.Fatal("accept leaf retained configurations")
			}
			if imported.ApproxBytes() <= 0 || imported.Len() != warm.Len() {
				t.Fatal("seeded DFA storage or count is invalid")
			}
			importParser := seedTestParser(coldATN, imported, cache, PredictionModeLL)
			if got := seedTestPredict(importParser, 7, 1, 2); got != 1 || importParser.HasError() {
				t.Fatalf("warm edge prediction returned %d, %v", got, importParser.GetError())
			}
			if interior.getExistingEdge(5) != nil || interior.getExistingEdge(4) != nil {
				t.Fatal("unseen edges unexpectedly present before prediction")
			}
			if got := seedTestPredict(importParser, 7, 1, 4); got != 1 || interior.getExistingEdge(5) != leaf {
				t.Fatalf("cold extension to existing leaf failed, got alt %d", got)
			}
			if got := seedTestPredict(importParser, 7, 1, 3); got != 2 || interior.getExistingEdge(4) == nil {
				t.Fatalf("cold extension to new state failed, got alt %d", got)
			}
			if got := seedTestPredict(importParser, 7, 1, 5); got != ATNInvalidAltNumber ||
				!importParser.HasError() || interior.getExistingEdge(6) != ATNSimulatorError {
				t.Fatalf("cold error edge got alt %d, error %v", got, importParser.GetError())
			}
			if test.precedence {
				if got := seedTestPredict(importParser, 9, 1, 3); got != 2 || imported.getPrecedenceStartState(9) != root {
					t.Fatalf("cold precedence start failed to reuse the imported interior, got %d", got)
				}
			}
			imported.Clear()
			cache.Clear()
			if imported.Len() != 0 || imported.getPrecedenceDfa() != test.precedence ||
				(test.precedence && imported.getPrecedenceStartState(7) != nil) {
				t.Fatal("Clear did not drop seed states")
			}
			if got := seedTestPredict(importParser, 7, 1, 3); got != 2 {
				t.Fatalf("prediction after Clear got %d", got)
			}
		})
	}
}

type seedTestListener struct {
	DefaultErrorListener
	fallbacks int
}

func (l *seedTestListener) ReportAttemptingFullContext(_ Parser, _ *DFA, _, _ int, alts *BitSet, configs *ATNConfigSet) {
	if alts.length() == 2 && len(configs.configs) == 2 {
		l.fallbacks++
	}
}

func TestSeedDFAFullContext(t *testing.T) {
	atn, warm := decisionProfileTestATN(1)
	parser := seedTestParser(atn, warm, nil, PredictionModeLL)
	if got := seedTestPredict(parser, 0, 1); got != 1 {
		t.Fatalf("warm LL predicted %d", got)
	}
	data, err := ExportSeedDFA(seedTestATNData, []*DFA{warm}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, imported := decisionProfileTestATN(1)
	if ok, err := ImportSeedDFA(seedTestATNData, []*DFA{imported}, nil, data); !ok || err != nil {
		t.Fatalf("import returned %v, %v", ok, err)
	}
	state := imported.getS0().getExistingEdge(2)
	if !state.requiresFullContext || state.parserConfigs.length != 2 || !slices.Equal(state.GetAltSet(), []int{1, 2}) {
		t.Fatal("full-context state lost configs or alternatives")
	}
	ll := seedTestParser(imported.atnStartState.GetATN(), imported, nil, PredictionModeLL)
	listener := &seedTestListener{}
	ll.AddErrorListener(listener)
	if got := seedTestPredict(ll, 0, 1); got != 1 || listener.fallbacks != 1 {
		t.Fatalf("seeded LL predicted %d with %d full-context reports", got, listener.fallbacks)
	}
	ll.Interpreter.SetPredictionMode(PredictionModeSLL)
	if got := seedTestPredict(ll, 0, 1); got != 1 || listener.fallbacks != 1 {
		t.Fatalf("seeded SLL predicted %d with %d full-context reports", got, listener.fallbacks)
	}
}

type seedPredicateParser struct {
	*BaseParser
	allow   bool
	context RuleContext
}

func (p *seedPredicateParser) Sempred(ctx RuleContext, rule, pred int) bool {
	if rule != 0 || pred != 0 {
		return false
	}
	p.context = ctx
	return p.allow
}

func TestSeedDFASymbolicPredicates(t *testing.T) {
	for _, test := range []struct {
		name                     string
		secondToken, rejectedAlt int
	}{
		{"unique", 2, ATNInvalidAltNumber},
		{"conflict", 1, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			build := func() (*seedPredicateParser, *DFA) {
				atn, dfa := decisionProfileTestATN(test.secondToken)
				entry, guarded, alternate := NewBasicState(), NewBasicState(), NewBasicState()
				perfAddStates(atn, entry, guarded, alternate)
				first := atn.states[1]
				dfa.atnStartState.GetTransitions()[0] = NewEpsilonTransition(entry, -1)
				entry.AddTransition(NewPredicateTransition(guarded, 0, 0, true), -1)
				guarded.AddTransition(NewPrecedencePredicateTransition(first, 2), -1)
				entry.AddTransition(NewPredicateTransition(alternate, 0, 1, false), -1)
				alternate.AddTransition(NewEpsilonTransition(first, -1), -1)
				base := seedTestParser(atn, dfa, nil, PredictionModeSLL)
				p := &seedPredicateParser{BaseParser: base, allow: true}
				base.Interpreter = NewParserATNSimulator(p, atn, []*DFA{dfa}, nil)
				base.Interpreter.SetPredictionMode(PredictionModeSLL)
				return p, dfa
			}
			trainer, warm := build()
			if got := seedTestPredict(trainer.BaseParser, 0, 1); got != 1 {
				t.Fatalf("warm alt = %d, error %v", got, trainer.GetError())
			}
			data, err := ExportSeedDFA(seedTestATNData, []*DFA{warm}, nil)
			if err != nil {
				t.Fatal(err)
			}
			parser, imported := build()
			// Force imported IDs to differ from the IDs in the training ATN.
			parser.GetATN().simSemantics.intern(NewPredicate(0, 8, true))
			if ok, err := ImportSeedDFA(seedTestATNData, []*DFA{imported}, nil, data); !ok || err != nil {
				t.Fatalf("import returned %v, %v", ok, err)
			}
			root := imported.getS0()
			accept := root.getExistingEdge(2)
			if accept.prediction != ATNInvalidAltNumber || accept.seedAcceptCount != 0 || accept.parserConfigs.length == 0 ||
				len(accept.predicates) == 0 || !root.hasSemanticContext() {
				t.Fatal("import lost predicate expressions or configurations")
			}
			if _, ok := accept.predicates[0].pred.(*OR); !ok {
				t.Fatalf("expected an OR of the two paths, got %v", accept.predicates[0].pred)
			}
			roundTrip, err := ExportSeedDFA(seedTestATNData, []*DFA{imported}, nil)
			if err != nil || !bytes.Equal(data, roundTrip) {
				t.Fatalf("re-export changed the seed, error %v", err)
			}
			for _, mode := range []int{PredictionModeSLL, PredictionModeLL} {
				parser.Interpreter.SetPredictionMode(mode)
				parser.allow = true
				if got := seedTestPredict(parser.BaseParser, 0, 1); got != 1 || parser.context == nil {
					t.Fatalf("mode %d: accepted alt = %d, error %v", mode, got, parser.GetError())
				}
				if got := seedTestPredict(parser.BaseParser, 3, 1); got != test.rejectedAlt {
					t.Fatalf("mode %d: precedence rejection alt = %d, want %d", mode, got, test.rejectedAlt)
				}
				parser.SetError(nil)
				parser.allow = false
				if got := seedTestPredict(parser.BaseParser, 0, 1); got != test.rejectedAlt {
					t.Fatalf("mode %d: predicate rejection alt = %d, want %d", mode, got, test.rejectedAlt)
				}
				parser.SetError(nil)
			}
		})
	}
}

func TestSeedDFAOrderIndependentOfWarmup(t *testing.T) {
	build := func(tokens []int) []byte {
		atn, dfa := seedTestATN(true)
		p := seedTestParser(atn, dfa, nil, PredictionModeSLL)
		for _, token := range tokens {
			seedTestPredict(p, token, 1, token)
		}
		result, err := ExportSeedDFA(seedTestATNData, []*DFA{dfa}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if !bytes.Equal(build([]int{2, 3}), build([]int{3, 2})) {
		t.Fatal("equivalent decisions encoded differently after reversing warmup order")
	}
}

func TestSeedDFAElidesLeafOnlyContexts(t *testing.T) {
	atn, dfa := seedTestATN(false)
	cache := NewPredictionContextCache()
	seedTestPredict(seedTestParser(atn, dfa, cache, PredictionModeLL), 0, 1, 2)
	leaf := dfa.getS0().getExistingEdge(2).getExistingEdge(3)
	span := &leaf.parserConfigs
	// Give the leaf a second configuration and a prediction context that no
	// interior state references. Both configs still predict the same alt.
	first := span.configs()[0]
	out := span.store.reserve(span, 2)
	out[0], out[1] = first, first
	out[1].state = 1
	contexts := span.contexts
	contexts.mu.Lock()
	out[1].ctxID = contexts.singleton(pcEmptyID, 0, int32(calculateSingletonHash(BasePredictionContextEMPTY.Hash(), 0)))
	contexts.mu.Unlock()

	data, err := ExportSeedDFA(seedTestATNData, []*DFA{dfa}, cache)
	if err != nil {
		t.Fatal(err)
	}
	nodes, _, _, err := decodeSeedDFA(seedTestATNData, data, 1)
	if err != nil || slices.ContainsFunc(nodes, func(n seedContext) bool { return slices.Contains(n.states, 0) }) {
		t.Fatalf("export retained a leaf-only context, error %v", err)
	}
	_, cold := seedTestATN(false)
	if ok, err := ImportSeedDFA(seedTestATNData, []*DFA{cold}, nil, data); !ok || err != nil {
		t.Fatalf("import returned %v, %v", ok, err)
	}
	imported := cold.getS0().getExistingEdge(2).getExistingEdge(3)
	if !slices.Equal(imported.GetAltSet(), leaf.GetAltSet()) || imported.parserConfigs.length != 0 {
		t.Fatal("elided leaf lost its alternative multiplicity")
	}
}

func TestSeedDFASkipAndReject(t *testing.T) {
	atn, warm := seedTestATN(false)
	cache := NewPredictionContextCache()
	parser := seedTestParser(atn, warm, cache, PredictionModeLL)
	seedTestPredict(parser, 0, 1, 2)
	data, err := ExportSeedDFA(seedTestATNData, []*DFA{warm}, cache)
	if err != nil {
		t.Fatal(err)
	}
	coldATN, cold := seedTestATN(false)
	table := []*DFA{cold}

	for _, test := range []struct {
		name    string
		atn     []int32
		data    []byte
		wantErr bool
	}{
		{"empty", seedTestATNData, nil, false},
		{"wrong ATN", []int32{4, 2}, data, false},
		{"truncated header", seedTestATNData, data[:4], true},
		{"truncated payload", seedTestATNData, data[:len(data)-1], true},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := cache.ApproxBytes()
			ok, err := ImportSeedDFA(test.atn, table, cache, test.data)
			if ok || (err != nil) != test.wantErr || cold.getS0() != nil || cold.Len() != 0 || cache.ApproxBytes() != before {
				t.Fatalf("import returned %v, %v or mutated the destination", ok, err)
			}
		})
	}

	// Recompute the checksum to exercise validation after decode.
	contexts, _, decisions, err := decodeSeedDFA(seedTestATNData, data, 1)
	if err != nil {
		t.Fatal(err)
	}
	decisions[0].edges[0].index = atn.maxTokenType + 2
	invalid := encodeSeedDFA(seedTestATNData, contexts, nil, decisions)
	if ok, err := ImportSeedDFA(seedTestATNData, table, cache, invalid); ok || err == nil || cold.Len() != 0 {
		t.Fatalf("invalid edge returned %v, %v", ok, err)
	}
	invalid = append(slices.Clone(data), 0)
	binary.LittleEndian.PutUint32(invalid[seedHeaderSize-4:], crc32.ChecksumIEEE(invalid[seedHeaderSize:]))
	if ok, err := ImportSeedDFA(seedTestATNData, table, cache, invalid); ok || err == nil || cold.Len() != 0 {
		t.Fatalf("trailing payload returned %v, %v", ok, err)
	}

	seedTestPredict(seedTestParser(coldATN, cold, nil, PredictionModeSLL), 0, 1, 3)
	root := cold.getS0()
	if ok, err := ImportSeedDFA(seedTestATNData, table, cache, data); ok || err != nil || cold.getS0() != root {
		t.Fatalf("seed overwrote warm decision: %v, %v", ok, err)
	}
}

func TestSeedDFAConcurrentPrediction(t *testing.T) {
	atn, warm := seedTestATN(true)
	cache := NewPredictionContextCache()
	seedTestPredict(seedTestParser(atn, warm, cache, PredictionModeLL), 3, 1, 2)
	data, err := ExportSeedDFA(seedTestATNData, []*DFA{warm}, cache)
	if err != nil {
		t.Fatal(err)
	}
	coldATN, dfa := seedTestATN(true)
	if ok, err := ImportSeedDFA(seedTestATNData, []*DFA{dfa}, cache, data); !ok || err != nil {
		t.Fatalf("import returned %v, %v", ok, err)
	}
	var group sync.WaitGroup
	worker := func(id int) {
		parser := seedTestParser(coldATN, dfa, cache, PredictionModeLL)
		for i := 0; i < 100; i++ {
			token := 2 + (id+i)%3
			want := 1
			if token == 3 {
				want = 2
			}
			if got := seedTestPredict(parser, 3+(i%2), 1, token); got != want || parser.HasError() {
				t.Errorf("worker %d predicted %d, want %d, error %v", id, got, want, parser.GetError())
				return
			}
		}
	}
	for id := 0; id < 8; id++ {
		if unsafe.Sizeof(dfa.statesMu) == 0 {
			worker(id)
			continue
		}
		group.Add(1)
		go func() {
			defer group.Done()
			worker(id)
		}()
	}
	group.Wait()
}
