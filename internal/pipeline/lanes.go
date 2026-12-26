package pipeline

import (
	"context"
	"fmt"
	"sync"
)

// Resource classes a run's stages wait in line for, each with its own
// limit: more intake at once never means more sandboxes or model requests.
const (
	ClassNetwork = "network"
	ClassModel   = "model"
	ClassSandbox = "sandbox"

	// NetworkRuns, ModelRuns and SandboxRuns are how many runs may use
	// each class at once.
	NetworkRuns = 4
	ModelRuns   = 2
	SandboxRuns = 2

	nextInLine  = "Waiting for %s: next in line"
	runsAhead   = "Waiting for %s: %d ahead"
	laneUnknown = "no resource class %q"
)

// classNames say what a waiting run waits for.
var classNames = map[string]string{ClassNetwork: "a free network slot", ClassModel: "the model", ClassSandbox: "a free sandbox"}

// Lanes shares limited resources between the runs of one process: a stage
// enters its class, waiting in arrival order when the class is full, and
// leaves when it is done. A nil *Lanes limits nothing, as one CLI run
// needs.
type Lanes struct {
	mutex sync.Mutex
	lanes map[string]*lane
}

type lane struct {
	limit   int
	held    int
	waiting []*waiter
}

type waiter struct {
	admitted chan struct{}
	moved    func(ahead int)
}

// NewLanes gives each class its limit.
func NewLanes(limits map[string]int) *Lanes {
	lanes := &Lanes{lanes: map[string]*lane{}}
	for class, limit := range limits {
		lanes.lanes[class] = &lane{limit: max(limit, 1)}
	}
	return lanes
}

// DefaultLanes are the limits a server runs with.
func DefaultLanes() *Lanes {
	return NewLanes(map[string]int{ClassNetwork: NetworkRuns, ClassModel: ModelRuns, ClassSandbox: SandboxRuns})
}

// Enter takes a slot of class and returns what gives it back. While the
// class is full it waits, telling moved how many wait ahead, at once and
// each time that changes; a ctx that ends first gives the place up.
func (lanes *Lanes) Enter(ctx context.Context, class string, moved func(ahead int)) (leave func(), err error) {
	if lanes == nil {
		return func() {}, nil
	}
	lanes.mutex.Lock()
	entered, known := lanes.lanes[class]
	if !known {
		lanes.mutex.Unlock()
		return nil, fmt.Errorf(laneUnknown, class)
	}
	leave = lanes.leaver(entered)
	if entered.held < entered.limit && len(entered.waiting) == 0 {
		entered.held++
		lanes.mutex.Unlock()
		return leave, ctx.Err()
	}
	queued := &waiter{admitted: make(chan struct{}), moved: moved}
	entered.waiting = append(entered.waiting, queued)
	// Told under the lock, so no waiter hears its places out of order;
	// moved must not enter or leave a lane.
	queued.moved(len(entered.waiting) - 1)
	lanes.mutex.Unlock()
	select {
	case <-queued.admitted:
		return leave, nil
	case <-ctx.Done():
	}
	lanes.mutex.Lock()
	select {
	case <-queued.admitted:
		// Admitted as ctx ended: the slot goes straight back.
		lanes.mutex.Unlock()
		leave()
	default:
		entered.drop(queued)
		lanes.mutex.Unlock()
	}
	return nil, ctx.Err()
}

// leaver gives a slot back once, however often it is called, and admits
// whoever waited longest.
func (lanes *Lanes) leaver(left *lane) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			lanes.mutex.Lock()
			defer lanes.mutex.Unlock()
			left.held--
			left.admit()
		})
	}
}

// Waiting is how many runs wait for a class.
func (lanes *Lanes) Waiting(class string) int {
	if lanes == nil {
		return 0
	}
	lanes.mutex.Lock()
	defer lanes.mutex.Unlock()
	if entered, known := lanes.lanes[class]; known {
		return len(entered.waiting)
	}
	return 0
}

func (entered *lane) admit() {
	for entered.held < entered.limit && len(entered.waiting) > 0 {
		entered.held++
		close(entered.waiting[0].admitted)
		entered.waiting = entered.waiting[1:]
	}
	entered.tell()
}

func (entered *lane) drop(gone *waiter) {
	for index, queued := range entered.waiting {
		if queued == gone {
			entered.waiting = append(entered.waiting[:index], entered.waiting[index+1:]...)
			break
		}
	}
	entered.tell()
}

func (entered *lane) tell() {
	for index, queued := range entered.waiting {
		queued.moved(index)
	}
}

// waitNote says how long the line ahead is.
func waitNote(class string, ahead int) string {
	if ahead == 0 {
		return fmt.Sprintf(nextInLine, classNames[class])
	}
	return fmt.Sprintf(runsAhead, classNames[class], ahead)
}

// enter takes a slot of class for a stage, reporting the stage as queued
// while it waits and as running again once a wait is over: a stage that
// was already running, as a repair is, would otherwise stay queued.
func (dependencies Dependencies) enter(ctx context.Context, class, stage string) (leave func(), err error) {
	waited := false
	leave, err = dependencies.Lanes.Enter(ctx, class, func(ahead int) {
		waited = true
		dependencies.Observer.step(stage, StateQueued, waitNote(class, ahead))
	})
	if waited && err == nil {
		dependencies.Observer.step(stage, StateRunning, "")
	}
	return leave, err
}
