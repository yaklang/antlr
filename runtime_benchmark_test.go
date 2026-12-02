package antlr

import (
	"strconv"
	"strings"
	"testing"
)

func BenchmarkDFACachedEdge(b *testing.B) {
	sim := NewLexerATNSimulator(nil, NewATN(ATNTypeLexer, 1), nil, nil)
	from, to := NewDFAState(0, nil), NewDFAState(1, nil)
	sim.addDFAEdge(from, 'x', to, nil)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if sim.getExistingTargetState(from, 'x') != to {
				b.Error("cached edge changed")
				return
			}
		}
	})
}

func BenchmarkPrecedenceGrowth(b *testing.B) {
	start := NewStarLoopEntryState()
	start.precedenceRuleDecision = true
	to := NewDFAState(1, nil)
	for _, levels := range []int{16, 256} {
		b.Run(strconv.Itoa(levels), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				dfa := NewDFA(start, 0)
				for level := 0; level < levels; level++ {
					dfa.setPrecedenceStartState(level, to)
				}
			}
		})
	}
}

var benchmarkText string

func BenchmarkTokenIntervalText(b *testing.B) {
	for _, n := range []int{1, 128, 1024} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Already buffered, as when a downstream visitor asks for matched text.
			stream := &CommonTokenStream{fetchedEOF: true, tokens: make([]Token, n)}
			tok := CommonTokenFactoryDEFAULT.Create(&TokenSourceCharStreamPair{}, 1, "word", 0, 0, 3, 1, 0)
			for i := range stream.tokens {
				stream.tokens[i] = tok
			}
			interval := NewInterval(0, n-1)
			b.SetBytes(int64(n * len(tok.GetText())))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchmarkText = stream.GetTextFromInterval(interval)
			}
		})
	}
}

var benchmarkInput CharStream

func BenchmarkInputConstruction(b *testing.B) {
	ascii := strings.Repeat("abcdefgh", 8192)
	for _, sample := range []struct{ name, data string }{
		{"ASCII", ascii}, {"UnicodeFirst", "界" + ascii}, {"UnicodeLast", ascii + "界"},
	} {
		b.Run(sample.name+"/Rune", func(b *testing.B) {
			b.SetBytes(int64(len(sample.data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				benchmarkInput = NewInputStream(sample.data)
			}
		})
		b.Run(sample.name+"/Auto", func(b *testing.B) {
			b.SetBytes(int64(len(sample.data)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				benchmarkInput = NewZeroCopyInputStream(sample.data)
			}
		})
	}
}

func BenchmarkTokenFactory(b *testing.B) {
	const count = 1024
	source := &TokenSourceCharStreamPair{charStream: NewInputStream(strings.Repeat("x", count))}
	for _, name := range []string{"Default", "FreshArena", "ReusedArena"} {
		b.Run(name, func(b *testing.B) {
			var tokens [count]Token
			arena := NewArenaTokenFactory(0)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var f TokenFactory = CommonTokenFactoryDEFAULT
				switch name {
				case "FreshArena":
					f = NewArenaTokenFactory(0)
				case "ReusedArena":
					arena.Reset()
					f = arena
				}
				for j := range tokens {
					tokens[j] = f.Create(source, 1, "", TokenDefaultChannel, j, j, 1, j)
				}
			}
			if tokens[count-1].GetStart() != count-1 {
				b.Fatal("wrong final token")
			}
		})
	}
}

func BenchmarkLexerCachedRun(b *testing.B) {
	// A word of 'a' characters followed by a cached failing edge.
	start, word := NewDFAState(0, nil), NewDFAState(1, nil)
	word.isAcceptState = true
	word.setPrediction(1)
	dfa := NewDFA(nil, 0)
	dfa.setS0(start)
	sim := NewLexerATNSimulator(nil, NewATN(ATNTypeLexer, 1), []*DFA{dfa}, nil)
	sim.addDFAEdge(start, 'a', word, nil)
	sim.addDFAEdge(word, 'a', word, nil)
	sim.addDFAEdge(word, '!', ATNSimulatorError, nil)

	for _, n := range []int{1, 64, 1024} {
		source := strings.Repeat("a", n) + "!"
		for _, tc := range []struct {
			name string
			in   CharStream
		}{
			{"ASCII", NewASCIIInputStream(source)}, {"Rune", NewInputStream(source)},
		} {
			b.Run(tc.name+"/"+strconv.Itoa(n), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(n))
				for i := 0; i < b.N; i++ {
					tc.in.Seek(0)
					if sim.Match(tc.in, 0) != 1 || tc.in.Index() != n {
						b.Fatal("wrong end of token")
					}
				}
			})
		}
	}
}

func BenchmarkRuleContextText(b *testing.B) {
	tok := CommonTokenFactoryDEFAULT.Create(&TokenSourceCharStreamPair{}, 1, "word", 0, 0, 3, 1, 0)
	for _, n := range []int{1, 2, 128, 1024} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			ctx := NewBaseParserRuleContext(nil, -1)
			for i := 0; i < n; i++ {
				ctx.AddTokenNode(tok)
			}
			b.SetBytes(int64(n * len(tok.GetText())))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchmarkText = ctx.GetText()
			}
		})
	}
}

func BenchmarkDeserializeIntervalSet(b *testing.B) {
	// Unicode character classes in generated lexers contain sorted ranges.
	const count = 512
	data := []int32{1, count, 0}
	for i := int32(0); i < count; i++ {
		data = append(data, i*4, i*4+1)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d := NewATNDeserializer(nil)
		d.data = data
		if len(d.readSets(nil, nil)[0].intervals) != count {
			b.Fatal("incomplete character class")
		}
	}
}

func BenchmarkATNConfigCopy(b *testing.B) {
	state := NewBasicState()
	start := NewATNConfig6(state, 1, nil)
	var recent [32]*ATNConfig
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		recent[i%len(recent)] = NewATNConfig4(start, state)
	}
	if recent[0].GetState() != state {
		b.Fatal("incorrect copied state")
	}
}

var benchmarkMergeCache *JPCMap2

func BenchmarkMergeCacheOccupancy(b *testing.B) {
	for _, entries := range []int{0, 8, 1024, 4096} {
		b.Run(strconv.Itoa(entries), func(b *testing.B) {
			root := BasePredictionContextEMPTY
			right := NewBaseSingletonPredictionContext(root, 5000)
			keys := make([]*PredictionContext, entries)
			for i := range keys {
				keys[i] = NewBaseSingletonPredictionContext(root, 1+i)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cache := NewJPCMap2(ReachSetCollection, "prediction")
				for _, left := range keys {
					cache.Put(left, right, left)
				}
				for _, left := range keys {
					if value, found := cache.Get(left, right); !found || value != left {
						b.Fatalf("lost context with return state %d", left.returnState)
					}
				}
				benchmarkMergeCache = cache
			}
		})
	}
}
