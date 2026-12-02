package antlr

import "testing"

func TestJPCMap2GrowthAndHashCollisions(t *testing.T) {
	cache := NewJPCMap2(ReachSetCollection, "test")
	root := BasePredictionContextEMPTY
	left := NewBaseSingletonPredictionContext(root, 3)
	right := NewBaseSingletonPredictionContext(root, 7)
	collision := NewBaseSingletonPredictionContext(root, 11)
	// Force two unequal context pairs into the same bucket.
	collision.cachedHash = left.cachedHash

	if value, found := cache.Get(left, right); found || value != nil {
		t.Fatal("unexpected hit in an empty merge cache")
	}
	if value, found := cache.Put(left, right, root); found || value != nil {
		t.Fatal("first insertion reported a previous value")
	}
	if value, found := cache.Put(collision, right, right); found || value != nil {
		t.Fatal("colliding context pair was treated as a duplicate")
	}
	equalLeft := NewBaseSingletonPredictionContext(root, 3)
	if value, found := cache.Put(equalLeft, right, left); !found || value != root {
		t.Fatal("equivalent context pair did not preserve its original value")
	}
	const count = 2048
	for i := 0; i < count; i++ {
		key := NewBaseSingletonPredictionContext(root, 100+i)
		cache.Put(key, right, key)
	}
	if cache.size != count+2 {
		t.Fatalf("wrong mapping count after growth: got %d, want %d", cache.size, count+2)
	}
	for i := 0; i < count; i++ {
		key := NewBaseSingletonPredictionContext(root, 100+i)
		if value, found := cache.Get(key, right); !found || !value.Equals(key) {
			t.Fatalf("missing context pair after growth at %d", i)
		}
	}
	if value, found := cache.Get(equalLeft, right); !found || value != root {
		t.Fatal("first colliding entry changed after growth")
	}
	if value, found := cache.Get(collision, right); !found || value != right {
		t.Fatal("second colliding entry changed after growth")
	}
}
