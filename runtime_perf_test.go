package antlr

import (
	"sync"
	"testing"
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
