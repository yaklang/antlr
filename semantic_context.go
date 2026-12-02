// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"fmt"
	"strconv"
	"strings"
)

// SemanticContext is a tree structure used to record the semantic context in which
//
//	an ATN configuration is valid.  It's either a single predicate,
//	a conjunction p1 && p2, or a sum of products p1 || p2.
//
//	I have scoped the AND, OR, and Predicate subclasses of
//	[SemanticContext] within the scope of this outer ``class''
type SemanticContext interface {
	Equals(other Collectable[SemanticContext]) bool
	Hash() int

	evaluate(parser Recognizer, outerContext RuleContext) bool
	evalPrecedence(parser Recognizer, outerContext RuleContext) SemanticContext

	String() string
}

func SemanticContextandContext(a, b SemanticContext) SemanticContext {
	if a == nil || a == SemanticContextNone {
		return b
	}
	if b == nil || b == SemanticContextNone {
		return a
	}
	if a == b || a.Equals(b) {
		return a
	}
	if pa, ok := a.(*PrecedencePredicate); ok {
		if pb, ok := b.(*PrecedencePredicate); ok {
			if pa.precedence <= pb.precedence {
				return pa
			}
			return pb
		}
	}
	result := NewAND(a, b)
	if len(result.opnds) == 1 {
		return result.opnds[0]
	}

	return result
}

func SemanticContextorContext(a, b SemanticContext) SemanticContext {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if a == SemanticContextNone || b == SemanticContextNone {
		return SemanticContextNone
	}
	if a == b || a.Equals(b) {
		return a
	}
	if pa, ok := a.(*PrecedencePredicate); ok {
		if pb, ok := b.(*PrecedencePredicate); ok {
			if pa.precedence >= pb.precedence {
				return pa
			}
			return pb
		}
	}
	result := NewOR(a, b)
	if len(result.opnds) == 1 {
		return result.opnds[0]
	}

	return result
}

type Predicate struct {
	ruleIndex      int
	predIndex      int
	isCtxDependent bool
}

func NewPredicate(ruleIndex, predIndex int, isCtxDependent bool) *Predicate {
	p := new(Predicate)

	p.ruleIndex = ruleIndex
	p.predIndex = predIndex
	p.isCtxDependent = isCtxDependent // e.g., $i ref in pred
	return p
}

//The default {@link SemanticContext}, which is semantically equivalent to
//a predicate of the form {@code {true}?}.

var SemanticContextNone = NewPredicate(-1, -1, false)

func (p *Predicate) evalPrecedence(_ Recognizer, _ RuleContext) SemanticContext {
	return p
}

func (p *Predicate) evaluate(parser Recognizer, outerContext RuleContext) bool {

	var localctx RuleContext

	if p.isCtxDependent {
		localctx = outerContext
	}

	return parser.Sempred(localctx, p.ruleIndex, p.predIndex)
}

func (p *Predicate) Equals(other Collectable[SemanticContext]) bool {
	if p == other {
		return true
	} else if _, ok := other.(*Predicate); !ok {
		return false
	} else {
		return p.ruleIndex == other.(*Predicate).ruleIndex &&
			p.predIndex == other.(*Predicate).predIndex &&
			p.isCtxDependent == other.(*Predicate).isCtxDependent
	}
}

func (p *Predicate) Hash() int {
	h := murmurInit(0)
	h = murmurUpdate(h, p.ruleIndex)
	h = murmurUpdate(h, p.predIndex)
	if p.isCtxDependent {
		h = murmurUpdate(h, 1)
	} else {
		h = murmurUpdate(h, 0)
	}
	return murmurFinish(h, 3)
}

func (p *Predicate) String() string {
	return "{" + strconv.Itoa(p.ruleIndex) + ":" + strconv.Itoa(p.predIndex) + "}?"
}

type PrecedencePredicate struct {
	precedence int
}

func NewPrecedencePredicate(precedence int) *PrecedencePredicate {

	p := new(PrecedencePredicate)
	p.precedence = precedence

	return p
}

func (p *PrecedencePredicate) evaluate(parser Recognizer, outerContext RuleContext) bool {
	return parser.Precpred(outerContext, p.precedence)
}

func (p *PrecedencePredicate) evalPrecedence(parser Recognizer, outerContext RuleContext) SemanticContext {
	if parser.Precpred(outerContext, p.precedence) {
		return SemanticContextNone
	}

	return nil
}

func (p *PrecedencePredicate) compareTo(other *PrecedencePredicate) int {
	return p.precedence - other.precedence
}

func (p *PrecedencePredicate) Equals(other Collectable[SemanticContext]) bool {

	var op *PrecedencePredicate
	var ok bool
	if op, ok = other.(*PrecedencePredicate); !ok {
		return false
	}

	if p == op {
		return true
	}

	return p.precedence == other.(*PrecedencePredicate).precedence
}

func (p *PrecedencePredicate) Hash() int {
	h := uint32(1)
	h = 31*h + uint32(p.precedence)
	return int(h)
}

func (p *PrecedencePredicate) String() string {
	return "{" + strconv.Itoa(p.precedence) + ">=prec}?"
}

func PrecedencePredicatefilterPrecedencePredicates(set *JStore[SemanticContext, Comparator[SemanticContext]]) []*PrecedencePredicate {
	result := make([]*PrecedencePredicate, 0)

	set.Each(func(v SemanticContext) bool {
		if c2, ok := v.(*PrecedencePredicate); ok {
			result = append(result, c2)
		}
		return true
	})

	return result
}

// A semantic context which is true whenever none of the contained contexts
// is false.`

type AND struct {
	opnds []SemanticContext
}

func semanticContextKind(s SemanticContext) int {
	switch s.(type) {
	case *Predicate:
		return 0
	case *PrecedencePredicate:
		return 1
	case *AND:
		return 2
	case *OR:
		return 3
	default:
		return 4
	}
}

func compareSemanticContexts(a, b SemanticContext) int {
	if a == b {
		return 0
	}
	ka, kb := semanticContextKind(a), semanticContextKind(b)
	if ka != kb {
		if ka < kb {
			return -1
		}
		return 1
	}
	switch va := a.(type) {
	case *Predicate:
		vb := b.(*Predicate)
		if va.ruleIndex != vb.ruleIndex {
			if va.ruleIndex < vb.ruleIndex {
				return -1
			}
			return 1
		}
		if va.predIndex != vb.predIndex {
			if va.predIndex < vb.predIndex {
				return -1
			}
			return 1
		}
		if va.isCtxDependent != vb.isCtxDependent {
			if !va.isCtxDependent {
				return -1
			}
			return 1
		}
		return 0
	case *PrecedencePredicate:
		vb := b.(*PrecedencePredicate)
		if va.precedence < vb.precedence {
			return -1
		}
		if va.precedence > vb.precedence {
			return 1
		}
		return 0
	case *AND:
		return compareSemanticContextSlice(va.opnds, b.(*AND).opnds)
	case *OR:
		return compareSemanticContextSlice(va.opnds, b.(*OR).opnds)
	default:
		ha, hb := a.Hash(), b.Hash()
		if ha < hb {
			return -1
		}
		if ha > hb {
			return 1
		}
		if a.Equals(b) {
			return 0
		}
		sa, sb := a.String(), b.String()
		if sa < sb {
			return -1
		}
		if sa > sb {
			return 1
		}
		return 0
	}
}

func compareSemanticContextSlice(a, b []SemanticContext) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	for i := range a {
		if c := compareSemanticContexts(a[i], b[i]); c != 0 {
			return c
		}
	}
	return 0
}

func combineSemanticOperands(a, b SemanticContext, isAND bool) []SemanticContext {
	var buf [8]SemanticContext
	ops := buf[:0]
	var reduced *PrecedencePredicate

	addOperand := func(op SemanticContext) {
		if op == nil {
			return
		}
		if pp, ok := op.(*PrecedencePredicate); ok {
			if reduced == nil || (isAND && pp.precedence < reduced.precedence) || (!isAND && pp.precedence > reduced.precedence) {
				reduced = pp
			}
			return
		}
		for _, existing := range ops {
			if existing == op || existing.Equals(op) {
				return
			}
		}
		ops = append(ops, op)
	}

	collect := func(s SemanticContext) {
		if isAND {
			if andCtx, ok := s.(*AND); ok {
				for _, op := range andCtx.opnds {
					addOperand(op)
				}
				return
			}
		} else {
			if orCtx, ok := s.(*OR); ok {
				for _, op := range orCtx.opnds {
					addOperand(op)
				}
				return
			}
		}
		addOperand(s)
	}

	collect(a)
	collect(b)
	if reduced != nil {
		ops = append(ops, reduced)
	}

	// Deterministic canonical ordering guarantees hash/equals commutativity.
	for i := 1; i < len(ops); i++ {
		cur := ops[i]
		j := i - 1
		for j >= 0 && compareSemanticContexts(cur, ops[j]) < 0 {
			ops[j+1] = ops[j]
			j--
		}
		ops[j+1] = cur
	}

	out := make([]SemanticContext, len(ops))
	copy(out, ops)
	return out
}

func NewAND(a, b SemanticContext) *AND {
	return &AND{
		opnds: combineSemanticOperands(a, b, true),
	}
}

func (a *AND) Equals(other Collectable[SemanticContext]) bool {
	if a == other {
		return true
	}
	otherAND, ok := other.(*AND)
	if !ok || otherAND == nil || len(a.opnds) != len(otherAND.opnds) {
		return false
	}
	for i, v := range otherAND.opnds {
		if !a.opnds[i].Equals(v) {
			return false
		}
	}
	return true
}

// {@inheritDoc}
//
// <p>
// The evaluation of predicates by a context is short-circuiting, but
// unordered.</p>
func (a *AND) evaluate(parser Recognizer, outerContext RuleContext) bool {
	for i := 0; i < len(a.opnds); i++ {
		if !a.opnds[i].evaluate(parser, outerContext) {
			return false
		}
	}
	return true
}

func (a *AND) evalPrecedence(parser Recognizer, outerContext RuleContext) SemanticContext {
	differs := false
	operands := make([]SemanticContext, 0)

	for i := 0; i < len(a.opnds); i++ {
		context := a.opnds[i]
		evaluated := context.evalPrecedence(parser, outerContext)
		differs = differs || (evaluated != context)
		if evaluated == nil {
			// The AND context is false if any element is false
			return nil
		} else if evaluated != SemanticContextNone {
			// Reduce the result by Skipping true elements
			operands = append(operands, evaluated)
		}
	}
	if !differs {
		return a
	}

	if len(operands) == 0 {
		// all elements were true, so the AND context is true
		return SemanticContextNone
	}

	var result SemanticContext

	for _, o := range operands {
		if result == nil {
			result = o
		} else {
			result = SemanticContextandContext(result, o)
		}
	}

	return result
}

func (a *AND) Hash() int {
	h := murmurInit(37) // Init with a value different from OR
	for _, op := range a.opnds {
		h = murmurUpdate(h, op.Hash())
	}
	return murmurFinish(h, len(a.opnds))
}

func (o *OR) Hash() int {
	h := murmurInit(41) // Init with o value different from AND
	for _, op := range o.opnds {
		h = murmurUpdate(h, op.Hash())
	}
	return murmurFinish(h, len(o.opnds))
}

func joinSemanticStrings(opnds []SemanticContext, sep string) string {
	switch len(opnds) {
	case 0:
		return ""
	case 1:
		return fmt.Sprint(opnds[0])
	default:
		var sb strings.Builder
		sb.WriteString(fmt.Sprint(opnds[0]))
		for _, o := range opnds[1:] {
			sb.WriteString(sep)
			sb.WriteString(fmt.Sprint(o))
		}
		return sb.String()
	}
}

func (a *AND) String() string {
	return joinSemanticStrings(a.opnds, "&& ")
}

//
// A semantic context which is true whenever at least one of the contained
// contexts is true.
//

type OR struct {
	opnds []SemanticContext
}

func NewOR(a, b SemanticContext) *OR {
	return &OR{
		opnds: combineSemanticOperands(a, b, false),
	}
}

func (o *OR) Equals(other Collectable[SemanticContext]) bool {
	if o == other {
		return true
	}
	otherOR, ok := other.(*OR)
	if !ok || otherOR == nil || len(o.opnds) != len(otherOR.opnds) {
		return false
	}
	for i, v := range otherOR.opnds {
		if !o.opnds[i].Equals(v) {
			return false
		}
	}
	return true
}

// <p>
// The evaluation of predicates by o context is short-circuiting, but
// unordered.</p>
func (o *OR) evaluate(parser Recognizer, outerContext RuleContext) bool {
	for i := 0; i < len(o.opnds); i++ {
		if o.opnds[i].evaluate(parser, outerContext) {
			return true
		}
	}
	return false
}

func (o *OR) evalPrecedence(parser Recognizer, outerContext RuleContext) SemanticContext {
	differs := false
	operands := make([]SemanticContext, 0)
	for i := 0; i < len(o.opnds); i++ {
		context := o.opnds[i]
		evaluated := context.evalPrecedence(parser, outerContext)
		differs = differs || (evaluated != context)
		if evaluated == SemanticContextNone {
			// The OR context is true if any element is true
			return SemanticContextNone
		} else if evaluated != nil {
			// Reduce the result by Skipping false elements
			operands = append(operands, evaluated)
		}
	}
	if !differs {
		return o
	}
	if len(operands) == 0 {
		// all elements were false, so the OR context is false
		return nil
	}
	var result SemanticContext

	for _, o := range operands {
		if result == nil {
			result = o
		} else {
			result = SemanticContextorContext(result, o)
		}
	}

	return result
}

func (o *OR) String() string {
	return joinSemanticStrings(o.opnds, "|| ")
}
