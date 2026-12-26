package parallel

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestEachBoundsAndOrders: never more than the limit run at once, every
// index runs once into its own slot, and the whole takes about a quarter
// of one-after-another at four at a time.
func TestEachBoundsAndOrders(t *testing.T) {
	const count, limit, each = 12, 4, 20 * time.Millisecond
	var running, most atomic.Int32
	results := make([]int, count)
	started := time.Now()
	Each(context.Background(), count, limit, func(index int) {
		now := running.Add(1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		time.Sleep(each)
		results[index] = index * index
		running.Add(-1)
	})
	if most.Load() > limit {
		t.Fatalf("%d ran at once, over the limit of %d", most.Load(), limit)
	}
	for index, result := range results {
		if result != index*index {
			t.Fatalf("slot %d holds %d", index, result)
		}
	}
	if took := time.Since(started); took > count*each*2/3 {
		t.Fatalf("it took %s: no faster than one after another (%s)", took, count*each)
	}
}

// TestEachStopsStartingWhenCancelled: once the context is done nothing
// more starts, and Each returns when what was running has ended.
func TestEachStopsStartingWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int32
	var once sync.Once
	done := make(chan struct{})
	go func() {
		Each(ctx, 100, 2, func(int) {
			started.Add(1)
			once.Do(cancel)
			<-ctx.Done()
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Each did not return after its context was cancelled")
	}
	if got := started.Load(); got > 2 {
		t.Fatalf("%d pieces started, though the first cancelled the rest", got)
	}
	var none atomic.Int32
	Each(ctx, 5, 2, func(int) { none.Add(1) })
	if none.Load() != 0 {
		t.Fatal("work started under a context already done")
	}
	Each(context.Background(), 0, 4, func(int) { t.Fatal("work for nothing") })
}
