package antlr

import (
	"encoding/binary"
	"math"
)

const (
	seedPredicate = iota + 1
	seedPrecedence
	seedAnd
	seedOr
)

// None has wire ID zero. The remaining entries form a DAG in dependency order.
type seedSemantic struct {
	kind          byte
	first, second int
	dependent     bool
	operands      []uint16
}

type seedSemanticIndex struct {
	ids      map[int][]uint16
	values   []SemanticContext
	nodes    []seedSemantic
	overflow bool
}

func (s *seedSemanticIndex) add(value SemanticContext) uint16 {
	if value == SemanticContextNone || s.overflow {
		return 0
	}
	hash := value.Hash()
	for _, id := range s.ids[hash] {
		if value.Equals(s.values[id-1]) {
			return id
		}
	}
	var node seedSemantic
	var operands []SemanticContext
	switch v := value.(type) {
	case *Predicate:
		node = seedSemantic{kind: seedPredicate, first: v.ruleIndex, second: v.predIndex, dependent: v.isCtxDependent}
	case *PrecedencePredicate:
		node = seedSemantic{kind: seedPrecedence, first: v.precedence}
	case *AND:
		node.kind, operands = seedAnd, v.opnds
	case *OR:
		node.kind, operands = seedOr, v.opnds
	}
	if len(operands) != 0 {
		node.operands = make([]uint16, len(operands))
		for i, operand := range operands {
			node.operands[i] = s.add(operand)
		}
	}
	if len(s.nodes) >= maxSimSemantics {
		s.overflow = true
		return 0
	}
	s.nodes = append(s.nodes, node)
	s.values = append(s.values, value)
	id := uint16(len(s.nodes))
	s.ids[hash] = append(s.ids[hash], id)
	return id
}

func writeSeedSemantics(data []byte, nodes []seedSemantic) []byte {
	data = binary.AppendUvarint(data, uint64(len(nodes)))
	for _, node := range nodes {
		data = append(data, node.kind)
		switch node.kind {
		case seedPredicate:
			data = binary.AppendUvarint(data, uint64(node.first))
			data = binary.AppendUvarint(data, uint64(node.second))
			if node.dependent {
				data = append(data, 1)
			} else {
				data = append(data, 0)
			}
		case seedPrecedence:
			data = binary.AppendUvarint(data, uint64(node.first))
		case seedAnd, seedOr:
			data = binary.AppendUvarint(data, uint64(len(node.operands)))
			for _, operand := range node.operands {
				data = binary.AppendUvarint(data, uint64(operand))
			}
		}
	}
	return data
}

func (r *seedDecoder) semantics() []SemanticContext {
	count := r.unsigned(uint64(min(len(r.data)/2, maxSimSemantics)))
	values := make([]SemanticContext, count+1)
	values[0] = SemanticContextNone
	// Bound the expanded size of a node before the runtime walks its operands
	// recursively for hashing, equality or evaluation.
	sizes := make([]int, len(values))
	sizes[0] = 1
	for i := 1; i <= count && r.err == nil; i++ {
		sizes[i] = 1
		switch kind := r.unsigned(seedOr); kind {
		case seedPredicate:
			rule, pred := r.unsigned(math.MaxInt32), r.unsigned(math.MaxInt32)
			values[i] = NewPredicate(rule, pred, r.unsigned(1) != 0)
		case seedPrecedence:
			values[i] = NewPrecedencePredicate(r.unsigned(math.MaxInt32))
		case seedAnd, seedOr:
			n := r.unsigned(uint64(len(r.data)))
			operands := make([]SemanticContext, n)
			for j := range operands {
				id := r.unsigned(uint64(i - 1))
				operands[j] = values[id]
				sizes[i] += sizes[id]
				if r.err != nil || sizes[i] > maxSimSemantics || (j > 0 && compareSemanticContexts(operands[j-1], operands[j]) >= 0) {
					r.err = errMalformedSeedDFA
					return nil
				}
			}
			if n < 2 {
				r.err = errMalformedSeedDFA
				return nil
			}
			if kind == seedAnd {
				values[i] = &AND{opnds: operands}
			} else {
				values[i] = &OR{opnds: operands}
			}
		default:
			r.err = errMalformedSeedDFA
		}
	}
	return values
}

func (s *simSemantics) internSeed(values []SemanticContext) ([]uint16, bool) {
	ids := make([]uint16, len(values))
	s.mu.Lock()
	defer s.mu.Unlock()
	if int(s.entries.length)+len(values)-1 > maxSimSemantics {
		missing := 0
		for _, value := range values[1:] {
			if s.lookup(value, value.Hash()) == 0 {
				missing++
			}
		}
		if int(s.entries.length)+missing > maxSimSemantics {
			return nil, false
		}
	}
	for i, value := range values[1:] {
		ids[i+1] = s.internLocked(value, value.Hash())
	}
	return ids, true
}
