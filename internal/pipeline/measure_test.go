package pipeline

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/store"
)

// TestRunsAreMeasured: a generation, a revision and a test run each leave
// one compact summary with their stage times and counts and nothing of
// the project's content; a question for the person is kept as a stopped
// run; the summaries give percentiles by kind and stage.
func TestRunsAreMeasured(t *testing.T) {
	ctx := context.Background()
	dependencies := testDependencies(t, &scriptedDocker{states: []string{healthy}})
	generated(t, dependencies)
	stored := load(t, dependencies, "miniflux")
	if _, err := Revise(ctx, dependencies, "miniflux", Revision{ExposeVia: stored.Options.ExposeVia, Networks: stored.Options.Networks,
		AllowRegistries: []string{"docker.io/miniflux/*"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Revalidate(ctx, dependencies, "miniflux"); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(ctx, dependencies, Options{Source: monorepo(t), AskDeployment: true}); err == nil {
		t.Fatal("the ambiguous repository was not asked about")
	}
	rows, err := dependencies.Workspace.Store.Measurements(ctx, 10)
	if err != nil || len(rows) != 4 {
		t.Fatalf("%d measurements, %v", len(rows), err)
	}
	kinds := make([]string, 0, len(rows))
	for _, row := range rows {
		kinds = append(kinds, row.Kind)
		var measurement Measurement
		if err := json.Unmarshal([]byte(row.Summary), &measurement); err != nil || measurement.Kind != row.Kind || measurement.TotalMS < 0 {
			t.Fatalf("summary %s: %v", row.Summary, err)
		}
		for _, secret := range []string{"POSTGRES_PASSWORD", "ADMIN_PASSWORD", "miniflux/miniflux", stored.Values["POSTGRES_PASSWORD"]} {
			if secret != "" && strings.Contains(row.Summary, secret) {
				t.Fatalf("a measurement holds %q: %s", secret, row.Summary)
			}
		}
	}
	if !slices.Equal(kinds, []string{RunGenerate, RunValidate, RunRevise, RunGenerate}) {
		t.Fatalf("kinds, newest first: %v", kinds)
	}
	var asked, first, tested Measurement
	_ = json.Unmarshal([]byte(rows[0].Summary), &asked)
	_ = json.Unmarshal([]byte(rows[3].Summary), &first)
	_ = json.Unmarshal([]byte(rows[1].Summary), &tested)
	if !asked.Stopped || rows[0].Project != "" || first.Stopped || rows[3].Project != "miniflux" {
		t.Fatalf("stopped %v for %q, first stopped %v for %q", asked.Stopped, rows[0].Project, first.Stopped, rows[3].Project)
	}
	for _, stage := range []string{StepFetch, StepExtract, StepPlan, StepRender} {
		if _, timed := first.StagesMS[stage]; !timed {
			t.Errorf("the generation has no time for %s: %v", stage, first.StagesMS)
		}
	}
	if _, timed := tested.StagesMS[StepValidate]; !timed {
		t.Errorf("the test run has no time for its validation: %v", tested.StagesMS)
	}
	stats, err := Stats(ctx, dependencies.Workspace.Store)
	if err != nil || len(stats) == 0 || stats[0].Kind != RunGenerate || stats[0].Stage != totalStage || stats[0].Runs != 2 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
}

// TestPercentile: the nearest rank of a sorted list.
func TestPercentile(t *testing.T) {
	values := []int64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100}
	cases := map[float64]int64{0.50: 50, 0.95: 100, 0.10: 10, 1.0: 100, 0: 10}
	for share, want := range cases {
		if got := Percentile(values, share); got != want {
			t.Errorf("Percentile(%v) = %d, want %d", share, got, want)
		}
	}
	if Percentile(nil, 0.5) != 0 || Percentile([]int64{7}, 0.95) != 7 {
		t.Error("an empty or single list")
	}
}

// TestMeasurementsAreBounded: the newest summaries are kept and read
// newest first.
func TestMeasurementsAreBounded(t *testing.T) {
	ctx := context.Background()
	dependencies := testDependencies(t, &scriptedDocker{})
	database := dependencies.Workspace.Store
	for _, kind := range []string{"a", "b", "c"} {
		if err := database.AddMeasurement(ctx, store.Measurement{Kind: kind, Summary: "{}"}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := database.Measurements(ctx, 2)
	if err != nil || len(rows) != 2 || rows[0].Kind != "c" || rows[1].Kind != "b" {
		t.Fatalf("the newest two: %+v %v", rows, err)
	}
}
