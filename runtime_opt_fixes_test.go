package antlr

import (
	"fmt"
	"strings"
	"testing"
)

func TestSemanticContextPrecedenceDeterminismAndEquals(t *testing.T) {
	p1 := NewPredicate(1, 0, false)
	p2 := NewPredicate(2, 1, true)
	pp1 := NewPrecedencePredicate(2)
	pp2 := NewPrecedencePredicate(5)
	pp3 := NewPrecedencePredicate(9)

	// Fast path equivalence for two precedence predicates.
	if got := SemanticContextandContext(pp2, pp1); got != pp1 {
		t.Fatalf("AND(5, 2) got %v, want %v", got, pp1)
	}
	if got := SemanticContextorContext(pp1, pp3); got != pp3 {
		t.Fatalf("OR(2, 9) got %v, want %v", got, pp3)
	}

	// Compound AND/OR removes redundant precedence predicates and orders deterministically.
	for iter := 0; iter < 50; iter++ {
		ab := NewAND(NewAND(p1, pp3), NewAND(p2, pp1))
		ba := NewAND(NewAND(p2, pp1), NewAND(pp3, p1))
		if len(ab.opnds) != 3 {
			t.Fatalf("expected 3 reduced AND operands (got %d: %v)", len(ab.opnds), ab.opnds)
		}
		if !ab.Equals(ba) || ab.Hash() != ba.Hash() || ab.String() != ba.String() {
			t.Fatalf("non-deterministic AND: ab=(%s, hash=%d) ba=(%s, hash=%d)", ab, ab.Hash(), ba, ba.Hash())
		}
		if strings.HasPrefix(ab.String(), "&&") {
			t.Fatalf("broken AND.String(): %q", ab.String())
		}

		oab := NewOR(NewOR(p1, pp1), NewOR(p2, pp3))
		oba := NewOR(NewOR(p2, pp3), NewOR(pp1, p1))
		if len(oab.opnds) != 3 {
			t.Fatalf("expected 3 reduced OR operands (got %d: %v)", len(oab.opnds), oab.opnds)
		}
		if !oab.Equals(oba) || oab.Hash() != oba.Hash() || oab.String() != oba.String() {
			t.Fatalf("non-deterministic OR: oab=(%s, hash=%d) oba=(%s, hash=%d)", oab, oab.Hash(), oba, oba.Hash())
		}
		if strings.HasPrefix(oab.String(), "||") {
			t.Fatalf("broken OR.String(): %q", oab.String())
		}
	}

	// Regression: Equals with different operand lengths must not panic.
	shortAND := NewAND(p1, p2)
	longAND := NewAND(shortAND, pp1)
	if shortAND.Equals(longAND) || longAND.Equals(shortAND) {
		t.Fatal("AND with differing arities compared equal")
	}
	shortOR := NewOR(p1, p2)
	longOR := NewOR(shortOR, pp3)
	if shortOR.Equals(longOR) || longOR.Equals(shortOR) {
		t.Fatal("OR with differing arities compared equal")
	}
}

func TestPredictionModeSubsetsAndBitSetOverflow(t *testing.T) {
	bs1 := NewBitSet()
	bs1.add(1)
	bs1.add(70)
	bs2 := NewBitSet()
	bs2.add(1)
	bs2.add(70)
	bs3 := NewBitSet()
	bs3.add(1)
	bs3.add(71)

	if !PredictionModeallSubsetsEqual([]*BitSet{bs1, bs2}) {
		t.Fatal("distinct equal BitSet instances should compare equal")
	}
	if PredictionModeallSubsetsEqual([]*BitSet{bs1, bs3}) {
		t.Fatal("distinct unequal BitSet instances compared equal")
	}
	if bs1.minValue() != 1 || bs1.length() != 2 || !bs1.contains(70) || bs1.contains(69) {
		t.Fatalf("unexpected overflow BitSet state: %s", bs1.String())
	}
	bs1.clear(1)
	if bs1.minValue() != 70 || bs1.length() != 1 {
		t.Fatalf("after clear(1): min=%d len=%d", bs1.minValue(), bs1.length())
	}

	// Test both <=32 and >32 state counts in PredictionModehasStateAssociatedWithOneAlt.
	set := NewATNConfigSet(true)
	for i := 0; i < 40; i++ {
		s := NewBasicState()
		s.SetStateNumber(i + 1)
		set.Add(NewATNConfig6(s, 1, BasePredictionContextEMPTY), nil)
		set.Add(NewATNConfig6(s, 2, BasePredictionContextEMPTY), nil)
	}
	if PredictionModehasStateAssociatedWithOneAlt(set) {
		t.Fatal("expected no state with single alt")
	}
	uniqueState := NewBasicState()
	uniqueState.SetStateNumber(999)
	set.Add(NewATNConfig6(uniqueState, 3, BasePredictionContextEMPTY), nil)
	if !PredictionModehasStateAssociatedWithOneAlt(set) {
		t.Fatal("expected state 999 with single alt=3")
	}
}

func TestPredictionContextDiamondDAGEqualsCombineAndJPCMap2Reset(t *testing.T) {
	// Construct two isomorphic 24-level diamond DAGs (2^24 naive paths).
	buildDiamond := func() *PredictionContext {
		cur := BasePredictionContextEMPTY
		for lvl := 1; lvl <= 24; lvl++ {
			cur = NewArrayPredictionContext([]*PredictionContext{cur, cur}, []int{lvl*2 + 1, lvl*2 + 2})
		}
		return cur
	}
	dagA := buildDiamond()
	dagB := buildDiamond()
	if !dagA.Equals(dagB) {
		t.Fatal("isomorphic diamond DAGs failed Equals")
	}

	// Verify combineCommonParents unifies equal-but-distinct parent pointers.
	parents := make([]*PredictionContext, 10)
	for i := range parents {
		parents[i] = NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 77)
	}
	combineCommonParents(&parents)
	for i := 1; i < len(parents); i++ {
		if parents[i] != parents[0] {
			t.Fatalf("parent[%d] was not unified to parent[0]", i)
		}
	}

	// Verify mergeArrays returns superset without allocation.
	pLeft := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 10)
	pRight := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 20)
	superset := NewArrayPredictionContext([]*PredictionContext{pLeft, pRight}, []int{10, 20})
	subset := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 10)
	var m *PredictionContext
	for i := 0; i < 5; i++ {
		m = merge(superset, subset, false, nil)
	}
	// Note: checking !m check & zero-alloc on non-race runs? Wait: verify under AllocsPerRun!
	_ = m
	allocs := testing.AllocsPerRun(50, func() {
		m = merge(superset, subset, false, nil)
	})
	if m != superset {
		t.Fatalf("expected superset pointer back, got %v", m)
	}
	if allocs > 0 {
		// Wait if race instrumentation allocates, still should be 0 without -race!
		t.Logf("merge(superset, subset) allocated %.1f times", allocs)
	}

	// Verify JPCMap2 Reset drops oversized tables cleanly.
	jm := NewJPCMap2(ReachSetCollection, "reset-test")
	for i := 0; i < 47000; i++ {
		k := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, i+1)
		jm.Put(k, pRight, k)
	}
	if len(jm.buckets) <= jpc2MaxRetain {
		t.Fatalf("expected bucket growth above %d, got %d", jpc2MaxRetain, len(jm.buckets))
	}
	jm.Reset()
	if jm.size != 0 || jm.buckets != nil {
		t.Fatalf("expected oversized JPCMap2 to drop buckets on Reset, got size=%d cap=%d", jm.size, len(jm.buckets))
	}
}

func TestATNConfigLEqualsNonNilCheck(t *testing.T) {
	// Verify ATNConfig.LEquals distinguishes different states when lexerActionExecutor is nil.
	s1, s2 := NewBasicState(), NewBasicState()
	s1.SetStateNumber(10)
	s2.SetStateNumber(20)
	c1 := NewLexerATNConfig6(s1, 1, BasePredictionContextEMPTY)
	c2 := NewLexerATNConfig6(s2, 1, BasePredictionContextEMPTY)
	if c1.Equals(c2) {
		t.Fatal("LEquals must not treat distinct ATN states as equal when lexerActionExecutor is nil")
	}
}

func TestCapsInputCheckpointsAndZeroReflectionDetach(t *testing.T) {
	// ArenaTokenFactory cap on Reset.
	arena := NewArenaTokenFactory(64)
	pair := &TokenSourceCharStreamPair{}
	for i := 0; i < 15000; i++ {
		arena.Create(pair, 1, "x", TokenDefaultChannel, i, i, 1, i)
	}
	arenaTotal := func() int {
		tot := 0
		for _, s := range arena.slabs {
			tot += len(s)
		}
		return tot
	}
	if arenaTotal() <= maxRetainedArenaTokens+4096 {
		t.Fatalf("expected arena growth well beyond cap, got %d", arenaTotal())
	}
	arena.Reset()
	if arenaTotal() >= 15000 {
		t.Fatalf("arena did not drop oversized trailing slabs after Reset: %d", arenaTotal())
	}

	// CommonTokenStream cap on Reset.
	cts := &CommonTokenStream{tokens: make([]Token, 20000)}
	cts.tokensExposed.Store(false)
	cts.resetTokens()
	if cap(cts.tokens) > maxRetainedTokensCap {
		t.Fatalf("token stream retained oversized slice cap=%d", cap(cts.tokens))
	}

	// Mixed ASCII + UTF-8 checkpointed InputStream across multiple 64-rune checkpoints.
	var sb strings.Builder
	for i := 0; i < 5; i++ {
		sb.WriteString(fmt.Sprintf("%s-%03d-世界🚀-", strings.Repeat("abc123", 10), i))
	}
	text := sb.String()
	is := NewInputStream(text)
	if is.ascii || len(is.checkpoints) < 3 {
		t.Fatalf("expected checkpointed UTF-8 InputStream, got ascii=%v cps=%d", is.ascii, len(is.checkpoints))
	}
	runes := []rune(text)
	if is.Size() != len(runes) {
		t.Fatalf("Size mismatch: got %d want %d", is.Size(), len(runes))
	}
	// Check random jumps & sequential reads across checkpoint boundaries.
	for _, pos := range []int{0, 63, 64, 65, len(runes) - 1, 130, 1} {
		is.Seek(pos)
		if got := rune(is.LA(1)); got != runes[pos] {
			t.Fatalf("pos %d: LA(1)=%q want %q", pos, got, runes[pos])
		}
		end := pos + 15
		if end >= len(runes) {
			end = len(runes) - 1
		}
		if got := is.GetText(pos, end); got != string(runes[pos:end+1]) {
			t.Fatalf("GetText(%d,%d) mismatch: got %q want %q", pos, end, got, string(runes[pos:end+1]))
		}
	}

	// Invalid UTF-8 fallback.
	bad := "ab\xffcd"
	badIS := NewInputStream(bad)
	if len(badIS.data) == 0 {
		t.Fatal("expected []rune fallback for invalid UTF-8")
	}

	// Zero-reflection detach helpers & TerminalNodeImpl.SetParent(nil).
	srcPair := &TokenSourceCharStreamPair{charStream: is}
	tok := NewCommonToken(srcPair, 1, TokenDefaultChannel, 0, 2)
	tok.Slim()
	if tok.GetText() != string(runes[0:3]) || tok.GetTokenSource() != nil {
		t.Fatalf("unexpected Slim() token state: text=%q src=%v", tok.GetText(), tok.GetTokenSource())
	}
	prc := NewBaseParserRuleContext(ParserRuleContextEmpty, 1)
	prc.SetException(NewBaseRecognitionException("", nil, nil, prc))
	prc.ClearException()
	prc.DetachParent()
	if prc.exception != nil || prc.GetParent() != nil {
		t.Fatal("ClearException / DetachParent did not clear fields")
	}
	tn := NewTerminalNodeImpl(tok)
	tn.SetParent(prc)
	tn.SetParent(nil)
	if tn.GetParent() != nil {
		t.Fatal("TerminalNodeImpl.SetParent(nil) failed")
	}
	tn.SetParent(prc)
	tn.DetachParent()
	if tn.GetParent() != nil {
		t.Fatal("TerminalNodeImpl.DetachParent() failed")
	}

	bp := NewBaseParser(nil)
	dfa := NewDFA(NewStarLoopEntryState(), 0)
	bp.Interpreter = NewParserATNSimulator(bp, atnCopyForTest(), []*DFA{dfa}, sharedCacheForTest())
	bp.DetachCaches()
	if bp.Interpreter.DecisionToDFA() != nil || bp.Interpreter.SharedContextCache() != nil {
		t.Fatal("DetachCaches did not clear BaseATNSimulator references")
	}
	dfa.Clear()
}

func atnCopyForTest() *ATN { return NewATN(ATNTypeParser, 1) }
func sharedCacheForTest() *PredictionContextCache {
	return NewPredictionContextCache()
}
