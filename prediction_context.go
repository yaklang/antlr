// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"fmt"
	"strconv"
	"unsafe"
)

var _emptyPredictionContextHash int

func init() {
	_emptyPredictionContextHash = murmurInit(1)
	_emptyPredictionContextHash = murmurFinish(_emptyPredictionContextHash, 0)
}

func calculateEmptyHash() int {
	return _emptyPredictionContextHash
}

const (
	// BasePredictionContextEmptyReturnState represents {@code $} in an array in full context mode, $
	// doesn't mean wildcard:
	//
	//   $ + x = [$,x]
	//
	// Here,
	//
	//   $ = EmptyReturnState
	BasePredictionContextEmptyReturnState = 0x7FFFFFFF
)

// TODO: JI These are meant to be atomics - this does not seem to match the Java runtime here
//
//goland:noinspection GoUnusedGlobalVariable
var (
	BasePredictionContextglobalNodeCount = 1
	BasePredictionContextid              = BasePredictionContextglobalNodeCount
)

const (
	PredictionContextEmpty = iota
	PredictionContextSingleton
	PredictionContextArray
)

// PredictionContext is a go idiomatic implementation of PredictionContext that does not rty to
// emulate inheritance from Java, and can be used without an interface definition. An interface
// is not required because no user code will ever need to implement this interface.
type PredictionContext struct {
	cachedHash   int
	pcType       int
	parentCtx    *PredictionContext
	returnState  int
	parents      []*PredictionContext
	returnStates []int
}

func NewEmptyPredictionContext() *PredictionContext {
	nep := &PredictionContext{}
	nep.cachedHash = calculateEmptyHash()
	nep.pcType = PredictionContextEmpty
	nep.returnState = BasePredictionContextEmptyReturnState
	return nep
}

func NewBaseSingletonPredictionContext(parent *PredictionContext, returnState int) *PredictionContext {
	pc := &PredictionContext{}
	pc.pcType = PredictionContextSingleton
	pc.returnState = returnState
	pc.parentCtx = parent
	if parent != nil {
		pc.cachedHash = calculateHash(parent, returnState)
	} else {
		pc.cachedHash = calculateEmptyHash()
	}
	return pc
}

func SingletonBasePredictionContextCreate(parent *PredictionContext, returnState int) *PredictionContext {
	if returnState == BasePredictionContextEmptyReturnState && parent == nil {
		// someone can pass in the bits of an array ctx that mean $
		return BasePredictionContextEMPTY
	}
	return NewBaseSingletonPredictionContext(parent, returnState)
}

func NewArrayPredictionContext(parents []*PredictionContext, returnStates []int) *PredictionContext {
	// Parent can be nil only if full ctx mode and we make an array
	// from {@link //EMPTY} and non-empty. We merge {@link //EMPTY} by using
	// nil parent and
	// returnState == {@link //EmptyReturnState}.
	hash := murmurInit(1)
	for _, parent := range parents {
		var parentHash int
		if parent != nil {
			parentHash = parent.Hash()
		}
		hash = murmurUpdate(hash, parentHash)
	}
	for _, returnState := range returnStates {
		hash = murmurUpdate(hash, returnState)
	}
	hash = murmurFinish(hash, len(parents)<<1)

	nec := &PredictionContext{}
	nec.cachedHash = hash
	nec.pcType = PredictionContextArray
	nec.parents = parents
	nec.returnStates = returnStates
	return nec
}

func (p *PredictionContext) Hash() int {
	return p.cachedHash
}

type pcEqPair struct {
	a, b *PredictionContext
}

func pcMemoSlot(a, b *PredictionContext) uint {
	pa := uintptr(unsafe.Pointer(a))
	pb := uintptr(unsafe.Pointer(b))
	if pa > pb {
		pa, pb = pb, pa
	}
	h := pa*0x9e3779b97f4a7c15 ^ pb*0xbf58476d1ce4e5b9
	return uint((h ^ (h >> 16)) & 127)
}

func (p *PredictionContext) Equals(other Collectable[*PredictionContext]) bool {
	if p == other {
		return true
	}
	otherP, ok := other.(*PredictionContext)
	if !ok {
		return false
	}
	var memo [128]pcEqPair
	return pcEquals(p, otherP, &memo)
}

func (p *PredictionContext) ArrayEquals(o Collectable[*PredictionContext]) bool {
	if o == nil {
		return false
	}
	other, ok := o.(*PredictionContext)
	if !ok || other == nil || p.pcType != PredictionContextArray || other.pcType != PredictionContextArray {
		return false
	}
	var memo [128]pcEqPair
	return pcEquals(p, other, &memo)
}

func (p *PredictionContext) SingletonEquals(other Collectable[*PredictionContext]) bool {
	if o, ok := other.(*PredictionContext); ok {
		var memo [128]pcEqPair
		if p.pcType != PredictionContextSingleton || o == nil || o.pcType != PredictionContextSingleton {
			return false
		}
		return pcEquals(p, o, &memo)
	}
	return false
}

func pcEquals(a, b *PredictionContext, memo *[128]pcEqPair) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.pcType == PredictionContextEmpty {
		return b.isEmpty()
	}
	if b.pcType == PredictionContextEmpty {
		return a.isEmpty()
	}
	if a.cachedHash != b.cachedHash || a.pcType != b.pcType {
		return false
	}
	var slot uint
	if memo != nil {
		pa, pb := a, b
		if uintptr(unsafe.Pointer(pa)) > uintptr(unsafe.Pointer(pb)) {
			pa, pb = pb, pa
		}
		slot = pcMemoSlot(pa, pb)
		if e := memo[slot]; e.a == pa && e.b == pb {
			return true
		}
	}

	var eq bool
	switch a.pcType {
	case PredictionContextSingleton:
		if a.returnState != b.returnState {
			return false
		}
		eq = pcEquals(a.parentCtx, b.parentCtx, memo)
	case PredictionContextArray:
		if !intSlicesEqual(a.returnStates, b.returnStates) || len(a.parents) != len(b.parents) {
			return false
		}
		eq = true
		for i := range a.parents {
			if !pcEquals(a.parents[i], b.parents[i], memo) {
				eq = false
				break
			}
		}
	}
	if eq && memo != nil {
		pa, pb := a, b
		if uintptr(unsafe.Pointer(pa)) > uintptr(unsafe.Pointer(pb)) {
			pa, pb = pb, pa
		}
		memo[slot] = pcEqPair{a: pa, b: pb}
	}
	return eq
}

func (p *PredictionContext) GetParent(i int) *PredictionContext {
	switch p.pcType {
	case PredictionContextEmpty:
		return nil
	case PredictionContextSingleton:
		return p.parentCtx
	case PredictionContextArray:
		return p.parents[i]
	}
	return nil
}

func (p *PredictionContext) getReturnState(i int) int {
	switch p.pcType {
	case PredictionContextArray:
		return p.returnStates[i]
	default:
		return p.returnState
	}
}

func (p *PredictionContext) GetReturnStates() []int {
	switch p.pcType {
	case PredictionContextArray:
		return p.returnStates
	default:
		return []int{p.returnState}
	}
}

func (p *PredictionContext) length() int {
	switch p.pcType {
	case PredictionContextArray:
		return len(p.returnStates)
	default:
		return 1
	}
}

func (p *PredictionContext) hasEmptyPath() bool {
	switch p.pcType {
	case PredictionContextSingleton:
		return p.returnState == BasePredictionContextEmptyReturnState
	}
	return p.getReturnState(p.length()-1) == BasePredictionContextEmptyReturnState
}

func (p *PredictionContext) String() string {
	switch p.pcType {
	case PredictionContextEmpty:
		return "$"
	case PredictionContextSingleton:
		var up string

		if p.parentCtx == nil {
			up = ""
		} else {
			up = p.parentCtx.String()
		}

		if len(up) == 0 {
			if p.returnState == BasePredictionContextEmptyReturnState {
				return "$"
			}

			return strconv.Itoa(p.returnState)
		}

		return strconv.Itoa(p.returnState) + " " + up
	case PredictionContextArray:
		if p.isEmpty() {
			return "[]"
		}

		s := "["
		for i := 0; i < len(p.returnStates); i++ {
			if i > 0 {
				s = s + ", "
			}
			if p.returnStates[i] == BasePredictionContextEmptyReturnState {
				s = s + "$"
				continue
			}
			s = s + strconv.Itoa(p.returnStates[i])
			if !p.parents[i].isEmpty() {
				s = s + " " + p.parents[i].String()
			} else {
				s = s + "nil"
			}
		}
		return s + "]"

	default:
		return "unknown"
	}
}

func (p *PredictionContext) isEmpty() bool {
	switch p.pcType {
	case PredictionContextEmpty:
		return true
	case PredictionContextArray:
		// since EmptyReturnState can only appear in the last position, we
		// don't need to verify that size==1
		return p.returnStates[0] == BasePredictionContextEmptyReturnState
	default:
		return false
	}
}

func (p *PredictionContext) Type() int {
	return p.pcType
}

func calculateHash(parent *PredictionContext, returnState int) int {
	return calculateSingletonHash(parent.Hash(), returnState)
}

func calculateSingletonHash(parentHash, returnState int) int {
	h := murmurInit(1)
	h = murmurUpdate(h, parentHash)
	h = murmurUpdate(h, returnState)
	return murmurFinish(h, 2)
}

// Convert a {@link RuleContext} tree to a {@link BasePredictionContext} graph.
// Return {@link //EMPTY} if {@code outerContext} is empty or nil.
// /
func predictionContextFromRuleContext(a *ATN, outerContext RuleContext) *PredictionContext {
	if outerContext == nil {
		outerContext = ParserRuleContextEmpty
	}
	// if we are in RuleContext of start rule, s, then BasePredictionContext
	// is EMPTY. Nobody called us. (if we are empty, return empty)
	if outerContext.GetParent() == nil || outerContext == ParserRuleContextEmpty {
		return BasePredictionContextEMPTY
	}
	// If we have a parent, convert it to a BasePredictionContext graph
	parent := predictionContextFromRuleContext(a, outerContext.GetParent().(RuleContext))
	state := a.states[outerContext.GetInvokingState()]
	transition := state.GetTransitions()[0]

	return SingletonBasePredictionContextCreate(parent, transition.(*RuleTransition).followState.GetStateNumber())
}

func merge(a, b *PredictionContext, rootIsWildcard bool, mergeCache *JPCMap2) *PredictionContext {

	// Share same graph if both same
	//
	if a == b || a.Equals(b) {
		return a
	}

	if a.pcType == PredictionContextSingleton && b.pcType == PredictionContextSingleton {
		return mergeSingletons(a, b, rootIsWildcard, mergeCache)
	}
	// At least one of a or b is array
	// If one is $ and rootIsWildcard, return $ as wildcard
	if rootIsWildcard {
		if a.isEmpty() {
			return a
		}
		if b.isEmpty() {
			return b
		}
	}

	// Fast cache lookup on the caller's stable context pointers before slice view setup.
	if mergeCache != nil {
		if previous, present := mergeCache.Get(a, b); present {
			return previous
		}
		if previous, present := mergeCache.Get(b, a); present {
			return previous
		}
	}
	var saParents, sbParents [1]*PredictionContext
	var saStates, sbStates [1]int
	var aParents, bParents []*PredictionContext
	var aStates, bStates []int
	switch a.pcType {
	case PredictionContextSingleton:
		saParents[0] = a.parentCtx
		saStates[0] = a.returnState
		aParents, aStates = saParents[:], saStates[:]
	case PredictionContextArray:
		aParents, aStates = a.parents, a.returnStates
	}
	switch b.pcType {
	case PredictionContextSingleton:
		sbParents[0] = b.parentCtx
		sbStates[0] = b.returnState
		bParents, bStates = sbParents[:], sbStates[:]
	case PredictionContextArray:
		bParents, bStates = b.parents, b.returnStates
	}
	M := mergeArraysSlices(a, b, aParents, aStates, bParents, bStates, rootIsWildcard, mergeCache)
	if mergeCache != nil {
		mergeCache.Put(a, b, M)
	}
	return M
}

func convertToArray(pc *PredictionContext) *PredictionContext {
	switch pc.Type() {
	case PredictionContextEmpty:
		return NewArrayPredictionContext([]*PredictionContext{}, []int{})
	case PredictionContextSingleton:
		return NewArrayPredictionContext([]*PredictionContext{pc.GetParent(0)}, []int{pc.getReturnState(0)})
	default:
		// Already an array
	}
	return pc
}

// mergeSingletons merges two Singleton [PredictionContext] instances.
//
// Stack tops equal, parents merge is same return left graph.
// <embed src="images/SingletonMerge_SameRootSamePar.svg"
// type="image/svg+xml"/></p>
//
// <p>Same stack top, parents differ merge parents giving array node, then
// remainders of those graphs. A new root node is created to point to the
// merged parents.<br>
// <embed src="images/SingletonMerge_SameRootDiffPar.svg"
// type="image/svg+xml"/></p>
//
// <p>Different stack tops pointing to same parent. Make array node for the
// root where both element in the root point to the same (original)
// parent.<br>
// <embed src="images/SingletonMerge_DiffRootSamePar.svg"
// type="image/svg+xml"/></p>
//
// <p>Different stack tops pointing to different parents. Make array node for
// the root where each element points to the corresponding original
// parent.<br>
// <embed src="images/SingletonMerge_DiffRootDiffPar.svg"
// type="image/svg+xml"/></p>
//
// @param a the first {@link SingletonBasePredictionContext}
// @param b the second {@link SingletonBasePredictionContext}
// @param rootIsWildcard {@code true} if this is a local-context merge,
// otherwise false to indicate a full-context merge
// @param mergeCache
// /
func mergeSingletons(a, b *PredictionContext, rootIsWildcard bool, mergeCache *JPCMap2) *PredictionContext {
	if mergeCache != nil {
		previous, present := mergeCache.Get(a, b)
		if present {
			return previous
		}
		previous, present = mergeCache.Get(b, a)
		if present {
			return previous
		}
	}

	rootMerge := mergeRoot(a, b, rootIsWildcard)
	if rootMerge != nil {
		if mergeCache != nil {
			mergeCache.Put(a, b, rootMerge)
		}
		return rootMerge
	}
	if a.returnState == b.returnState {
		parent := merge(a.parentCtx, b.parentCtx, rootIsWildcard, mergeCache)
		// if parent is same as existing a or b parent or reduced to a parent,
		// return it
		if parent == a.parentCtx || parent.Equals(a.parentCtx) {
			return a // ax + bx = ax, if a=b
		}
		if parent == b.parentCtx || parent.Equals(b.parentCtx) {
			return b // ax + bx = bx, if a=b
		}
		// else: ax + ay = a'[x,y]
		// merge parents x and y, giving array node with x,y then remainders
		// of those graphs. dup a, a' points at merged array.
		// New joined parent so create a new singleton pointing to it, a'
		spc := mergeCache.getOrCreateSingleton(parent, a.returnState)
		if mergeCache != nil {
			mergeCache.Put(a, b, spc)
		}
		return spc
	}
	// a != b payloads differ
	// see if we can collapse parents due to $+x parents if local ctx
	var singleParent *PredictionContext
	if a.parentCtx != nil && (a.parentCtx == b.parentCtx || a.parentCtx.Equals(b.parentCtx)) { // ax + bx = [a,b]x
		singleParent = a.parentCtx
	}
	if singleParent != nil { // parents are same
		// sort payloads and use same parent
		payloads := []int{a.returnState, b.returnState}
		if a.returnState > b.returnState {
			payloads[0] = b.returnState
			payloads[1] = a.returnState
		}
		parents := []*PredictionContext{singleParent, singleParent}
		apc := NewArrayPredictionContext(parents, payloads)
		if mergeCache != nil {
			mergeCache.Put(a, b, apc)
		}
		return apc
	}
	// parents differ and can't merge them. Just pack together
	// into array can't merge.
	// ax + by = [ax,by]
	payloads := []int{a.returnState, b.returnState}
	parents := []*PredictionContext{a.parentCtx, b.parentCtx}
	if a.returnState > b.returnState { // sort by payload
		payloads[0] = b.returnState
		payloads[1] = a.returnState
		parents = []*PredictionContext{b.parentCtx, a.parentCtx}
	}
	apc := NewArrayPredictionContext(parents, payloads)
	if mergeCache != nil {
		mergeCache.Put(a, b, apc)
	}
	return apc
}

// Handle case where at least one of {@code a} or {@code b} is
// {@link //EMPTY}. In the following diagrams, the symbol {@code $} is used
// to represent {@link //EMPTY}.
//
// <h2>Local-Context Merges</h2>
//
// <p>These local-context merge operations are used when {@code rootIsWildcard}
// is true.</p>
//
// <p>{@link //EMPTY} is superset of any graph return {@link //EMPTY}.<br>
// <embed src="images/LocalMerge_EmptyRoot.svg" type="image/svg+xml"/></p>
//
// <p>{@link //EMPTY} and anything is {@code //EMPTY}, so merged parent is
// {@code //EMPTY} return left graph.<br>
// <embed src="images/LocalMerge_EmptyParent.svg" type="image/svg+xml"/></p>
//
// <p>Special case of last merge if local context.<br>
// <embed src="images/LocalMerge_DiffRoots.svg" type="image/svg+xml"/></p>
//
// <h2>Full-Context Merges</h2>
//
// <p>These full-context merge operations are used when {@code rootIsWildcard}
// is false.</p>
//
// <p><embed src="images/FullMerge_EmptyRoots.svg" type="image/svg+xml"/></p>
//
// <p>Must keep all contexts {@link //EMPTY} in array is a special value (and
// nil parent).<br>
// <embed src="images/FullMerge_EmptyRoot.svg" type="image/svg+xml"/></p>
//
// <p><embed src="images/FullMerge_SameRoot.svg" type="image/svg+xml"/></p>
//
// @param a the first {@link SingletonBasePredictionContext}
// @param b the second {@link SingletonBasePredictionContext}
// @param rootIsWildcard {@code true} if this is a local-context merge,
// otherwise false to indicate a full-context merge
// /
func mergeRoot(a, b *PredictionContext, rootIsWildcard bool) *PredictionContext {
	if rootIsWildcard {
		if a.pcType == PredictionContextEmpty {
			return BasePredictionContextEMPTY // // + b =//
		}
		if b.pcType == PredictionContextEmpty {
			return BasePredictionContextEMPTY // a +// =//
		}
	} else {
		if a.isEmpty() && b.isEmpty() {
			return BasePredictionContextEMPTY // $ + $ = $
		} else if a.isEmpty() { // $ + x = [$,x]
			payloads := []int{b.getReturnState(-1), BasePredictionContextEmptyReturnState}
			parents := []*PredictionContext{b.GetParent(-1), nil}
			return NewArrayPredictionContext(parents, payloads)
		} else if b.isEmpty() { // x + $ = [$,x] ($ is always first if present)
			payloads := []int{a.getReturnState(-1), BasePredictionContextEmptyReturnState}
			parents := []*PredictionContext{a.GetParent(-1), nil}
			return NewArrayPredictionContext(parents, payloads)
		}
	}
	return nil
}

// Merge two {@link ArrayBasePredictionContext} instances.
//
//goland:noinspection GoBoolExpressions
func mergeArrays(a, b *PredictionContext, rootIsWildcard bool, mergeCache *JPCMap2) *PredictionContext {
	if mergeCache != nil {
		previous, present := mergeCache.Get(a, b)
		if present {
			if runtimeConfig.parserATNSimulatorTraceATNSim {
				fmt.Println("mergeArrays a=" + a.String() + ",b=" + b.String() + " -> previous")
			}
			return previous
		}
		previous, present = mergeCache.Get(b, a)
		if present {
			if runtimeConfig.parserATNSimulatorTraceATNSim {
				fmt.Println("mergeArrays a=" + a.String() + ",b=" + b.String() + " -> previous")
			}
			return previous
		}
	}
	M := mergeArraysSlices(a, b, a.parents, a.returnStates, b.parents, b.returnStates, rootIsWildcard, mergeCache)
	if mergeCache != nil {
		mergeCache.Put(a, b, M)
	}
	return M
}

func mergeArraysSlices(a, b *PredictionContext, aParents []*PredictionContext, aStates []int, bParents []*PredictionContext, bStates []int, rootIsWildcard bool, mergeCache *JPCMap2) *PredictionContext {
	// merge sorted payloads a + b => M
	total := len(aStates) + len(bStates)
	var statesBuf [16]int
	var parentsBuf [16]*PredictionContext
	var mergedReturnStates []int
	var mergedParents []*PredictionContext
	stackBacked := total <= len(statesBuf)
	if stackBacked {
		mergedReturnStates = statesBuf[:total]
		mergedParents = parentsBuf[:total]
	} else {
		mergedReturnStates = make([]int, total)
		mergedParents = make([]*PredictionContext, total)
	}

	i := 0 // walks a
	j := 0 // walks b
	k := 0 // walks target M array
	for i < len(aStates) && j < len(bStates) {
		aParent := aParents[i]
		bParent := bParents[j]
		if aStates[i] == bStates[j] {
			payload := aStates[i]
			bothDollars := payload == BasePredictionContextEmptyReturnState && aParent == nil && bParent == nil
			axAX := aParent != nil && bParent != nil && (aParent == bParent || aParent.Equals(bParent))
			if bothDollars || axAX {
				mergedParents[k] = aParent
				mergedReturnStates[k] = payload
			} else {
				mergedParent := merge(aParent, bParent, rootIsWildcard, mergeCache)
				mergedParents[k] = mergedParent
				mergedReturnStates[k] = payload
			}
			i++
			j++
		} else if aStates[i] < bStates[j] {
			mergedParents[k] = aParent
			mergedReturnStates[k] = aStates[i]
			i++
		} else {
			mergedParents[k] = bParent
			mergedReturnStates[k] = bStates[j]
			j++
		}
		k++
	}
	if i < len(aStates) {
		for p := i; p < len(aStates); p++ {
			mergedParents[k] = aParents[p]
			mergedReturnStates[k] = aStates[p]
			k++
		}
	} else {
		for p := j; p < len(bStates); p++ {
			mergedParents[k] = bParents[p]
			mergedReturnStates[k] = bStates[p]
			k++
		}
	}

	// Single merged element reduces directly to Singleton without allocating array slices.
	if k == 1 {
		return mergeCache.getOrCreateSingleton(mergedParents[0], mergedReturnStates[0])
	}
	mergedParents = mergedParents[:k]
	mergedReturnStates = mergedReturnStates[:k]

	// Check subset equality BEFORE allocating an ArrayPredictionContext.
	if a.pcType == PredictionContextArray && k == len(aStates) &&
		intSlicesEqual(mergedReturnStates, aStates) && pcSliceEqual(mergedParents, aParents) {
		if runtimeConfig.parserATNSimulatorTraceATNSim {
			fmt.Println("mergeArrays a=" + a.String() + ",b=" + b.String() + " -> a")
		}
		return a
	}
	if b.pcType == PredictionContextArray && k == len(bStates) &&
		intSlicesEqual(mergedReturnStates, bStates) && pcSliceEqual(mergedParents, bParents) {
		if runtimeConfig.parserATNSimulatorTraceATNSim {
			fmt.Println("mergeArrays a=" + a.String() + ",b=" + b.String() + " -> b")
		}
		return b
	}

	outParents := make([]*PredictionContext, k)
	copy(outParents, mergedParents)
	outStates := make([]int, k)
	copy(outStates, mergedReturnStates)
	combineCommonParents(&outParents)
	M := NewArrayPredictionContext(outParents, outStates)
	if runtimeConfig.parserATNSimulatorTraceATNSim {
		fmt.Println("mergeArrays a=" + a.String() + ",b=" + b.String() + " -> " + M.String())
	}
	return M
}

// Make pass over all M parents and merge any Equals() ones.
// Note that we pass a pointer to the slice as we want to modify it in place.
//
//goland:noinspection GoUnusedFunction
func combineCommonParents(parents *[]*PredictionContext) {
	ps := *parents
	n := len(ps)
	if n <= 1 {
		return
	}
	if n <= 8 {
		var memo [128]pcEqPair
		for i := 1; i < n; i++ {
			pi := ps[i]
			if pi == nil {
				continue
			}
			for j := 0; j < i; j++ {
				pj := ps[j]
				if pj == nil {
					continue
				}
				if pi == pj {
					break
				}
				if pi.cachedHash == pj.cachedHash && pcEquals(pi, pj, &memo) {
					ps[i] = pj
					break
				}
			}
		}
		return
	}
	byHash := make(map[int][]*PredictionContext, n)
	var memo [128]pcEqPair
	for i := 0; i < n; i++ {
		pi := ps[i]
		if pi == nil {
			continue
		}
		cands := byHash[pi.cachedHash]
		var match *PredictionContext
		for _, cand := range cands {
			if pi == cand || pcEquals(pi, cand, &memo) {
				match = cand
				break
			}
		}
		if match != nil {
			ps[i] = match
		} else {
			byHash[pi.cachedHash] = append(cands, pi)
		}
	}
}

func getCachedBasePredictionContext(context *PredictionContext, contextCache *PredictionContextCache, visited *VisitRecord) *PredictionContext {
	if context == nil || context.isEmpty() {
		return context
	}
	existing, present := visited.Get(context)
	if present {
		return existing
	}

	existing, present = contextCache.Get(context)
	if present {
		visited.Put(context, existing)
		return existing
	}
	n := context.length()
	var parents []*PredictionContext
	for i := 0; i < n; i++ {
		origParent := context.GetParent(i)
		parent := getCachedBasePredictionContext(origParent, contextCache, visited)
		if parents != nil || (parent != origParent && !parent.Equals(origParent)) {
			if parents == nil {
				parents = make([]*PredictionContext, n)
				for j := 0; j < i; j++ {
					parents[j] = context.GetParent(j)
				}
			}
			parents[i] = parent
		}
	}
	if parents == nil {
		cached := contextCache.add(context)
		visited.Put(context, cached)
		return cached
	}
	var updated *PredictionContext
	if len(parents) == 0 {
		updated = BasePredictionContextEMPTY
	} else if len(parents) == 1 {
		updated = SingletonBasePredictionContextCreate(parents[0], context.getReturnState(0))
	} else {
		updated = NewArrayPredictionContext(parents, context.GetReturnStates())
	}
	updated = contextCache.add(updated)
	visited.Put(updated, updated)
	visited.Put(context, updated)

	return updated
}
