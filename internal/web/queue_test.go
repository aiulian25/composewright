package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aiulian25/composewright/internal/pipeline"
)

// TestARunWaitsItsTurnForTheSandbox: with every sandbox taken and two
// other runs going, a third is accepted and says it is waiting and where
// in the line it is; Cancel takes it out of the line; a run left waiting
// starts by itself when a sandbox frees up, and its wait is not counted
// as its test.
func TestARunWaitsItsTurnForTheSandbox(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	response, page := harness.post("/new", url.Values{"source": {minifluxPath}, "engine": {pipeline.EngineRules}})
	status(t, response, http.StatusSeeOther, page)
	harness.waitForJob(response.Header.Get("Location"))
	response, page = harness.post("/projects/miniflux/review", url.Values{"trust": {"docker.io/miniflux/*"}})
	status(t, response, http.StatusSeeOther, page)
	lanes := harness.server.jobs.lanes
	var taken []func()
	for range pipeline.SandboxRuns {
		leave, err := lanes.Enter(context.Background(), pipeline.ClassSandbox, func(int) {})
		if err != nil {
			t.Fatal(err)
		}
		taken = append(taken, leave)
	}
	release := make(chan struct{})
	defer close(release)
	for _, name := range []string{"first", "second"} {
		if _, err := harness.server.jobs.start(jobGenerate, name, name, func(context.Context, *job) (string, *pipeline.Result, error) {
			<-release
			return "", nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	queue := func() string {
		t.Helper()
		response, page := harness.post("/projects/miniflux/validate", nil)
		status(t, response, http.StatusSeeOther, page)
		for deadline := time.Now().Add(10 * time.Second); lanes.Waiting(pipeline.ClassSandbox) != 1; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the third run did not queue")
			}
		}
		return response.Header.Get("Location")
	}
	location := queue()
	response, page = harness.get(location)
	status(t, response, http.StatusOK, page)
	for _, want := range []string{"Waiting to test miniflux", "Waiting for a free sandbox: next in line", "data-queued", "Sandbox idle · 1 waiting", "/cancel"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the waiting run's page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "Pull images and start") {
		t.Fatal("a waiting run is shown as starting")
	}
	response, page = harness.post(location+"/cancel", nil)
	status(t, response, http.StatusSeeOther, page)
	if stopped := harness.waitForJob(location); stopped.Failure != errStopped.Error() || lanes.Waiting(pipeline.ClassSandbox) != 0 {
		t.Fatalf("a cancelled wait: %q, %d still waiting", stopped.Failure, lanes.Waiting(pipeline.ClassSandbox))
	}
	location = queue()
	taken[0]()
	ran := harness.waitForJob(location)
	if ran.Failure != "" || ran.Steps[pipeline.StepValidate].State == pipeline.StateQueued || ran.Timings[pipeline.StepValidate].started.IsZero() {
		t.Fatalf("the waiting run did not test: %+v", ran)
	}
	taken[1]()
}

// TestAWaitIsNotTimedAsTheStep: a step's clock starts when it runs, not
// when it joins the line, and starts over if it has to wait again.
func TestAWaitIsNotTimedAsTheStep(t *testing.T) {
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	current := &job{timings: map[string]timing{}, now: func() time.Time { return clock }}
	at := func(seconds int, state string) timing {
		clock = time.Date(2026, 1, 1, 0, 0, seconds, 0, time.UTC)
		current.time(pipeline.Step{Name: pipeline.StepValidate, State: state})
		return current.timings[pipeline.StepValidate]
	}
	if waiting := at(0, pipeline.StateQueued); !waiting.started.IsZero() || !waiting.ended.IsZero() {
		t.Fatalf("a waiting step was timed: %+v", waiting)
	}
	at(40, pipeline.StateRunning)
	if done := at(45, pipeline.StateDone); done.ended.Sub(done.started) != 5*time.Second {
		t.Fatalf("the wait was counted: %+v", done)
	}
	at(50, pipeline.StateQueued)
	if again := at(70, pipeline.StateRunning); !again.ended.IsZero() || again.started.Second() != 10 {
		t.Fatalf("a second run kept the first one's end: %+v", again)
	}
}

// TestAQueuedStepIsShownWaiting: the pipeline page shows a step that
// waits in line with its place, keeps what the step does for when it
// starts, and times nothing yet.
func TestAQueuedStepIsShownWaiting(t *testing.T) {
	const note = "Waiting for a free network slot: 2 ahead"
	queued := snapshot{Steps: map[string]pipeline.Step{pipeline.StepFetch: {Name: pipeline.StepFetch, State: pipeline.StateQueued, Note: note}}}
	shown := steps(generationSteps, queued, nil)[0]
	if shown.State != pipeline.StateQueued || shown.Detail != note || shown.About == "" || shown.About == note || shown.Elapsed != "" {
		t.Fatalf("%+v", shown)
	}
}
