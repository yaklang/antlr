package antlr

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math"
)

// Version 1 stores a little-endian ATN fingerprint and a payload checksum.
// The payload is a topologically ordered context DAG followed by decisions in
// table order. Parallel columns use signed deltas encoded as ZigZag LEB128.
const (
	seedMagic      = "YADF"
	seedVersion    = 1
	seedHeaderSize = len(seedMagic) + 1 + sha256.Size + 4
)

func seedATNFingerprint(serializedATN []int32) [sha256.Size]byte {
	digest := sha256.New()
	var block [1024]byte
	for len(serializedATN) > 0 {
		n := min(len(serializedATN), len(block)/4)
		for i, word := range serializedATN[:n] {
			binary.LittleEndian.PutUint32(block[i*4:], uint32(word))
		}
		digest.Write(block[:n*4])
		serializedATN = serializedATN[n:]
	}
	var hash [sha256.Size]byte
	digest.Sum(hash[:0])
	return hash
}

func encodeSeedDFA(atn []int32, contexts []seedContext, decisions []seedDFA) []byte {
	data := append([]byte(seedMagic), seedVersion)
	hash := seedATNFingerprint(atn)
	data = append(data, hash[:]...)
	data = binary.LittleEndian.AppendUint32(data, 0)
	data = binary.AppendUvarint(data, uint64(len(contexts)))
	for _, node := range contexts {
		arity := len(node.parents)
		if !node.array {
			arity = -1
		}
		data = binary.AppendVarint(data, int64(arity))
	}
	var previous int64
	for _, node := range contexts {
		for _, parent := range node.parents {
			value := int64(int32(parent))
			data = binary.AppendVarint(data, value-previous)
			previous = value
		}
	}
	previous = 0
	for _, node := range contexts {
		for _, state := range node.states {
			data = binary.AppendVarint(data, int64(state)-previous)
			previous = int64(state)
		}
	}
	data = binary.AppendUvarint(data, uint64(len(decisions)))
	lastDecision := 0
	for _, decision := range decisions {
		data = binary.AppendUvarint(data, uint64(decision.index-lastDecision))
		lastDecision = decision.index
		data = binary.AppendUvarint(data, uint64(decision.atnState))
		var precedence byte
		if decision.precedence {
			precedence = 1
		}
		data = append(data, precedence)
		data = binary.AppendUvarint(data, uint64(len(decision.states)))
		data = binary.AppendUvarint(data, uint64(len(decision.starts)))
		data = writeSeedEdges(data, decision.starts)
		data = writeSeedColumn(data, decision.states, func(s seedState) int64 { return int64(s.flags) })
		data = writeSeedColumn(data, decision.states, func(s seedState) int64 { return int64(s.prediction) })
		data = writeSeedColumn(data, decision.states, func(s seedState) int64 { return int64(s.configCount) })
		data = writeSeedColumn(data, decision.states, func(s seedState) int64 { return int64(s.edgeCount) })
		for _, state := range decision.states {
			if state.flags&(seedAccept|seedConflict) == seedAccept {
				data = binary.AppendUvarint(data, uint64(state.altCount))
				data = binary.AppendVarint(data, int64(state.leafHash))
			}
		}
		data = writeSeedColumn(data, decision.configs, func(c simConfig) int64 { return int64(c.state) })
		data = writeSeedColumn(data, decision.configs, func(c simConfig) int64 { return int64(c.alt) })
		data = writeSeedColumn(data, decision.configs, func(c simConfig) int64 { return int64(int32(c.ctxID)) })
		data = writeSeedColumn(data, decision.configs, func(c simConfig) int64 { return int64(c.outer) })
		data = writeSeedEdges(data, decision.edges)
	}
	binary.LittleEndian.PutUint32(data[seedHeaderSize-4:], crc32.ChecksumIEEE(data[seedHeaderSize:]))
	return data
}

func writeSeedColumn[T any](data []byte, column []T, value func(T) int64) []byte {
	var previous int64
	for _, item := range column {
		next := value(item)
		data = binary.AppendVarint(data, next-previous)
		previous = next
	}
	return data
}

func writeSeedEdges(data []byte, edges []seedEdge) []byte {
	data = writeSeedColumn(data, edges, func(e seedEdge) int64 { return int64(e.index) })
	return writeSeedColumn(data, edges, func(e seedEdge) int64 { return int64(e.target) })
}

var errMalformedSeedDFA = errors.New("seed DFA: malformed payload")

type seedDecoder struct {
	data []byte
	err  error
}

func (r *seedDecoder) unsigned(maximum uint64) int {
	if r.err != nil {
		return 0
	}
	value, n := binary.Uvarint(r.data)
	if n <= 0 || value > maximum {
		r.err = errMalformedSeedDFA
		return 0
	}
	r.data = r.data[n:]
	return int(value)
}

func (r *seedDecoder) delta(previous, minimum, maximum int64) int64 {
	if r.err != nil {
		return 0
	}
	delta, n := binary.Varint(r.data)
	if n <= 0 || delta < minimum-previous || delta > maximum-previous {
		r.err = errMalformedSeedDFA
		return 0
	}
	r.data = r.data[n:]
	return previous + delta
}

func readSeedColumn[T any](r *seedDecoder, column []T, minimum, maximum int64, set func(*T, int64)) {
	var previous int64
	for i := range column {
		previous = r.delta(previous, minimum, maximum)
		set(&column[i], previous)
	}
}

func decodeSeedDFA(atn []int32, data []byte, decisions int) ([]seedContext, []seedDFA, error) {
	if len(data) == 0 {
		return nil, nil, nil
	}
	if len(data) < seedHeaderSize || string(data[:len(seedMagic)]) != seedMagic {
		return nil, nil, errors.New("seed DFA: invalid header")
	}
	hash := seedATNFingerprint(atn)
	if !bytes.Equal(data[len(seedMagic)+1:seedHeaderSize-4], hash[:]) {
		return nil, nil, nil
	}
	if data[len(seedMagic)] != seedVersion {
		return nil, nil, errors.New("seed DFA: unsupported format version")
	}
	payload := data[seedHeaderSize:]
	if binary.LittleEndian.Uint32(data[seedHeaderSize-4:]) != crc32.ChecksumIEEE(payload) {
		return nil, nil, errors.New("seed DFA: payload checksum mismatch")
	}
	r := seedDecoder{data: payload}
	contexts := r.contexts()
	count := r.unsigned(uint64(min(decisions, len(r.data))))
	out := make([]seedDFA, 0, count)
	index := 0
	for i := 0; i < count && r.err == nil; i++ {
		delta := r.unsigned(uint64(decisions - 1 - index))
		if i > 0 && delta == 0 {
			return nil, nil, errMalformedSeedDFA
		}
		index += delta
		out = append(out, r.decision(index, len(contexts)))
	}
	if r.err != nil || len(r.data) != 0 {
		return nil, nil, errMalformedSeedDFA
	}
	return contexts, out, nil
}

func (r *seedDecoder) contexts() []seedContext {
	count := r.unsigned(uint64(len(r.data) / 3))
	arities := make([]int, count)
	var entries int64
	for i := range arities {
		arity := r.delta(0, -1, int64(len(r.data)/2))
		if arity == 0 {
			r.err = errMalformedSeedDFA
			return nil
		}
		arities[i] = int(arity)
		entries += int64(max(int(arity), 1))
		if entries > int64(len(r.data)/2) {
			r.err = errMalformedSeedDFA
			return nil
		}
	}
	parents := make([]pcID, int(entries))
	states := make([]int32, int(entries))
	readSeedColumn(r, parents, -1, int64(count), func(p *pcID, v int64) { *p = pcID(v) })
	readSeedColumn(r, states, 0, math.MaxInt32, func(s *int32, v int64) { *s = int32(v) })
	contexts := make([]seedContext, count)
	for i, arity := range arities {
		n := max(1, arity)
		for j, parent := range parents[:n] {
			if (parent != pcNilID && parent > pcID(i)) || (j > 0 && states[j-1] >= states[j]) {
				r.err = errMalformedSeedDFA
				return nil
			}
		}
		contexts[i] = seedContext{array: arity > 0, parents: parents[:n:n], states: states[:n:n]}
		parents, states = parents[n:], states[n:]
	}
	return contexts
}

func (r *seedDecoder) decision(index, contexts int) seedDFA {
	out := seedDFA{index: index, atnState: r.unsigned(math.MaxInt32), precedence: r.unsigned(1) != 0}
	count := r.unsigned(uint64(len(r.data) / 4))
	startCount := r.unsigned(uint64(len(r.data) / 2))
	if count == 0 || startCount == 0 {
		r.err = errMalformedSeedDFA
		return out
	}
	out.starts = r.edges(startCount, count)
	if !orderedSeedEdges(out.starts) {
		r.err = errMalformedSeedDFA
		return out
	}
	out.states = make([]seedState, count)
	readSeedColumn(r, out.states, 0, int64(seedStateFlags), func(s *seedState, v int64) { s.flags = uint8(v) })
	readSeedColumn(r, out.states, 0, math.MaxUint16, func(s *seedState, v int64) { s.prediction = int(v) })
	readSeedColumn(r, out.states, 0, int64(len(r.data)/4), func(s *seedState, v int64) { s.configCount = int(v) })
	readSeedColumn(r, out.states, 0, int64(len(r.data)/2), func(s *seedState, v int64) { s.edgeCount = int(v) })
	var configs, edges int64
	for i := range out.states {
		s := &out.states[i]
		if s.flags&^seedStateFlags != 0 {
			r.err = errMalformedSeedDFA
			return out
		}
		if s.flags&(seedAccept|seedConflict) == seedAccept {
			s.altCount = uint32(r.unsigned(math.MaxInt32))
			s.leafHash = int32(r.delta(0, math.MinInt32, math.MaxInt32))
		}
		configs += int64(s.configCount)
		edges += int64(s.edgeCount)
		if configs*4+edges*2 > int64(len(r.data)) {
			r.err = errMalformedSeedDFA
			return out
		}
	}
	if r.err != nil {
		return out
	}
	out.configs = make([]simConfig, int(configs))
	readSeedColumn(r, out.configs, 0, math.MaxInt32, func(c *simConfig, v int64) { c.state = int32(v) })
	readSeedColumn(r, out.configs, 1, math.MaxUint16, func(c *simConfig, v int64) { c.alt = uint16(v) })
	readSeedColumn(r, out.configs, -1, int64(contexts), func(c *simConfig, v int64) { c.ctxID = pcID(v) })
	readSeedColumn(r, out.configs, math.MinInt32, math.MaxInt32, func(c *simConfig, v int64) { c.outer = int32(v) })
	out.edges = r.edges(int(edges), count)
	offset := 0
	for _, state := range out.states {
		end := offset + state.edgeCount
		if !orderedSeedEdges(out.edges[offset:end]) {
			r.err = errMalformedSeedDFA
			return out
		}
		offset = end
	}
	return out
}

func (r *seedDecoder) edges(count, states int) []seedEdge {
	edges := make([]seedEdge, count)
	readSeedColumn(r, edges, 0, math.MaxInt32-1, func(e *seedEdge, v int64) { e.index = int(v) })
	readSeedColumn(r, edges, -1, int64(states-1), func(e *seedEdge, v int64) { e.target = int(v) })
	return edges
}

func orderedSeedEdges(edges []seedEdge) bool {
	for i := 1; i < len(edges); i++ {
		if edges[i-1].index >= edges[i].index {
			return false
		}
	}
	return true
}
