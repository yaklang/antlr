package antlr

const (
	flatEpsilonOnly uint8 = 1 << iota
	flatNonGreedy
	flatPrecedenceLoop
	flatEpsilonCycle
	flatHasEpsilon
	flatDecision
)

type flatATNState struct {
	edgeOffset uint32
	edgeCount  uint16
	ruleIndex  uint16
	stopState  int32
	stateType  uint8
	flags      uint8
}

// The operands depend on kind. Epsilon edges keep the original target for
// precedence-loop checks and use arg2 for the threaded target.
type flatATNEdge struct {
	target           int32
	arg1, arg2, arg3 int32
	kind             uint8
	epsilon          bool
	contextDependent bool
}

type flatATN struct {
	flatStates []flatATNState
	flatEdges  []flatATNEdge
	sets       []*IntervalSet
	predicates []SemanticContext
}

func (a *ATN) buildFlatATN() {
	f := &flatATN{flatStates: make([]flatATNState, len(a.states))}
	count := 0
	for _, state := range a.states {
		if state != nil {
			count += len(atnTransitions(state))
		}
	}
	f.flatEdges = make([]flatATNEdge, 0, count)
	sets := make(map[*IntervalSet]int32)
	for i, state := range a.states {
		if state == nil {
			continue
		}
		transitions := atnTransitions(state)
		rule := state.GetRuleIndex()
		if len(transitions) > 1<<16-1 || rule < -1 || rule >= 1<<16-1 {
			// Large serialized ATNs can still use the object graph.
			return
		}
		fs := flatATNState{
			edgeOffset: uint32(len(f.flatEdges)), edgeCount: uint16(len(transitions)),
			ruleIndex: uint16(rule), stateType: uint8(state.GetStateType()), stopState: -1,
		}
		if rule >= 0 && rule < len(a.ruleToStopState) && a.ruleToStopState[rule] != nil {
			fs.stopState = int32(a.ruleToStopState[rule].GetStateNumber())
		}
		if state.GetEpsilonOnlyTransitions() {
			fs.flags |= flatEpsilonOnly
		}
		if decision, ok := state.(DecisionState); ok {
			fs.flags |= flatDecision
			if decision.getNonGreedy() {
				fs.flags |= flatNonGreedy
			}
		}
		if loop, ok := state.(*StarLoopEntryState); ok && loop.precedenceRuleDecision {
			fs.flags |= flatPrecedenceLoop
		}
		for _, transition := range transitions {
			edge := makeFlatEdge(transition)
			if edge.epsilon {
				fs.flags |= flatHasEpsilon
			}
			switch edge.kind {
			case TransitionSET, TransitionNOTSET:
				set := transition.getLabel()
				index, ok := sets[set]
				if !ok {
					index = int32(len(f.sets))
					sets[set] = index
					f.sets = append(f.sets, set)
				}
				edge.arg1 = index
			case TransitionPREDICATE:
				edge.arg3 = int32(len(f.predicates))
				f.predicates = append(f.predicates, transition.(*PredicateTransition).getPredicate())
			case TransitionPRECEDENCE:
				edge.arg3 = int32(len(f.predicates))
				f.predicates = append(f.predicates, transition.(*PrecedencePredicateTransition).getPredicate())
			}
			f.flatEdges = append(f.flatEdges, edge)
		}
		f.flatStates[i] = fs
	}
	f.threadEpsilonChains()
	a.flat.Store(f)
}

func makeFlatEdge(t Transition) flatATNEdge {
	edge := flatATNEdge{
		kind: uint8(t.getSerializationType()), target: int32(t.getTarget().GetStateNumber()),
		epsilon: t.getIsEpsilon(),
	}
	edge.arg2 = edge.target
	switch t := t.(type) {
	case *RuleTransition:
		edge.arg1, edge.arg2, edge.arg3 = int32(t.followState.GetStateNumber()), int32(t.ruleIndex), int32(t.precedence)
	case *EpsilonTransition:
		edge.arg1, edge.arg2 = int32(t.outermostPrecedenceReturn), edge.target
	case *AtomTransition:
		edge.arg1 = int32(t.label)
	case *RangeTransition:
		edge.arg1, edge.arg2 = int32(t.start), int32(t.stop)
	case *PredicateTransition:
		edge.arg1, edge.arg2 = int32(t.ruleIndex), int32(t.predIndex)
		edge.contextDependent = t.isCtxDependent
	case *PrecedencePredicateTransition:
		edge.arg1 = int32(t.precedence)
	case *ActionTransition:
		edge.arg1, edge.arg2 = int32(t.actionIndex), int32(t.ruleIndex)
		edge.contextDependent = t.isCtxDependent
	}
	return edge
}

func (f *flatATN) edges(state int32) []flatATNEdge {
	s := f.flatStates[state]
	return f.flatEdges[s.edgeOffset : s.edgeOffset+uint32(s.edgeCount)]
}

// Resolve each single-edge basic state once. A chain entering a cycle has
// no exit, so leave its targets intact and stop simulation at that chain.
func (f *flatATN) threadEpsilonChains() {
	const unresolved, visiting, cycle = -1, -2, -3
	resolved := make([]int32, len(f.flatStates))
	for i, state := range f.flatStates {
		resolved[i] = int32(i)
		if state.stateType == ATNStateBasic && state.edgeCount == 1 && state.flags&(flatEpsilonOnly|flatDecision) == flatEpsilonOnly {
			edge := f.flatEdges[state.edgeOffset]
			if edge.kind == TransitionEPSILON && edge.arg1 == -1 {
				resolved[i] = unresolved
			}
		}
	}
	var path []int32
	for i := range resolved {
		if resolved[i] != unresolved {
			continue
		}
		path = path[:0]
		state := int32(i)
		for resolved[state] == unresolved {
			path = append(path, state)
			resolved[state] = visiting
			state = f.flatEdges[f.flatStates[state].edgeOffset].target
		}
		end := resolved[state]
		if end == visiting {
			end = cycle
		}
		for _, state := range path {
			resolved[state] = end
			if end == cycle {
				f.flatStates[state].flags |= flatEpsilonCycle
			}
		}
	}
	for i := range f.flatEdges {
		edge := &f.flatEdges[i]
		if edge.kind == TransitionEPSILON && edge.arg1 == -1 && resolved[edge.target] >= 0 {
			edge.arg2 = resolved[edge.target]
		}
	}
}

func (f *flatATN) matches(edge flatATNEdge, symbol, min, max int) bool {
	switch edge.kind {
	case TransitionATOM:
		return symbol == int(edge.arg1)
	case TransitionRANGE:
		return symbol >= int(edge.arg1) && symbol <= int(edge.arg2)
	case TransitionSET:
		return f.sets[edge.arg1].contains(symbol)
	case TransitionNOTSET:
		return symbol >= min && symbol <= max && !f.sets[edge.arg1].contains(symbol)
	case TransitionWILDCARD:
		return symbol >= min && symbol <= max
	default:
		return false
	}
}

type simATNEdges struct {
	flat    []flatATNEdge
	objects []Transition
}

func (a *ATN) simEdges(flat *flatATN, state int32) simATNEdges {
	if flat != nil {
		return simATNEdges{flat: flat.edges(state)}
	}
	return simATNEdges{objects: atnTransitions(a.states[state])}
}

func (s simATNEdges) length() int {
	return len(s.flat) + len(s.objects)
}

func (s simATNEdges) edge(i int) (flatATNEdge, Transition) {
	if s.objects == nil {
		return s.flat[i], nil
	}
	t := s.objects[i]
	return makeFlatEdge(t), t
}

func (s simATNEdges) matchingTarget(flat *flatATN, i int, symbol, max int) int32 {
	if s.objects != nil {
		t := s.objects[i]
		if t.Matches(symbol, 0, max) {
			return int32(t.getTarget().GetStateNumber())
		}
	} else if edge := s.flat[i]; flat.matches(edge, symbol, 0, max) {
		return edge.target
	}
	return -1
}
