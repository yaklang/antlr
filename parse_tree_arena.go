package antlr

// parseTreeArena owns only the current slabs. Published nodes and child lists
// keep their slabs alive independently of the parser and of later parses.
type parseTreeArena struct {
	terminals []TerminalNodeImpl
	children  []Tree
	termCap   int
	childCap  int
}

func (a *parseTreeArena) terminal(parent *BaseParserRuleContext, token Token) *TerminalNodeImpl {
	if len(a.terminals) == 0 {
		a.terminals = make([]TerminalNodeImpl, a.termCap)
		a.termCap = min(a.termCap*2, 128)
	}
	node := &a.terminals[0]
	a.terminals = a.terminals[1:]
	*node = TerminalNodeImpl{parentCtx: parent, symbol: token}
	return node
}

func (a *parseTreeArena) growChildren(children []Tree, capacity int) []Tree {
	if len(a.children) < capacity {
		a.children = make([]Tree, a.childCap)
		a.childCap = min(a.childCap*2, 256)
	}
	out := a.children[:len(children):capacity]
	a.children = a.children[capacity:]
	copy(out, children)
	return out
}

func (p *BaseParser) prepareTreeArena() *parseTreeArena {
	a := &p.treeArena
	if a.termCap == 0 {
		estimate := 0
		if input, ok := p.input.(*CommonTokenStream); ok {
			estimate = max(len(input.tokens), input.estimatedTokens)
		}
		a.termCap = min(max(estimate, 32), 64)
		a.childCap = min(max(min(estimate, 64)*2, 64), 128)
	}
	return a
}

// Scope the arena to the dispatched call so generated contexts can use their
// embedded base implementation and custom overrides still receive the call.
func (p *BaseParser) addTreeChild(parent ParserRuleContext, child RuleContext) {
	if ctx, ok := parent.(interface{ baseTreeContext() *BaseParserRuleContext }); ok {
		if base := ctx.baseTreeContext(); base != nil {
			previous := base.treeArena
			base.treeArena = p.prepareTreeArena()
			defer func() { base.treeArena = previous }()
		}
	}
	parent.AddChild(child)
}

func (p *BaseParser) addTreeToken(ctx ParserRuleContext, token Token) *TerminalNodeImpl {
	if ctx, ok := ctx.(interface{ baseTreeContext() *BaseParserRuleContext }); ok {
		if base := ctx.baseTreeContext(); base != nil {
			previous := base.treeArena
			base.treeArena = p.prepareTreeArena()
			defer func() { base.treeArena = previous }()
		}
	}
	return ctx.AddTokenNode(token)
}
