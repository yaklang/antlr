package antlr

import (
	"strconv"
	"sync"
	"testing"
)

func newLookaheadATN() (*ATN, *BasicBlockStartState) {
	atn := NewATN(ATNTypeParser, 2)
	start, stop := NewBasicBlockStartState(), NewRuleStopState()
	atn.addState(start)
	atn.addState(stop)
	start.AddTransition(NewAtomTransition(stop, 1), -1)
	return atn, start
}

func newLookaheadParser(atn *ATN, tokenType int) *BaseParser {
	pair := &TokenSourceCharStreamPair{}
	tokens := []Token{
		NewCommonToken(pair, tokenType, TokenDefaultChannel, 0, 0),
		NewCommonToken(pair, TokenEOF, TokenDefaultChannel, 1, 0),
	}
	p := NewBaseParser(&CommonTokenStream{tokens: tokens, fetchedEOF: true})
	p.Interpreter = NewParserATNSimulator(p, atn, nil, nil)
	p.SetState(0)
	return p
}

func TestParserLookaheadPublication(t *testing.T) {
	atn, state := newLookaheadATN()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		p := newLookaheadParser(atn, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 32; i++ {
				p.GetErrorHandler().Sync(p)
			}
			if p.HasError() {
				t.Error("valid token rejected during concurrent initialization")
			}
		}()
	}
	close(start)
	wg.Wait()
	cached := state.GetNextTokenWithinRule()
	if cached == nil || !cached.readOnly || !cached.contains(1) || cached.contains(2) {
		t.Fatalf("unexpected lookahead set %v", cached)
	}

	// Existing callers can seed the exported field before running a parser.
	override := NewIntervalSet()
	override.addOne(2)
	state.NextTokenWithinRule = override
	p := newLookaheadParser(atn, 2)
	p.GetErrorHandler().Sync(p)
	if p.HasError() || state.GetNextTokenWithinRule() != override {
		t.Fatal("parser ignored explicitly supplied lookahead")
	}
	state.SetNextTokenWithinRule(nil)
	p.GetErrorHandler().Sync(p)
	if !p.HasError() || !state.GetNextTokenWithinRule().contains(1) {
		t.Fatal("clearing the cache did not restore the grammar's lookahead")
	}
}

func BenchmarkDefaultErrorStrategySync(b *testing.B) {
	atn, state := newLookaheadATN()
	atn.NextTokensNoContext(state)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		p := newLookaheadParser(atn, 1)
		for pb.Next() {
			p.GetErrorHandler().Sync(p)
		}
		if p.HasError() {
			b.Error("valid token rejected")
		}
	})
}

type alternatingChannelLexer struct {
	*sliceStubLexer
	calls int
}

func (l *alternatingChannelLexer) NextToken() Token {
	l.calls++
	tok := l.sliceStubLexer.NextToken()
	if t := tok.GetTokenType(); t > 0 && t%2 == 0 {
		tok.(*CommonToken).channel = TokenHiddenChannel
	}
	return tok
}

func TestTokenStreamChannelLookahead(t *testing.T) {
	lex := &alternatingChannelLexer{sliceStubLexer: &sliceStubLexer{BaseLexer: NewBaseLexer(NewInputStream("abcde"))}}
	stream := NewCommonTokenStream(lex, TokenHiddenChannel)
	if stream.LA(1) != 2 || stream.Index() != 1 || lex.calls != 2 {
		t.Fatal("first lookahead must fetch only through the first hidden token")
	}
	if stream.NextTokenOnChannel(1, TokenDefaultChannel) != 2 || stream.Index() != 1 {
		t.Fatal("explicit channel lookup used the stream channel or moved the cursor")
	}
	hidden := stream.GetHiddenTokensToRight(0, -1)
	if len(hidden) != 1 || hidden[0].GetTokenType() != 2 {
		t.Fatalf("unexpected hidden tokens %v", hidden)
	}
	stream.Consume()
	if stream.LA(-1) != 2 || stream.LA(1) != 4 || stream.LA(4096) != TokenEOF || stream.Index() != 3 {
		t.Fatal("channel lookahead or lookbehind changed the selected token")
	}
	stream.Consume()
	eof := stream.LT(1)
	if eof.GetTokenType() != TokenEOF || stream.LT(4096) != eof || stream.Index() != 5 || lex.calls != 6 {
		t.Fatal("expected one stable EOF token on the filtered stream")
	}
	if stream.NextTokenOnChannel(5, TokenHiddenChannel) != -1 || stream.getNumberOfOnChannelTokens() != 3 {
		t.Fatal("unexpected explicit channel result or count at EOF")
	}
	stream.Seek(0)
	if stream.LA(1) != 2 {
		t.Fatal("rewind did not select the first hidden token")
	}
	stream.Seek(20)
	if stream.LT(1) != eof {
		t.Fatal("seek beyond the buffer did not stop at EOF")
	}
	defer func() {
		if recover() != "cannot consume EOF" {
			t.Error("consuming EOF should panic")
		}
	}()
	stream.Consume()
}

func TestTokenStreamInitialCursor(t *testing.T) {
	lex := &sliceStubLexer{BaseLexer: NewBaseLexer(NewInputStream("abcde"))}
	stream := NewCommonTokenStream(lex, TokenHiddenChannel)
	eof := stream.LT(1)
	if eof.GetTokenType() != TokenEOF || stream.LT(2) != eof || stream.LT(-1) != nil || stream.Index() != 5 {
		t.Fatal("a channel with no matching tokens should contain only EOF")
	}

	lex = &sliceStubLexer{BaseLexer: NewBaseLexer(NewInputStream("abcde"))}
	stream = NewCommonTokenStream(lex, TokenDefaultChannel)
	stream.Consume()
	if stream.LA(1) != 2 || lex.count != 2 {
		t.Fatal("the first Consume should advance exactly one token")
	}
}

func BenchmarkTokenStreamLookahead(b *testing.B) {
	for _, k := range []int{1, 4096} {
		b.Run(strconv.Itoa(k), func(b *testing.B) {
			lex := &sliceStubLexer{BaseLexer: NewBaseLexer(NewInputStream("abcde"))}
			stream := NewCommonTokenStream(lex, TokenDefaultChannel)
			stream.Fill()
			want := stream.LT(k)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if stream.LT(k) != want {
					b.Fatal("lookahead changed")
				}
			}
		})
	}
}
