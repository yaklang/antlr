package antlr

import (
	"sync"
	"sync/atomic"
)

// DecisionProfileCounters records work done by adaptive predictions.
type DecisionProfileCounters struct {
	Invocations             uint64 `json:"invocations"`
	DFAHitNoClosure         uint64 `json:"dfa_hit_no_closure"`
	SLLClosureCalls         uint64 `json:"sll_closure_calls"`
	FullContextCalls        uint64 `json:"full_context_calls"`
	FullContextClosureCalls uint64 `json:"full_context_closure_calls"`
	MaxConfigSetSize        uint64 `json:"max_config_set_size"`
	TotalConfigsAdded       uint64 `json:"total_configs_added"`
	WallNanos               uint64 `json:"wall_nanos"`
	LLModeInvocations       uint64 `json:"ll_mode_invocations"`
}

// Add combines counters, keeping the largest observed configuration set size.
func (c *DecisionProfileCounters) Add(other DecisionProfileCounters) {
	c.Invocations += other.Invocations
	c.DFAHitNoClosure += other.DFAHitNoClosure
	c.SLLClosureCalls += other.SLLClosureCalls
	c.FullContextCalls += other.FullContextCalls
	c.FullContextClosureCalls += other.FullContextClosureCalls
	if other.MaxConfigSetSize > c.MaxConfigSetSize {
		c.MaxConfigSetSize = other.MaxConfigSetSize
	}
	c.TotalConfigsAdded += other.TotalConfigsAdded
	c.WallNanos += other.WallNanos
	c.LLModeInvocations += other.LLModeInvocations
}

// DecisionProfileStat identifies an ATN decision and its aggregate counters.
// The ATN pointer identifies the grammar within the current process.
//
// A DFA hit is a successful prediction that used cached edges without computing
// a start state, computing a reach set, or running full-context prediction.
// Closure counts include start and reach calls, even if a reach call skips the
// closure walk. Config counts measure distinct entries inserted into the sets
// built by start and reach computation and the precedence filter. LL mode
// invocations count predictions that enter in LL or LL-exact mode, including
// those resolved by the DFA before a full-context retry is needed.
type DecisionProfileStat struct {
	ATN       *ATN   `json:"-"`
	Decision  int    `json:"decision"`
	RuleName  string `json:"rule_name"`
	RuleIndex int    `json:"rule_index"`
	StateType int    `json:"state_type"`
	DecisionProfileCounters
}

var decisionProfileEnabled atomic.Bool
var decisionProfile atomic.Pointer[decisionProfileData]

type decisionProfileKey struct {
	atn       *ATN
	decision  int
	ruleName  string
	ruleIndex int
	stateType int
}

type decisionProfileData struct {
	mu    sync.Mutex
	stats map[decisionProfileKey]DecisionProfileCounters
}

// SetDecisionProfileEnabled controls profiling for new adaptive predictions.
// Profiling defaults to disabled. Disabling it preserves collected counters.
func SetDecisionProfileEnabled(enabled bool) {
	decisionProfileEnabled.Store(enabled)
}

// DecisionProfileEnabled reports whether profiling is enabled.
func DecisionProfileEnabled() bool {
	return decisionProfileEnabled.Load()
}

// ResetDecisionProfile clears recorded counters. Predictions already profiling
// at the time of reset are excluded from subsequent snapshots.
func ResetDecisionProfile() {
	decisionProfile.Store(&decisionProfileData{})
}

// SnapshotDecisionProfile returns a copy of completed predictions in the current
// profile. The order is unspecified.
func SnapshotDecisionProfile() []DecisionProfileStat {
	data := decisionProfile.Load()
	if data == nil {
		return nil
	}
	data.mu.Lock()
	defer data.mu.Unlock()
	stats := make([]DecisionProfileStat, 0, len(data.stats))
	for key, counters := range data.stats {
		stats = append(stats, DecisionProfileStat{
			ATN: key.atn, Decision: key.decision, RuleName: key.ruleName,
			RuleIndex: key.ruleIndex, StateType: key.stateType, DecisionProfileCounters: counters,
		})
	}
	return stats
}

type decisionProfileRun struct {
	data   *decisionProfileData
	start  decisionProfileTime
	key    decisionProfileKey
	counts DecisionProfileCounters
}

func (p *ParserATNSimulator) startDecisionProfile(decision int) decisionProfileRun {
	start := decisionProfileNow()
	data := decisionProfile.Load()
	if data == nil {
		data = &decisionProfileData{}
		if !decisionProfile.CompareAndSwap(nil, data) {
			data = decisionProfile.Load()
		}
	}

	key := decisionProfileKey{atn: p.atn, decision: decision, ruleIndex: -1}
	if state := p.decisionToDFA[decision].atnStartState; state != nil {
		key.ruleIndex = state.GetRuleIndex()
		key.stateType = state.GetStateType()
		if p.parser != nil {
			ruleNames := p.parser.GetRuleNames()
			if key.ruleIndex >= 0 && key.ruleIndex < len(ruleNames) {
				key.ruleName = ruleNames[key.ruleIndex]
			}
		}
	}
	counts := DecisionProfileCounters{Invocations: 1}
	if p.predictionMode == PredictionModeLL || p.predictionMode == PredictionModeLLExactAmbigDetection {
		counts.LLModeInvocations = 1
	}
	return decisionProfileRun{data: data, start: start, key: key, counts: counts}
}

func (r *decisionProfileRun) finish(answered bool) {
	r.counts.WallNanos = r.start.elapsedNanos()
	if answered && r.counts.SLLClosureCalls == 0 && r.counts.FullContextClosureCalls == 0 && r.counts.FullContextCalls == 0 {
		r.counts.DFAHitNoClosure = 1
	}
	r.data.mu.Lock()
	defer r.data.mu.Unlock()
	if r.data.stats == nil {
		r.data.stats = make(map[decisionProfileKey]DecisionProfileCounters)
	}
	counts := r.data.stats[r.key]
	counts.Add(r.counts)
	r.data.stats[r.key] = counts
}

func (r *decisionProfileRun) closure(fullContext bool) {
	if fullContext {
		r.counts.FullContextClosureCalls++
	} else {
		r.counts.SLLClosureCalls++
	}
}

func (r *decisionProfileRun) addConfigs(setSize int) {
	r.counts.TotalConfigsAdded += uint64(setSize)
	if uint64(setSize) > r.counts.MaxConfigSetSize {
		r.counts.MaxConfigSetSize = uint64(setSize)
	}
}
