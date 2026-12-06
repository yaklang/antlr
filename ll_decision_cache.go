package antlr

const llDecisionCacheSize = 1024

type llDecisionEntry struct {
	revision   uint64
	gen        uint32
	outerCtxID pcID
	dfaState   int32
	decision   uint16
	alt        int16
	k          uint8
	tokens     [16]int16
}

func (p *ParserATNSimulator) canCacheLLDecision(dfa *DFA, state *DFAState) bool {
	return p.predictionMode == PredictionModeLL &&
		!dfa.getPrecedenceDfa() && !state.configs.hasSemanticContext && state.predicates == nil &&
		dfa.decision >= 0 && dfa.decision <= 1<<16-1 && state.stateNumber >= 0 && state.stateNumber <= 1<<31-1 &&
		!runtimeConfig.parserATNSimulatorDebug && !runtimeConfig.parserATNSimulatorTraceATNSim &&
		!runtimeConfig.parserATNSimulatorRetryDebug && !p.needsClonedReportSet()
}

func (e llDecisionEntry) slot() uint32 {
	key := (uint32(e.decision)*31+uint32(e.dfaState))*31 + e.outerCtxID
	return pcMix(key) & (llDecisionCacheSize - 1)
}

func (e *llDecisionEntry) record(token int) {
	if int(e.k) >= len(e.tokens) || token != int(int16(token)) {
		e.k = uint8(len(e.tokens) + 1)
		return
	}
	e.tokens[e.k] = int16(token)
	e.k++
}

func (p *ParserATNSimulator) lookupLLDecision(input TokenStream, startIndex int, key llDecisionEntry) int {
	if len(p.llDecisions) == 0 {
		return ATNInvalidAltNumber
	}
	entry := &p.llDecisions[key.slot()]
	if entry.k == 0 || entry.gen != key.gen || entry.revision != key.revision ||
		entry.decision != key.decision || entry.dfaState != key.dfaState || entry.outerCtxID != key.outerCtxID {
		return ATNInvalidAltNumber
	}
	index := input.Index()
	input.Seek(startIndex)
	for i := 0; i < int(entry.k); i++ {
		if input.LA(i+1) != int(entry.tokens[i]) {
			input.Seek(index)
			return ATNInvalidAltNumber
		}
	}
	return int(entry.alt)
}

func (p *ParserATNSimulator) storeLLDecision(entry llDecisionEntry, alt, tokenSpan int) {
	// Hidden-channel tokens can make the index span larger than the lookahead
	// sequence. Do not read beyond what full-context prediction consulted.
	if tokenSpan < 1 || tokenSpan > len(entry.tokens) || tokenSpan != int(entry.k) ||
		alt <= ATNInvalidAltNumber || alt != int(int16(alt)) {
		return
	}
	if p.llDecisions == nil {
		p.llDecisions = make([]llDecisionEntry, llDecisionCacheSize)
	}
	entry.alt = int16(alt)
	p.llDecisions[entry.slot()] = entry
}
