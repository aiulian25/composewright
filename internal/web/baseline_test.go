//go:build baseline

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/aiulian25/composewright/internal/pipeline"
	"github.com/aiulian25/composewright/internal/store"
)

const (
	navigationRuns = 15
	slowRuns       = 3
	dockerQuick    = 5 * time.Millisecond
	dockerSlow     = time.Second
)

// pageTimes fetches path runs times, with before run ahead of each fetch,
// and returns the sorted times in microseconds.
func pageTimes(harness *harness, path string, runs int, before func()) []int64 {
	harness.t.Helper()
	durations := make([]int64, 0, runs)
	for range runs {
		if before != nil {
			before()
		}
		started := time.Now()
		response, page := harness.get(path)
		durations = append(durations, time.Since(started).Microseconds())
		status(harness.t, response, http.StatusOK, page)
	}
	slices.Sort(durations)
	return durations
}

func logTimes(t *testing.T, name string, durations []int64) {
	t.Helper()
	t.Logf("%-58s %8.1fms %8.1fms", name, float64(pipeline.Percentile(durations, 0.50))/1000, float64(pipeline.Percentile(durations, 0.95))/1000)
}

// TestBaselineNavigation times a signed-in page while Docker's status is
// cached, and when the cache has run out with Docker answering quickly,
// slowly and not at all.
func TestBaselineNavigation(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	t.Logf("%-58s %10s %10s", "scenario", "p50", "p95")
	answers := func(after time.Duration) {
		harness.server.status.check = func(ctx context.Context) dockerState {
			select {
			case <-time.After(after):
			case <-ctx.Done():
			}
			return dockerState{Text: "Docker test", Tone: toneOk}
		}
	}
	expire := func() { harness.clock.advance(2 * statusRefresh) }
	answers(dockerQuick)
	harness.server.status.checkNow(context.Background())
	logTimes(t, "home, Docker status cached", pageTimes(harness, "/", navigationRuns, nil))
	logTimes(t, "home, status expired, Docker answers in 5 ms", pageTimes(harness, "/", navigationRuns, expire))
	answers(dockerSlow)
	logTimes(t, "home, status expired, Docker answers in 1 s", pageTimes(harness, "/", slowRuns, expire))
	answers(statusTimeout)
	logTimes(t, "home, status expired, Docker unavailable (3 s timeout)", pageTimes(harness, "/", slowRuns, expire))
}

// TestBaselineProjectPages times the projects list and one project's
// pages as projects and their versions grow.
func TestBaselineProjectPages(t *testing.T) {
	t.Logf("%-58s %10s %10s", "scenario", "p50", "p95")
	for _, size := range []struct{ projects, versions int }{{10, 5}, {100, 5}, {300, 5}, {10, 200}} {
		harness := newHarness(t)
		harness.signUp()
		response, page := harness.post("/new", url.Values{"source": {minifluxPath}, "engine": {pipeline.EngineRules}, "test": {skipTest}})
		status(t, response, http.StatusSeeOther, page)
		if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
			t.Fatal(job.Failure)
		}
		ctx, database := context.Background(), harness.server.workspace().Store
		seed, err := pipeline.Load(ctx, harness.server.workspace(), "miniflux")
		if err != nil {
			t.Fatal(err)
		}
		for index := 1; index < size.projects; index++ {
			project, err := database.SaveProject(ctx, store.Project{Name: fmt.Sprintf("app-%d", index), Slug: fmt.Sprintf("app-%d", index), Status: store.StatusGenerated})
			if err != nil {
				t.Fatal(err)
			}
			generation := seed.Generation
			generation.ProjectID = project.ID
			if _, err := database.AddGeneration(ctx, generation, nil); err != nil {
				t.Fatal(err)
			}
		}
		for range size.versions - 1 {
			if _, err := database.AddGeneration(ctx, seed.Generation, nil); err != nil {
				t.Fatal(err)
			}
		}
		label := fmt.Sprintf("%d projects, %d versions of the one opened", size.projects, size.versions)
		for _, path := range []string{"/projects", "/projects/miniflux/review", "/projects/miniflux/files"} {
			logTimes(t, path+": "+label, pageTimes(harness, path, navigationRuns, nil))
		}
	}
}
