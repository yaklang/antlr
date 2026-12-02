//go:build !antlr.nomutex
// +build !antlr.nomutex

package antlr

import (
	"sync"
	"testing"
)

func TestSharedDFAConcurrentPredictionRace(t *testing.T) {
	atn := NewATN(ATNTypeParser, 4)
	stop := NewRuleStopState()
	stop.SetRuleIndex(0)
	entry := NewStarLoopEntryState()
	entry.precedenceRuleDecision = true
	entry.SetRuleIndex(0)
	alt1 := NewBasicState()
	alt2 := NewBasicState()
	atn.addState(entry)
	atn.addState(alt1)
	atn.addState(alt2)
	atn.addState(stop)
	atn.ruleToStartState = []*RuleStartState{}
	atn.ruleToStopState = []*RuleStopState{stop}
	entry.AddTransition(NewEpsilonTransition(alt1, -1), -1)
	entry.AddTransition(NewEpsilonTransition(alt2, -1), -1)
	alt1.AddTransition(NewPrecedencePredicateTransition(stop, 0), -1)
	alt2.AddTransition(NewAtomTransition(stop, 1), -1)

	dfa := NewDFA(entry, 0)
	sharedCache := NewPredictionContextCache()
	dfas := []*DFA{dfa}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			bp := NewBaseParser(nil)
			sim := NewParserATNSimulator(bp, atn, dfas, sharedCache)
			bp.Interpreter = sim
			tok := NewCommonToken(&TokenSourceCharStreamPair{}, 1, TokenDefaultChannel, 0, 0)
			ts := &fixedTokenStream{tokens: []Token{tok, NewCommonToken(&TokenSourceCharStreamPair{}, TokenEOF, TokenDefaultChannel, 1, 0)}}
			bp.SetTokenStream(ts)
			for i := 0; i < 100; i++ {
				alt := sim.AdaptivePredict(bp, ts, 0, ParserRuleContextEmpty)
				if alt < 1 || alt > 2 {
					t.Errorf("goroutine %d invalid alt %d", id, alt)
					return
				}
				_ = sharedCache.add(NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, id+1))
				_ = atn.NextTokensNoContext(alt1)
				ts.Seek(0)
			}
		}(g)
	}
	wg.Wait()
	if sharedCache.length() == 0 {
		t.Fatal("expected populated sharedCache")
	}
	sharedCache.Clear()
	if sharedCache.length() != 0 {
		t.Fatalf("expected sharedCache cleared, got %d", sharedCache.length())
	}
}

type fixedTokenStream struct {
	tokens []Token
	idx    int
}

func (f *fixedTokenStream) Consume()                                  { f.idx++ }
func (f *fixedTokenStream) LA(i int) int                              { return f.LT(i).GetTokenType() }
func (f *fixedTokenStream) Mark() int                                 { return f.idx }
func (f *fixedTokenStream) Release(_ int)                             {}
func (f *fixedTokenStream) Index() int                                { return f.idx }
func (f *fixedTokenStream) Seek(index int)                            { f.idx = index }
func (f *fixedTokenStream) Size() int                                 { return len(f.tokens) }
func (f *fixedTokenStream) Reset()                                    { f.idx = 0 }
func (f *fixedTokenStream) GetSourceName() string                     { return "fixed" }
func (f *fixedTokenStream) Get(index int) Token                       { return f.tokens[index] }
func (f *fixedTokenStream) GetTokenSource() TokenSource               { return nil }
func (f *fixedTokenStream) SetTokenSource(TokenSource)                {}
func (f *fixedTokenStream) GetTextFromInterval(Interval) string       { return "" }
func (f *fixedTokenStream) GetTextFromRuleContext(RuleContext) string { return "" }
func (f *fixedTokenStream) GetTextFromTokens(Token, Token) string     { return "" }
func (f *fixedTokenStream) GetAllText() string                        { return "" }
func (f *fixedTokenStream) LT(k int) Token {
	pos := f.idx + k - 1
	if pos < 0 || pos >= len(f.tokens) {
		return f.tokens[len(f.tokens)-1]
	}
	return f.tokens[pos]
}
