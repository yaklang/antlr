package antlr

import (
	"reflect"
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
	ts.Fill()
	if len(ts.tokens) != 6 {
		t.Fatalf("expected 6 tokens including EOF, got %d", len(ts.tokens))
	}
	origCap := cap(ts.tokens)
	origPtr := reflect.ValueOf(ts.tokens[:cap(ts.tokens)]).Pointer()

	lex2 := &sliceStubLexer{BaseLexer: NewBaseLexer(NewASCIIInputStream("abcde"))}
	ts.SetTokenSource(lex2)
	if len(ts.tokens) != 0 || cap(ts.tokens) != origCap {
		t.Fatalf("SetTokenSource did not preserve slice capacity: len=%d cap=%d origCap=%d", len(ts.tokens), cap(ts.tokens), origCap)
	}
	if ptr := reflect.ValueOf(ts.tokens[:cap(ts.tokens)]).Pointer(); ptr != origPtr {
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
			states[0].setIthEdge((round%30)+1, states[(round+1)%len(states)])
			atn.edgeMu.Unlock()
		}
	}()

	// Concurrent lock-free readers hitting hot path
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := 0; round < 2000; round++ {
				_ = dfa.getPrecedenceStartState(round % 12)
				_ = sim.getExistingTargetState(states[0], (round+id)%30)
			}
		}(r)
	}
	wg.Wait()
}
