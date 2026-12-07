// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"slices"
	"strconv"
	"strings"
)

type ParserRuleContext interface {
	RuleContext

	SetException(RecognitionException)

	AddTokenNode(token Token) *TerminalNodeImpl
	AddErrorNode(badToken Token) *ErrorNodeImpl

	EnterRule(listener ParseTreeListener)
	ExitRule(listener ParseTreeListener)

	SetStart(Token)
	GetStart() Token

	SetStop(Token)
	GetStop() Token

	AddChild(child RuleContext) RuleContext
	RemoveLastChild()
}

type BaseParserRuleContext struct {
	parentCtx     RuleContext
	invokingState int
	RuleIndex     int

	start, stop Token
	exception   RecognitionException
	children    []Tree
	treeArena   *parseTreeArena // set only while BaseParser dispatches a tree mutation
}

func NewBaseParserRuleContext(parent ParserRuleContext, invokingStateNumber int) *BaseParserRuleContext {
	prc := new(BaseParserRuleContext)
	InitBaseParserRuleContext(prc, parent, invokingStateNumber)
	return prc
}

func InitBaseParserRuleContext(prc *BaseParserRuleContext, parent ParserRuleContext, invokingStateNumber int) {
	// What context invoked b rule?
	prc.parentCtx = parent

	// What state invoked the rule associated with b context?
	// The "return address" is the followState of invokingState
	// If parent is nil, b should be -1.
	if parent == nil {
		prc.invokingState = -1
	} else {
		prc.invokingState = invokingStateNumber
	}

	prc.RuleIndex = -1
	// * If we are debugging or building a parse tree for a Visitor,
	// we need to track all of the tokens and rule invocations associated
	// with prc rule's context. This is empty for parsing w/o tree constr.
	// operation because we don't the need to track the details about
	// how we parse prc rule.
	// /
	prc.children = nil
	prc.treeArena = nil
	prc.start = nil
	prc.stop = nil
	// The exception that forced prc rule to return. If the rule successfully
	// completed, prc is {@code nil}.
	prc.exception = nil
}

//go:noinline
func (prc *BaseParserRuleContext) SetException(e RecognitionException) {
	prc.exception = e
}

func (prc *BaseParserRuleContext) ClearException() {
	prc.exception = nil
}

func (prc *BaseParserRuleContext) DetachParent() {
	prc.parentCtx = nil
}

// DetachParseState releases the parent and exception and slims the boundary
// tokens. It applies to this node; callers can walk the tree to slim children.
func (prc *BaseParserRuleContext) DetachParseState() {
	prc.parentCtx = nil
	prc.exception = nil
	slimParseTreeToken(prc.start)
	slimParseTreeToken(prc.stop)
}

// Slim releases this node's parse state while preserving its tree contents.
func (prc *BaseParserRuleContext) Slim() {
	prc.DetachParseState()
}

func (prc *BaseParserRuleContext) GetChildren() []Tree {
	return prc.children
}

//go:noinline
func (prc *BaseParserRuleContext) CopyFrom(ctx *BaseParserRuleContext) {
	// from RuleContext
	prc.parentCtx = ctx.parentCtx
	prc.invokingState = ctx.invokingState
	prc.children = nil
	prc.start = ctx.start
	prc.stop = ctx.stop
}

// ResetForAlternative completes the value copy of a rule's base context into
// a labeled alternative, preserving the same fields as CopyFrom.
func (prc *BaseParserRuleContext) ResetForAlternative(ruleIndex int) {
	prc.RuleIndex = ruleIndex
	prc.children = nil
	prc.exception = nil
	prc.treeArena = nil
}

//go:noinline
func (prc *BaseParserRuleContext) GetText() string {
	switch len(prc.children) {
	case 0:
		return ""
	case 1:
		return prc.children[0].(ParseTree).GetText()
	case 2:
		return prc.children[0].(ParseTree).GetText() + prc.children[1].(ParseTree).GetText()
	}

	var text strings.Builder
	for _, child := range prc.children {
		text.WriteString(child.(ParseTree).GetText())
	}
	return text.String()
}

// EnterRule is called when any rule is entered.
func (prc *BaseParserRuleContext) EnterRule(_ ParseTreeListener) {
}

// ExitRule is called when any rule is exited.
func (prc *BaseParserRuleContext) ExitRule(_ ParseTreeListener) {
}

func (prc *BaseParserRuleContext) appendChild(child Tree) {
	if child == nil {
		panic("Child may not be null")
	}
	if len(prc.children) == cap(prc.children) {
		if prc.treeArena != nil && len(prc.children) <= 1 {
			capacity := 1
			if len(prc.children) == 1 {
				capacity = 4
			}
			prc.children = prc.treeArena.growChildren(prc.children, capacity)
		} else if len(prc.children) == 1 {
			// Keep unary rules small and reserve room once a sibling arrives.
			prc.children = slices.Grow(prc.children, 3)
		}
	}
	prc.children = append(prc.children, child)
}

func (prc *BaseParserRuleContext) baseTreeContext() *BaseParserRuleContext { return prc }

//go:noinline
func (prc *BaseParserRuleContext) AddChild(child RuleContext) RuleContext {
	prc.appendChild(child)
	return child
}

// RemoveLastChild is used by [EnterOuterAlt] to toss out a [RuleContext] previously added as
// we entered a rule. If we have a label, we will need to remove
// the generic ruleContext object.
func (prc *BaseParserRuleContext) RemoveLastChild() {
	if prc.children != nil && len(prc.children) > 0 {
		prc.children = prc.children[0 : len(prc.children)-1]
	}
}

//go:noinline
func (prc *BaseParserRuleContext) AddTokenNode(token Token) *TerminalNodeImpl {
	if prc.treeArena != nil {
		node := prc.treeArena.terminal(prc, token)
		prc.appendChild(node)
		return node
	}
	node := NewTerminalNodeImpl(token)
	prc.appendChild(node)
	node.parentCtx = prc
	return node

}

//go:noinline
func (prc *BaseParserRuleContext) AddErrorNode(badToken Token) *ErrorNodeImpl {
	node := NewErrorNodeImpl(badToken)
	prc.appendChild(node)
	node.parentCtx = prc
	return node
}

//go:noinline
func (prc *BaseParserRuleContext) GetChild(i int) Tree {
	if prc.children != nil && len(prc.children) >= i {
		return prc.children[i]
	}

	return nil
}

//go:noinline
func (prc *BaseParserRuleContext) ToStringTree(ruleNames []string, recog Recognizer) string {
	return TreesStringTree(prc, ruleNames, recog)
}

func (prc *BaseParserRuleContext) GetRuleContext() RuleContext {
	return prc
}

func (prc *BaseParserRuleContext) Accept(visitor ParseTreeVisitor) interface{} {
	return visitor.VisitChildren(prc)
}

func (prc *BaseParserRuleContext) SetStart(t Token) {
	prc.start = t
}

func (prc *BaseParserRuleContext) GetStart() Token {
	return prc.start
}

func (prc *BaseParserRuleContext) SetStop(t Token) {
	prc.stop = t
}

func (prc *BaseParserRuleContext) GetStop() Token {
	return prc.stop
}

//go:noinline
func (prc *BaseParserRuleContext) GetToken(ttype int, i int) TerminalNode {

	for j := 0; j < len(prc.children); j++ {
		child := prc.children[j]
		if c2, ok := child.(TerminalNode); ok {
			if c2.GetSymbol().GetTokenType() == ttype {
				if i == 0 {
					return c2
				}

				i--
			}
		}
	}
	return nil
}

//go:noinline
func (prc *BaseParserRuleContext) GetTokens(ttype int) []TerminalNode {
	if prc.children == nil {
		return make([]TerminalNode, 0)
	}

	tokens := make([]TerminalNode, 0)

	for j := 0; j < len(prc.children); j++ {
		child := prc.children[j]
		if tchild, ok := child.(TerminalNode); ok {
			if tchild.GetSymbol().GetTokenType() == ttype {
				tokens = append(tokens, tchild)
			}
		}
	}

	return tokens
}

func (prc *BaseParserRuleContext) GetPayload() interface{} {
	return prc
}

func (prc *BaseParserRuleContext) GetChildCount() int {
	if prc.children == nil {
		return 0
	}

	return len(prc.children)
}

//go:noinline
func (prc *BaseParserRuleContext) GetSourceInterval() Interval {
	if prc.start == nil || prc.stop == nil {
		return TreeInvalidInterval
	}

	return NewInterval(prc.start.GetTokenIndex(), prc.stop.GetTokenIndex())
}

//need to manage circular dependencies, so export now

// Print out a whole tree, not just a node, in LISP format
// (root child1 .. childN). Print just a node if b is a leaf.
//

//go:noinline
func (prc *BaseParserRuleContext) String(ruleNames []string, stop RuleContext) string {

	var p ParserRuleContext = prc
	s := "["
	for p != nil && p != stop {
		if ruleNames == nil {
			if !p.IsEmpty() {
				s += strconv.Itoa(p.GetInvokingState())
			}
		} else {
			ri := p.GetRuleIndex()
			var ruleName string
			if ri >= 0 && ri < len(ruleNames) {
				ruleName = ruleNames[ri]
			} else {
				ruleName = strconv.Itoa(ri)
			}
			s += ruleName
		}
		if p.GetParent() != nil && (ruleNames != nil || !p.GetParent().(ParserRuleContext).IsEmpty()) {
			s += " "
		}
		pi := p.GetParent()
		if pi != nil {
			p = pi.(ParserRuleContext)
		} else {
			p = nil
		}
	}
	s += "]"
	return s
}

func (prc *BaseParserRuleContext) SetParent(v Tree) {
	if v == nil {
		prc.parentCtx = nil
	} else {
		prc.parentCtx = v.(RuleContext)
	}
}

func (prc *BaseParserRuleContext) GetInvokingState() int {
	return prc.invokingState
}

func (prc *BaseParserRuleContext) SetInvokingState(t int) {
	prc.invokingState = t
}

func (prc *BaseParserRuleContext) GetRuleIndex() int {
	return prc.RuleIndex
}

func (prc *BaseParserRuleContext) GetAltNumber() int {
	return ATNInvalidAltNumber
}

func (prc *BaseParserRuleContext) SetAltNumber(_ int) {}

// IsEmpty returns true if the context of b is empty.
//
// A context is empty if there is no invoking state, meaning nobody calls
// current context.
func (prc *BaseParserRuleContext) IsEmpty() bool {
	return prc.invokingState == -1
}

// GetParent returns the combined text of all child nodes. This method only considers
// tokens which have been added to the parse tree.
//
// Since tokens on hidden channels (e.g. whitespace or comments) are not
// added to the parse trees, they will not appear in the output of this
// method.
func (prc *BaseParserRuleContext) GetParent() Tree {
	return prc.parentCtx
}

var ParserRuleContextEmpty = NewBaseParserRuleContext(nil, -1)

type InterpreterRuleContext interface {
	ParserRuleContext
}

type BaseInterpreterRuleContext struct {
	*BaseParserRuleContext
}

//goland:noinspection GoUnusedExportedFunction
func NewBaseInterpreterRuleContext(parent BaseInterpreterRuleContext, invokingStateNumber, ruleIndex int) *BaseInterpreterRuleContext {

	prc := new(BaseInterpreterRuleContext)

	prc.BaseParserRuleContext = NewBaseParserRuleContext(parent, invokingStateNumber)

	prc.RuleIndex = ruleIndex

	return prc
}
