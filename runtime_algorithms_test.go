package antlr

import (
	"slices"
	"strings"
	"testing"
)

func TestCommonTokenStreamRetainedTokens(t *testing.T) {
	newLexer := func() *sliceStubLexer {
		return &sliceStubLexer{BaseLexer: NewBaseLexer(NewInputStream("abcde"))}
	}
	for _, reset := range []bool{false, true} {
		name := "SetTokenSource"
		if reset {
			name = "Reset"
		}
		t.Run(name, func(t *testing.T) {
			lex := newLexer()
			stream := NewCommonTokenStream(lex, TokenDefaultChannel)
			stream.Fill()
			view := stream.GetAllTokens()
			want := slices.Clone(view)
			_ = stream.BorrowTokens() // A later borrow must still preserve the retained view.

			if reset {
				lex.count = 0
				stream.Reset()
			} else {
				stream.SetTokenSource(newLexer())
			}
			stream.Fill()
			if !slices.Equal(view, want) {
				t.Fatal("reusing the stream modified the previously returned tokens")
			}
			if stream.Get(0) == view[0] {
				t.Fatal("the new source should have produced a new first token")
			}
		})
	}
}

func TestZeroCopyInputStreamByteBoundaries(t *testing.T) {
	for n := 1; n <= 33; n++ {
		for i := 0; i < n; i++ {
			for _, high := range []string{"\x00", "\x7f", "\u0080", "界", "\xff"} {
				input := strings.Repeat("a", i) + high + strings.Repeat("b", n-i-1)
				got, want := NewZeroCopyInputStream(input), NewInputStream(input)
				_, isASCII := got.(*ASCIIInputStream)
				if isASCII != (high[0] < 0x80) || got.Size() != want.Size() {
					t.Fatalf("input %q selected %T, size %d (want %d)", input, got, got.Size(), want.Size())
				}
				got.Seek(i)
				want.Seek(i)
				if got.LA(1) != want.LA(1) || got.GetText(i, i) != want.GetText(i, i) {
					t.Fatalf("input %q diverged at rune %d", input, i)
				}
			}
		}
	}
}

func TestPrecedenceStartStateGrowth(t *testing.T) {
	start := NewStarLoopEntryState()
	start.precedenceRuleDecision = true
	dfa := NewDFA(start, 0)
	targets := make(map[int]*DFAState)
	for _, level := range []int{0, 2, 1, 7, 32, 5, 128, 2} {
		targets[level] = NewDFAState(level, nil)
		dfa.setPrecedenceStartState(level, targets[level])
	}
	dfa.setPrecedenceStartState(-1, targets[0])
	for level := -1; level <= 129; level++ {
		if got := dfa.getPrecedenceStartState(level); got != targets[level] {
			t.Fatalf("precedence %d: got %p, want %p", level, got, targets[level])
		}
	}

	dfa = NewDFA(start, 0)
	s0 := dfa.getS0()
	reallocations := 0
	for level := 0; level < 256; level++ {
		before := s0.edges.Load()
		dfa.setPrecedenceStartState(level, targets[0])
		if s0.edges.Load() != before {
			reallocations++
		}
	}
	if reallocations > 16 {
		t.Fatalf("growing through 256 levels reallocated the edge table %d times", reallocations)
	}
}

func TestArenaTokenFactorySteadyStateAllocations(t *testing.T) {
	arena := NewArenaTokenFactory(4)
	pair := &TokenSourceCharStreamPair{}
	allocs := testing.AllocsPerRun(10, func() {
		arena.Reset()
		for i := 0; i < 32; i++ {
			arena.Create(pair, 1, "x", TokenDefaultChannel, i, i, 1, i)
		}
	})
	if allocs != 0 {
		t.Fatalf("a warmed arena allocated %.1f times per batch", allocs)
	}
}

func TestLexerDFAAndArenaReuse(t *testing.T) {
	// Three literal lexer rules: 'a', newline and '界'. Only ASCII transitions
	// can be cached by the lexer DFA.
	symbols := []rune{'a', '\n', '界'}
	atn := NewATN(ATNTypeLexer, len(symbols))
	mode := NewTokensStartState()
	atn.addState(mode)
	atn.modeToStartState = []*TokensStartState{mode}
	for i, symbol := range symbols {
		from, stop := NewBasicState(), NewRuleStopState()
		from.SetRuleIndex(i)
		stop.SetRuleIndex(i)
		atn.addState(from)
		atn.addState(stop)
		mode.AddTransition(NewEpsilonTransition(from, -1), -1)
		from.AddTransition(NewAtomTransition(stop, int(symbol)), -1)
		atn.ruleToTokenType = append(atn.ruleToTokenType, i+1)
	}

	lex := NewBaseLexer(nil)
	lex.Interpreter = NewLexerATNSimulator(lex, atn, []*DFA{NewDFA(mode, 0)}, NewPredictionContextCache())
	arena := NewArenaTokenFactory(2)
	lex.SetTokenFactory(arena)
	stream := NewCommonTokenStream(lex, TokenDefaultChannel)
	for _, input := range []string{"aa", "a\n界a", "", "界a", "aa"} {
		arena.Reset()
		lex.SetInputStream(NewZeroCopyInputStream(input))
		stream.SetTokenSource(lex)
		stream.Fill()
		line, column, index := 1, 0, 0
		for _, symbol := range input {
			tok := stream.Get(index)
			if tok.GetTokenType() != slices.Index(symbols, symbol)+1 || tok.GetText() != string(symbol) ||
				tok.GetStart() != index || tok.GetStop() != index || tok.GetTokenIndex() != index ||
				tok.GetLine() != line || tok.GetColumn() != column {
				t.Fatalf("input %q at rune %d: unexpected token %s", input, index, tok)
			}
			index++
			column++
			if symbol == '\n' {
				line++
				column = 0
			}
		}
		eof := stream.Get(index)
		if stream.Size() != index+1 || eof.GetTokenType() != TokenEOF || eof.GetStart() != index || eof.GetStop() != index-1 {
			t.Fatalf("input %q: unexpected end %s, size %d", input, eof, stream.Size())
		}
	}
}

func TestTokenStreamIntervalText(t *testing.T) {
	pair := &TokenSourceCharStreamPair{charStream: NewInputStream("a 界")}
	stream := &CommonTokenStream{fetchedEOF: true, tokens: []Token{
		CommonTokenFactoryDEFAULT.Create(pair, 1, "", TokenDefaultChannel, 0, 0, 1, 0),
		CommonTokenFactoryDEFAULT.Create(pair, 2, "", TokenHiddenChannel, 1, 1, 1, 1),
		CommonTokenFactoryDEFAULT.Create(pair, 3, "override", TokenDefaultChannel, 2, 2, 1, 2),
		CommonTokenFactoryDEFAULT.Create(pair, TokenEOF, "", TokenDefaultChannel, 3, 2, 1, 3),
	}}
	for _, tc := range []struct {
		start, stop int
		want        string
	}{
		{0, 0, "a"}, {1, 2, " override"}, {2, 2, "override"},
		{0, 3, "a override"}, {0, 99, "a override"}, {3, 3, ""},
		{-1, 0, ""}, {0, -1, ""}, {2, 1, ""}, {99, 101, ""},
	} {
		if got := stream.GetTextFromInterval(NewInterval(tc.start, tc.stop)); got != tc.want {
			t.Errorf("[%d,%d] = %q, want %q", tc.start, tc.stop, got, tc.want)
		}
	}
}

type contextWithTextOverride struct{ *BaseParserRuleContext }

func (*contextWithTextOverride) GetText() string { return "override" }

func TestRuleContextText(t *testing.T) {
	ctx := NewBaseParserRuleContext(nil, -1)
	if got := ctx.GetText(); got != "" {
		t.Fatalf("empty rule text = %q", got)
	}
	nested := NewBaseParserRuleContext(ctx, 0)
	ctx.AddChild(nested)
	nested.AddChild(&contextWithTextOverride{NewBaseParserRuleContext(nested, 0)})
	if got := ctx.GetText(); got != "override" {
		t.Fatalf("unary rule text = %q", got)
	}
	pair := &TokenSourceCharStreamPair{charStream: NewInputStream("界")}
	ctx.AddTokenNode(CommonTokenFactoryDEFAULT.Create(pair, 1, "", 0, 0, 0, 1, 0))
	ctx.AddErrorNode(CommonTokenFactoryDEFAULT.Create(pair, 2, "?", 0, 0, 0, 1, 0))
	if got := ctx.GetText(); got != "override界?" {
		t.Fatalf("mixed rule text = %q", got)
	}
}

func TestDeserializedStateLinksAndDecisions(t *testing.T) {
	// All three block starts point forward. One loop points backwards.
	data := []int32{8,
		ATNStateBlockStart, 0, 5,
		ATNStatePlusBlockStart, 0, 6,
		ATNStateStarBlockStart, 0, 7,
		ATNStateLoopEnd, 0, 4,
		ATNStateLoopEnd, 0, 0,
		ATNStateBlockEnd, 0, ATNStateBlockEnd, 0, ATNStateBlockEnd, 0,
		1, 2, 0, // non-greedy state 2, no precedence states
		3, 2, 0, 1, // decision order differs from state order
	}
	d := NewATNDeserializer(nil)
	d.data = data
	atn := NewATN(ATNTypeParser, 1)
	d.readStates(atn)
	d.readDecisions(atn)
	for i := 0; i < 3; i++ {
		if atn.states[i].(BlockStartState).getEndState() != atn.states[5+i] {
			t.Fatalf("incorrect end of block %d", i)
		}
	}
	if atn.states[3].(*LoopEndState).loopBackState != atn.states[4] || atn.states[4].(*LoopEndState).loopBackState != atn.states[0] {
		t.Fatal("incorrect loop targets")
	}
	for i, n := range []int{2, 0, 1} {
		state := atn.DecisionToState[i]
		if state != atn.states[n] || state.getDecision() != i || state.getNonGreedy() != (n == 2) {
			t.Fatalf("incorrect decision %d", i)
		}
	}
}

func TestDeserializedIntervalSets(t *testing.T) {
	for _, ranges := range [][]int32{nil, {0, 0}, {1, 2, 5, 8, 100, 200}, {7, 9, 2, 4, 5, 6, 1, 3}, {10, 20, 14, 15, 18, 25}} {
		for _, eof := range []int32{0, 1} {
			data := []int32{1, int32(len(ranges) / 2), eof}
			d := NewATNDeserializer(nil)
			d.data = append(data, ranges...)
			s := d.readSets(nil, nil)[0]
			want := NewIntervalSet()
			if eof != 0 {
				want.addOne(TokenEOF)
			}
			for i := 0; i < len(ranges); i += 2 {
				want.addRange(int(ranges[i]), int(ranges[i+1]))
			}
			if !s.Equals(want) || d.pos != len(d.data) {
				t.Fatalf("ranges %v EOF %d: got %v, want %v", ranges, eof, s.intervals, want.intervals)
			}
		}
	}
}
