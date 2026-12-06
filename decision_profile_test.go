//go:build !antlr.nomutex

package antlr

import (
	"sync"
	"testing"
)

func TestDecisionProfile(t *testing.T) {
	SetDecisionProfileEnabled(false)
	ResetDecisionProfile()
	t.Cleanup(func() {
		SetDecisionProfileEnabled(false)
		ResetDecisionProfile()
	})

	atn, dfa := decisionProfileTestATN(2)
	predict := decisionProfileTestPredictor(atn, dfa, PredictionModeSLL)
	if alt := predict(); alt != 1 || len(SnapshotDecisionProfile()) != 0 {
		t.Fatalf("disabled profile changed prediction or collected a stat, alt=%d", alt)
	}

	SetDecisionProfileEnabled(true)
	atn, dfa = decisionProfileTestATN(2)
	predict = decisionProfileTestPredictor(atn, dfa, PredictionModeSLL)
	for i := 0; i < 2; i++ {
		if alt := predict(); alt != 1 {
			t.Fatalf("prediction %d returned alt %d", i, alt)
		}
	}
	stats := SnapshotDecisionProfile()
	if len(stats) != 1 {
		t.Fatalf("expected one decision, got %v", stats)
	}
	got := stats[0]
	if got.ATN != atn || got.Decision != 0 || got.RuleName != "choice" || got.RuleIndex != 0 || got.StateType != ATNStateBlockStart {
		t.Fatalf("incorrect decision identity: %+v", got)
	}
	if got.Invocations != 2 || got.DFAHitNoClosure != 1 || got.SLLClosureCalls != 2 || got.FullContextCalls != 0 ||
		got.FullContextClosureCalls != 0 || got.MaxConfigSetSize != 2 || got.TotalConfigsAdded != 3 || got.WallNanos == 0 {
		t.Fatalf("incorrect cold/warm counters: %+v", got)
	}

	ambiguousATN, ambiguousDFA := decisionProfileTestATN(1)
	if alt := decisionProfileTestPredictor(ambiguousATN, ambiguousDFA, PredictionModeLL)(); alt != 1 {
		t.Fatalf("full-context prediction returned alt %d", alt)
	}
	stats = SnapshotDecisionProfile()
	if len(stats) != 2 {
		t.Fatalf("different ATNs must have separate stats: %+v", stats)
	}
	for _, stat := range stats {
		if stat.ATN == ambiguousATN && (stat.FullContextCalls != 1 || stat.FullContextClosureCalls < 2 ||
			stat.DFAHitNoClosure != 0 || stat.LLModeInvocations != 1) {
			t.Fatalf("incorrect full-context counters: %+v", stat)
		}
	}
	ResetDecisionProfile()
	if !DecisionProfileEnabled() || len(SnapshotDecisionProfile()) != 0 {
		t.Fatal("reset must clear the profile and leave it enabled")
	}
}

func TestDecisionProfileConcurrent(t *testing.T) {
	ResetDecisionProfile()
	SetDecisionProfileEnabled(true)
	t.Cleanup(func() {
		SetDecisionProfileEnabled(false)
		ResetDecisionProfile()
	})

	atn, dfa := decisionProfileTestATN(2)
	decisionProfileTestPredictor(atn, dfa, PredictionModeSLL)()
	ResetDecisionProfile()
	const workers, predictions = 8, 50
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			predict := decisionProfileTestPredictor(atn, dfa, PredictionModeSLL)
			for j := 0; j < predictions; j++ {
				if alt := predict(); alt != 1 {
					t.Errorf("prediction returned alt %d", alt)
				}
			}
		}()
	}
	_ = SnapshotDecisionProfile()
	wg.Wait()
	stats := SnapshotDecisionProfile()
	if len(stats) != 1 || stats[0].Invocations != workers*predictions || stats[0].DFAHitNoClosure != workers*predictions {
		t.Fatalf("incorrect concurrent counts: %+v", stats)
	}

	sim := NewParserATNSimulator(nil, atn, []*DFA{dfa}, nil)
	inFlight := sim.startDecisionProfile(0)
	ResetDecisionProfile()
	inFlight.finish(true)
	if len(SnapshotDecisionProfile()) != 0 {
		t.Fatal("a prediction started before reset was counted after reset")
	}
}

func decisionProfileTestATN(secondToken int) (*ATN, *DFA) {
	atn := NewATN(ATNTypeParser, 2)
	start := NewBasicBlockStartState()
	first := NewBasicState()
	second := NewBasicState()
	stop := NewRuleStopState()
	for _, state := range []ATNState{start, first, second, stop} {
		state.SetRuleIndex(0)
		atn.addState(state)
	}
	start.AddTransition(NewEpsilonTransition(first, -1), -1)
	start.AddTransition(NewEpsilonTransition(second, -1), -1)
	first.AddTransition(NewAtomTransition(stop, 1), -1)
	second.AddTransition(NewAtomTransition(stop, secondToken), -1)
	atn.defineDecisionState(start)
	return atn, NewDFA(start, 0)
}

func decisionProfileTestPredictor(atn *ATN, dfa *DFA, mode int) func() int {
	stream := &fixedTokenStream{tokens: []Token{
		NewCommonToken(&TokenSourceCharStreamPair{}, 1, TokenDefaultChannel, 0, 0),
		NewCommonToken(&TokenSourceCharStreamPair{}, TokenEOF, TokenDefaultChannel, 1, 0),
	}}
	parser := NewBaseParser(stream)
	parser.RuleNames = []string{"choice"}
	sim := NewParserATNSimulator(parser, atn, []*DFA{dfa}, NewPredictionContextCache())
	parser.Interpreter = sim
	sim.SetPredictionMode(mode)
	return func() int { return sim.AdaptivePredict(parser, stream, 0, ParserRuleContextEmpty) }
}
