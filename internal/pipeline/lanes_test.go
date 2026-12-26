package pipeline

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// places collects what a waiting run is told about the line ahead.
type places struct {
	mutex sync.Mutex
	told  []int
}

func (heard *places) moved(ahead int) {
	heard.mutex.Lock()
	defer heard.mutex.Unlock()
	heard.told = append(heard.told, ahead)
}

func (heard *places) all() []int {
	heard.mutex.Lock()
	defer heard.mutex.Unlock()
	return slices.Clone(heard.told)
}

// waitFor fails the test unless ready comes true soon.
func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestLanesAdmitInOrderOfArrival: a class admits up to its limit at once;
// later runs wait in the order they came, are told their place as it
// changes, and enter as slots are given back. Giving one back twice frees
// one slot.
func TestLanesAdmitInOrderOfArrival(t *testing.T) {
	lanes := NewLanes(map[string]int{ClassSandbox: 1})
	ctx := context.Background()
	never := func(int) { t.Error("a run that did not wait was told a place") }
	first, err := lanes.Enter(ctx, ClassSandbox, never)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	var orderMutex sync.Mutex
	heard := map[string]*places{"second": {}, "third": {}}
	leaves := make(chan func(), 2)
	for index, name := range []string{"second", "third"} {
		go func() {
			leave, err := lanes.Enter(ctx, ClassSandbox, heard[name].moved)
			if err != nil {
				t.Error(err)
			}
			orderMutex.Lock()
			order = append(order, name)
			orderMutex.Unlock()
			leaves <- leave
		}()
		waitFor(t, name+" to queue", func() bool { return lanes.Waiting(ClassSandbox) == index+1 })
	}
	first()
	first()
	second := <-leaves
	waitFor(t, "third to move up", func() bool { return slices.Equal(heard["third"].all(), []int{1, 0}) })
	if lanes.Waiting(ClassSandbox) != 1 {
		t.Fatalf("giving a slot back twice admitted two: %d waiting", lanes.Waiting(ClassSandbox))
	}
	second()
	(<-leaves)()
	if !slices.Equal(order, []string{"second", "third"}) || !slices.Equal(heard["second"].all(), []int{0}) {
		t.Fatalf("order %v, second heard %v", order, heard["second"].all())
	}
	if free, err := lanes.Enter(ctx, ClassSandbox, never); err != nil {
		t.Fatal(err)
	} else {
		free()
	}
}

// TestLanesLetAWaitingRunGiveUp: a run stopped while it waits leaves the
// line, those behind it move up, and it never takes a slot; a class no
// one named is an error, and no lanes at all limit nothing.
func TestLanesLetAWaitingRunGiveUp(t *testing.T) {
	lanes := NewLanes(map[string]int{ClassModel: 1})
	holding, err := lanes.Enter(context.Background(), ClassModel, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() {
		_, err := lanes.Enter(stopped, ClassModel, func(int) {})
		gaveUp <- err
	}()
	waitFor(t, "the first to queue", func() bool { return lanes.Waiting(ClassModel) == 1 })
	behind, admitted := &places{}, make(chan func(), 1)
	go func() {
		leave, _ := lanes.Enter(context.Background(), ClassModel, behind.moved)
		admitted <- leave
	}()
	waitFor(t, "the second to queue", func() bool { return lanes.Waiting(ClassModel) == 2 })
	stop()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped wait returned %v", err)
	}
	waitFor(t, "the one behind to move up", func() bool { return slices.Equal(behind.all(), []int{1, 0}) })
	holding()
	(<-admitted)()
	if lanes.Waiting(ClassModel) != 0 {
		t.Fatal("the line is not empty")
	}
	if _, err := lanes.Enter(context.Background(), "disk", func(int) {}); err == nil {
		t.Fatal("an unknown class was entered")
	}
	var none *Lanes
	if leave, err := none.Enter(context.Background(), ClassNetwork, nil); err != nil || none.Waiting(ClassNetwork) != 0 {
		t.Fatal(err)
	} else {
		leave()
	}
}

// TestLanesKeepClassesApart: many runs entering every class at once never
// hold more of one class than its limit, and a full class does not hold
// up another.
func TestLanesKeepClassesApart(t *testing.T) {
	limits := map[string]int{ClassNetwork: 4, ClassModel: 2, ClassSandbox: 1}
	lanes := NewLanes(limits)
	blocked, err := lanes.Enter(context.Background(), ClassSandbox, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	for class, limit := range limits {
		if class == ClassSandbox {
			continue
		}
		var held, most atomic.Int64
		for range 40 {
			running.Go(func() {
				leave, err := lanes.Enter(context.Background(), class, func(int) {})
				if err != nil {
					t.Error(err)
					return
				}
				now := held.Add(1)
				for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
				}
				time.Sleep(time.Millisecond)
				held.Add(-1)
				leave()
			})
		}
		running.Wait()
		if most.Load() > int64(limit) || most.Load() == 0 {
			t.Fatalf("%s held %d at once, limit %d", class, most.Load(), limit)
		}
	}
	blocked()
}

// TestQueuedStagesAreReportedAndTimedApart: a stage that waits is
// reported queued with its place, then running; its wait is measured as
// queue time, not as the stage's own.
func TestQueuedStagesAreReportedAndTimedApart(t *testing.T) {
	lanes := NewLanes(map[string]int{ClassSandbox: 1})
	holding, err := lanes.Enter(context.Background(), ClassSandbox, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	var seen []Step
	var seenMutex sync.Mutex
	timed, dependencies := measured(Dependencies{Lanes: lanes, Observer: Observer{Step: func(step Step) {
		seenMutex.Lock()
		defer seenMutex.Unlock()
		seen = append(seen, step)
	}}})
	entered := make(chan func(), 1)
	go func() {
		leave, err := dependencies.enter(context.Background(), ClassSandbox, StepValidate)
		if err != nil {
			t.Error(err)
		}
		entered <- leave
	}()
	waitFor(t, "the stage to queue", func() bool { return lanes.Waiting(ClassSandbox) == 1 })
	const waited = 30 * time.Millisecond
	time.Sleep(waited)
	holding()
	leave := <-entered
	dependencies.Observer.step(StepValidate, StateDone, "")
	leave()
	want := []Step{{StepValidate, StateQueued, "Waiting for a free sandbox: next in line"}, {StepValidate, StateRunning, ""}, {StepValidate, StateDone, ""}}
	if !slices.Equal(seen, want) {
		t.Fatalf("steps %+v", seen)
	}
	if timed.stages[queuedStage] < waited.Milliseconds() || timed.stages[StepValidate] >= waited.Milliseconds() {
		t.Fatalf("stage times %v", timed.stages)
	}
	if note := waitNote(ClassModel, 2); note != "Waiting for the model: 2 ahead" {
		t.Fatal(note)
	}
}
