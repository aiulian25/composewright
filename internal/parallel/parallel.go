// Package parallel runs independent pieces of network work a few at a
// time.
package parallel

import (
	"context"
	"sync"
)

// Requests is how many independent requests run at once: enough to stop
// waiting for one answer after another, few enough to stay polite to a
// registry or a code host.
const Requests = 4

// Each runs work for every index below count, at most limit at a time,
// and returns once all that started have ended. Work for a lower index
// starts first. Once ctx is done no further work starts; what runs is
// left to notice ctx itself. Each piece writes to its own slot of the
// caller's results, so the order of the results never depends on timing.
func Each(ctx context.Context, count, limit int, work func(index int)) {
	slots := make(chan struct{}, max(limit, 1))
	var running sync.WaitGroup
	for index := range count {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			running.Wait()
			return
		}
		if ctx.Err() != nil {
			<-slots
			break
		}
		running.Add(1)
		go func() {
			defer running.Done()
			defer func() { <-slots }()
			work(index)
		}()
	}
	running.Wait()
}
