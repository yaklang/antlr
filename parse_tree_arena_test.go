package antlr

import (
	"strings"
	"testing"
)

type arenaTestContext struct {
	*BaseParserRuleContext
	attached, removed, terminals int
}

func (c *arenaTestContext) AddChild(child RuleContext) RuleContext {
	c.attached++
	return c.BaseParserRuleContext.AddChild(child)
}

func (c *arenaTestContext) RemoveLastChild() {
	c.removed++
	c.BaseParserRuleContext.RemoveLastChild()
}

func (c *arenaTestContext) AddTokenNode(token Token) *TerminalNodeImpl {
	c.terminals++
	return c.BaseParserRuleContext.AddTokenNode(token)
}

func TestParserTreeArenaPreservesOverridesAndDetaches(t *testing.T) {
	stream := NewCommonTokenStream(&sliceStubLexer{BaseLexer: NewBaseLexer(NewASCIIInputStream("abcde"))}, TokenDefaultChannel)
	p := NewBaseParser(stream)
	p.SetErrorHandler(NewBailErrorStrategy())
	root := &arenaTestContext{BaseParserRuleContext: NewBaseParserRuleContext(nil, -1)}
	initial := NewBaseParserRuleContext(root, 0)
	alt := NewBaseParserRuleContext(root, 0)
	p.EnterRule(root, 0, 0)
	p.EnterRule(initial, 1, 0)
	p.EnterOuterAlt(alt, 1)
	if got := p.SyncLA1(); got != 1 {
		t.Fatalf("first lookahead is %d", got)
	}
	p.MatchFast(1)
	p.ExitRule()
	priorChildren := root.GetChildren()
	for want := 2; want <= 5; want++ {
		if got := p.ConsumeFast().GetTokenType(); got != want {
			t.Fatalf("got token type %d, want %d", got, want)
		}
	}
	if root.attached != 2 || root.removed != 1 || root.terminals != 4 || len(priorChildren) != 1 || priorChildren[0] != alt {
		t.Fatal("tree attachments or custom context calls changed")
	}
	if alt.treeArena != nil || root.treeArena != nil || p.treeArena.terminals == nil {
		t.Fatal("arena ownership escaped a context mutation")
	}
	if len(p.treeArena.terminals) != 32-5 {
		t.Fatal("tiny input used an oversized terminal slab")
	}
	p.SetError(NewBaseRecognitionException("test", p, stream, root))
	p.DetachParseState()
	if p.GetTokenStream() != nil || p.GetParserRuleContext() != nil || p.HasError() || p.treeArena.terminals != nil || p.treeArena.children != nil {
		t.Fatal("parser retained detached state")
	}
	if root.GetText() != "aaaaa" || alt.GetText() != "a" {
		t.Fatal("detaching the parser changed a live tree")
	}
}

type arenaTestStrategy struct {
	*DefaultErrorStrategy
	syncs int
}

func (s *arenaTestStrategy) ReportMatch(p Parser) { p.GetTokenStream().Consume() }

func (s *arenaTestStrategy) Sync(p Parser) {
	s.syncs++
	p.SetError(NewParseCancellationException())
}

func TestParserFastEntrypointsPreserveCustomStrategy(t *testing.T) {
	stream := NewCommonTokenStream(&sliceStubLexer{BaseLexer: NewBaseLexer(NewASCIIInputStream("abcde"))}, TokenDefaultChannel)
	p := NewBaseParser(stream)
	strategy := &arenaTestStrategy{DefaultErrorStrategy: NewDefaultErrorStrategy()}
	p.SetErrorHandler(strategy)
	ctx := NewBaseParserRuleContext(nil, -1)
	p.EnterRule(ctx, 0, 0)
	if p.MatchFast(1).GetTokenType() != 1 || stream.LA(1) != 3 || ctx.GetToken(2, 0) == nil {
		t.Fatal("MatchFast bypassed the custom consuming ReportMatch")
	}
	if p.SyncLA1() != TokenInvalidType || !p.HasError() || strategy.syncs != 1 {
		t.Fatal("SyncLA1 did not return the custom synchronization error")
	}
}

func TestScalarTokenStreamPreservesWritableViews(t *testing.T) {
	newLexer := func() *sliceStubLexer {
		return &sliceStubLexer{BaseLexer: NewBaseLexer(NewASCIIInputStream(strings.Repeat("x", 500)))}
	}
	stream := NewCommonTokenStream(newLexer(), TokenDefaultChannel)
	stream.Fill()
	if cap(stream.tokens) != 100 || cap(stream.tokenTypes) != 100 || stream.LA(2) != 2 {
		t.Fatal("token and scalar capacities should follow the input estimate")
	}
	borrowed := stream.BorrowTokens()
	borrowed[1] = NewCommonToken(&TokenSourceCharStreamPair{}, 19, TokenHiddenChannel, 0, 0)
	if stream.LA(2) != 3 {
		t.Fatal("scalar lookahead ignored a replaced off-channel token")
	}
	view := stream.GetAllTokens()
	view[0] = NewCommonToken(&TokenSourceCharStreamPair{}, 23, TokenDefaultChannel, 0, 0)
	if stream.LA(1) != 23 {
		t.Fatal("scalar lookahead ignored a replaced current token")
	}
	stream.SetTokenSource(newLexer())
	if stream.LA(1) != 1 || view[0].GetTokenType() != 23 || view[1].GetTokenType() != 19 {
		t.Fatal("changing source modified the retained view or retained a stale scalar")
	}
}

func TestArenaTokenFactoryProportionalFirstSlab(t *testing.T) {
	factory := NewArenaTokenFactory(0)
	source := &TokenSourceCharStreamPair{charStream: NewASCIIInputStream("tiny")}
	for i := 0; i < 33; i++ {
		factory.Create(source, 1, "", TokenDefaultChannel, -1, -1, 1, 0)
	}
	if len(factory.slabs) != 2 || len(factory.slabs[0]) != 32 || len(factory.slabs[1]) != 64 {
		t.Fatal("small input did not start with a small slab")
	}
}
