package antlr

import (
	"sync"
	"testing"
	"unsafe"
)

func TestFlatATNEpsilonChainsPreserveObjectGraph(t *testing.T) {
	atn := NewATN(ATNTypeParser, 2)
	start := NewBasicBlockStartState()
	first, second, boundary := NewBasicState(), NewBasicState(), NewBasicState()
	loopA, loopB := NewBasicState(), NewBasicState()
	stop := NewRuleStopState()
	perfAddStates(atn, start, first, second, boundary, loopA, loopB, stop)
	start.AddTransition(NewEpsilonTransition(first, -1), -1)
	start.AddTransition(NewEpsilonTransition(loopA, -1), -1)
	first.AddTransition(NewEpsilonTransition(second, -1), -1)
	second.AddTransition(NewEpsilonTransition(boundary, -1), -1)
	boundary.AddTransition(NewEpsilonTransition(stop, 0), -1)
	loopA.AddTransition(NewEpsilonTransition(loopB, -1), -1)
	loopB.AddTransition(NewEpsilonTransition(loopA, -1), -1)

	atn.buildFlatATN()
	flat := atn.flat.Load()
	edges := flat.edges(int32(start.GetStateNumber()))
	if edges[0].target != int32(first.GetStateNumber()) || edges[0].arg2 != int32(boundary.GetStateNumber()) {
		t.Fatal("epsilon chain was not threaded up to the precedence return")
	}
	if edges[1].arg2 != int32(loopA.GetStateNumber()) || flat.flatStates[loopA.GetStateNumber()].flags&flatEpsilonCycle == 0 {
		t.Fatal("epsilon cycle was not detected")
	}
	if count := ATNTransitionCount(start); count != 2 || atn.flat.Load() != flat {
		t.Fatalf("counting %d transitions changed the flat ATN", count)
	}
	if original := start.GetTransitions()[0].getTarget(); original != first || atn.flat.Load() != nil {
		t.Fatal("exposing mutable transitions must preserve the original graph and invalidate its snapshot")
	}
}

func TestSharedContextPageGrowthAndClear(t *testing.T) {
	cache := NewPredictionContextCache()
	store := cache.scalarStore()
	a := &pcArena{}
	local := a.singleton(pcEmptyID, 123)
	store.mu.Lock()
	id := a.publishShared(store, local)
	store.mu.Unlock()
	context := NewBaseSingletonPredictionContext(BasePredictionContextEMPTY, 123)
	read := func() {
		arena := &pcArena{}
		for i := 0; i < 512; i++ {
			arena.reset()
			if got := arena.importShared(store, id); arena.returnState(got, 0) != 123 {
				t.Error("published context changed during directory growth")
				return
			}
		}
	}
	var readers sync.WaitGroup
	if unsafe.Sizeof(store.mu) != 0 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			read()
		}()
	} else {
		read()
	}
	store.mu.Lock()
	for i := 0; i < 5*scalarPageSize; i++ {
		a.publishShared(store, a.singleton(local, i))
	}
	store.mu.Unlock()
	readers.Wait()
	if got, ok := cache.Get(context); !ok || !got.Equals(context) {
		t.Fatal("public cache lookup did not find a published scalar context")
	}
	cache.Clear()
	if _, ok := cache.Get(context); ok || cache.scalarStore() == store {
		t.Fatal("clear did not replace the cache generation")
	}
	if got := store.materialize(id, make(map[pcID]*PredictionContext)); !got.Equals(context) {
		t.Fatal("clearing the cache invalidated an existing DFA context ID")
	}
}
