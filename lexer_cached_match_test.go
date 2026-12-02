package antlr

import (
	"slices"
	"testing"
)

// Wrapping a stream exercises the CharStream implementation of execATN.
type wrappedLexerInput struct {
	CharStream
	depth, peak int
}

func (s *wrappedLexerInput) Mark() int {
	s.depth++
	s.peak = max(s.peak, s.depth)
	return s.depth
}

func (s *wrappedLexerInput) Release(marker int) {
	if marker != s.depth {
		panic("stream markers released out of order")
	}
	s.depth--
}

type lexerCursorEvent struct {
	kind                string
	index, line, column int
}

type cursorTestLexer struct {
	*BaseLexer
	events []lexerCursorEvent
}

func (l *cursorTestLexer) record(kind string) {
	l.events = append(l.events, lexerCursorEvent{kind, l.GetInputStream().Index(), l.GetLine(), l.GetCharPositionInLine()})
}

func (l *cursorTestLexer) Sempred(_ RuleContext, _, _ int) bool {
	l.record("predicate")
	return l.GetInputStream().LA(1) != 'x'
}

func (l *cursorTestLexer) Action(_ RuleContext, _, _ int) {
	l.record("action")
}

// The long rule has a position-dependent action after 'a' and a predicate
// after 'b'. The shorter 'a' can win after a speculative newline.
func newCursorTestLexer() *cursorTestLexer {
	rules := [][]int{{'a', '\n', 'b'}, {'a'}, {'\n'}, {'b'}, {'x'}, {'界'}, {'!', TokenEOF}, {'!'}}
	atn := NewATN(ATNTypeLexer, len(rules))
	mode := NewTokensStartState()
	atn.addState(mode)
	atn.modeToStartState = []*TokensStartState{mode}
	atn.lexerActions = []LexerAction{NewLexerCustomAction(0, 0)}
	for i, symbols := range rules {
		next := func() *BasicState {
			s := NewBasicState()
			s.SetRuleIndex(i)
			atn.addState(s)
			return s
		}
		state := next()
		mode.AddTransition(NewEpsilonTransition(state, -1), -1)
		for j, ch := range symbols {
			target := next()
			state.AddTransition(NewAtomTransition(target, ch), -1)
			state = target
			if i == 0 && j == 0 {
				target = next()
				state.AddTransition(NewActionTransition(target, i, 0, false), -1)
				state = target
			}
		}
		stop := NewRuleStopState()
		stop.SetRuleIndex(i)
		atn.addState(stop)
		if i == 0 {
			state.AddTransition(NewPredicateTransition(stop, i, 0, false), -1)
		} else {
			state.AddTransition(NewEpsilonTransition(stop, -1), -1)
		}
		atn.ruleToTokenType = append(atn.ruleToTokenType, i+1)
	}
	lex := &cursorTestLexer{BaseLexer: NewBaseLexer(nil)}
	lex.Virt = lex
	lex.Interpreter = NewLexerATNSimulator(lex, atn, []*DFA{NewDFA(mode, 0)}, NewPredictionContextCache())
	lex.RemoveErrorListeners()
	return lex
}

func (l *cursorTestLexer) scan(stream CharStream) []string {
	l.SetInputStream(stream)
	l.events = l.events[:0]
	var tokens []string
	for {
		start := stream.Index()
		tok := l.NextToken()
		tokens = append(tokens, tok.String())
		if tok.GetTokenType() == TokenEOF {
			return tokens
		}
		if stream.Index() <= start {
			panic("literal lexer emitted a token without consuming a symbol")
		}
	}
}

func checkLexerCursor(t *testing.T, fast, reference *cursorTestLexer, s string, input func(string) CharStream) {
	t.Helper()
	wrapped := &wrappedLexerInput{CharStream: input(s)}
	want := reference.scan(wrapped)
	got := fast.scan(input(s))
	if !slices.Equal(got, want) || !slices.Equal(fast.events, reference.events) {
		t.Fatalf("input %q: tokens %v, events %v (want %v, %v)", s, got, fast.events, want, reference.events)
	}
	if wrapped.depth != 0 || wrapped.peak < 2 {
		t.Fatalf("input %q: marker depth %d, peak %d", s, wrapped.depth, wrapped.peak)
	}
}

func TestCachedLexerCursor(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input func(string) CharStream
	}{
		{"runes", func(s string) CharStream { return NewInputStream(s) }},
		{"auto", NewZeroCopyInputStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fast, reference := newCursorTestLexer(), newCursorTestLexer()
			for _, s := range []string{"a\nb!", "a\nx", "a\nx", "a\nbx", "a\nba\nb!", "a\n界", "!!", "a\n", "?", ""} {
				checkLexerCursor(t, fast, reference, s, tc.input)
				if s == "a\nb!" && !slices.Contains(fast.events, lexerCursorEvent{"action", 1, 2, 1}) {
					t.Fatalf("the indexed action was not observed at its offset: %v", fast.events)
				}
			}
		})
	}
}

func TestCachedLexerSelfLoopRollback(t *testing.T) {
	start, word, suffix := NewDFAState(0, nil), NewDFAState(1, nil), NewDFAState(2, nil)
	word.isAcceptState = true
	word.setPrediction(1)
	dfa := NewDFA(nil, 0)
	dfa.setS0(start)
	sim := NewLexerATNSimulator(nil, NewATN(ATNTypeLexer, 1), []*DFA{dfa}, nil)
	sim.addDFAEdge(start, 'a', word, nil)
	sim.addDFAEdge(word, 'a', word, nil)
	sim.addDFAEdge(word, '\n', suffix, nil)
	sim.addDFAEdge(suffix, 'x', suffix, nil)
	sim.addDFAEdge(suffix, '!', ATNSimulatorError, nil)

	const source = "aaa\nxx!"
	for _, input := range []CharStream{NewASCIIInputStream(source), NewInputStream(source)} {
		sim.reset()
		if sim.Match(input, 0) != 1 || input.Index() != 3 || input.LA(1) != '\n' || sim.Line != 1 || sim.CharPositionInLine != 3 {
			t.Fatalf("%T did not rewind to the last accept: index=%d line=%d column=%d", input, input.Index(), sim.Line, sim.CharPositionInLine)
		}
		if sim.prevAccept.dfaState != word || sim.prevAccept.index != input.Index() {
			t.Fatal("the saved accepting state does not match the restored cursor")
		}
	}
}

func FuzzCachedLexerCursor(f *testing.F) {
	for _, s := range []string{"a\nb!", "a\nbx\na", "!!", "a\n界", "\xffa", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1024 {
			t.Skip()
		}
		fast, reference := newCursorTestLexer(), newCursorTestLexer()
		checkLexerCursor(t, fast, reference, s, NewZeroCopyInputStream)
		checkLexerCursor(t, fast, reference, s, NewZeroCopyInputStream)
	})
}
