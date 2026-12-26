//go:build baseline

package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/aiulian25/composewright/internal/intake"
	"github.com/aiulian25/composewright/internal/store"
)

const (
	baselineRuns = 15
	// registryDelay stands in for the time one registry request takes on
	// a home connection, so the scenarios show how requests add up.
	registryDelay = 20 * time.Millisecond
)

// sample is one scenario's timings and what it allocated per run.
type sample struct {
	name      string
	durations []int64
	allocated uint64
}

// timeRuns runs work baselineRuns times after prepare, timing work alone.
func timeRuns(t *testing.T, name string, prepare func() func()) sample {
	t.Helper()
	result := sample{name: name}
	var before, after runtime.MemStats
	for range baselineRuns {
		work := prepare()
		runtime.ReadMemStats(&before)
		started := time.Now()
		work()
		result.durations = append(result.durations, time.Since(started).Microseconds())
		runtime.ReadMemStats(&after)
		result.allocated += after.TotalAlloc - before.TotalAlloc
	}
	slices.Sort(result.durations)
	result.allocated /= baselineRuns
	return result
}

func report(t *testing.T, samples []sample) {
	t.Helper()
	t.Logf("%-46s %10s %10s %12s", "scenario", "p50", "p95", "alloc/run")
	for _, each := range samples {
		t.Logf("%-46s %8.1fms %8.1fms %10.1fMB", each.name, float64(Percentile(each.durations, median))/1000,
			float64(Percentile(each.durations, slowest))/1000, float64(each.allocated)/(1<<20))
	}
}

func mustGenerate(t *testing.T, dependencies Dependencies, options Options) {
	t.Helper()
	if _, err := Generate(context.Background(), dependencies, options); err != nil {
		t.Fatal(err)
	}
}

// TestBaselineImports times a first import of a small, a multi-service
// and a large repository, and an unchanged regeneration of each.
func TestBaselineImports(t *testing.T) {
	var samples []sample
	for _, slug := range []string{"miniflux", "immich", "home-assistant"} {
		source := filepath.Join("..", "..", "testdata", "corpus", slug, "files")
		options := Options{Source: source, Name: "baseline", StopAfter: StageRender}
		samples = append(samples, timeRuns(t, "cold import: "+slug, func() func() {
			dependencies := testDependencies(t, &scriptedDocker{})
			return func() { mustGenerate(t, dependencies, options) }
		}))
		warm := testDependencies(t, &scriptedDocker{})
		warm.Intake = intake.Open(filepath.Join(t.TempDir(), "cache"))
		mustGenerate(t, warm, options)
		samples = append(samples, timeRuns(t, "unchanged regeneration: "+slug, func() func() {
			return func() { mustGenerate(t, warm, options) }
		}))
	}
	report(t, samples)
}

// TestBaselineImageStacks times a generation of stacks of one, four and
// eight images against a registry that takes registryDelay a request,
// with nothing cached and with every image cached.
func TestBaselineImageStacks(t *testing.T) {
	var samples []sample
	for _, count := range []int{1, 4, 8} {
		directory := t.TempDir()
		compose := "services:\n"
		for index := range count {
			compose += fmt.Sprintf("  app%d:\n    image: docker.io/example/app%d:1.0\n    ports: [\"%d:80\"]\n", index, index, 8080+index)
		}
		if err := os.WriteFile(filepath.Join(directory, "compose.yaml"), []byte(compose), 0o600); err != nil {
			t.Fatal(err)
		}
		options := Options{Source: directory, Name: "stack", StopAfter: StageRender, AllowRegistries: []string{"docker.io/example/*"}}
		prepare := func() Dependencies {
			dependencies := testDependencies(t, &scriptedDocker{})
			mirror, inspector := newMirrorRegistry(t, dependencies.Workspace.Store)
			for index := range count {
				mirror.push(fmt.Sprintf("example/app%d", index), "1.0")
			}
			mirror.askedMutex.Lock()
			mirror.delay = registryDelay
			mirror.askedMutex.Unlock()
			dependencies.Inspector = inspector
			return dependencies
		}
		samples = append(samples, timeRuns(t, fmt.Sprintf("%d images, nothing cached", count), func() func() {
			dependencies := prepare()
			return func() { mustGenerate(t, dependencies, options) }
		}))
		cached := prepare()
		mustGenerate(t, cached, options)
		samples = append(samples, timeRuns(t, fmt.Sprintf("%d images, all cached", count), func() func() {
			return func() { mustGenerate(t, cached, options) }
		}))
	}
	report(t, samples)
}

// TestBaselineHistory times listing projects and loading one as projects
// and their versions grow.
func TestBaselineHistory(t *testing.T) {
	ctx := context.Background()
	var samples []sample
	for _, size := range []struct{ projects, versions int }{{10, 5}, {100, 5}, {500, 5}, {10, 200}} {
		dependencies := testDependencies(t, &scriptedDocker{})
		mustGenerate(t, dependencies, Options{Source: minifluxFiles, Name: "seed", StopAfter: StageRender})
		seed := load(t, dependencies, "seed")
		database := dependencies.Workspace.Store
		for index := range size.projects {
			project, err := database.SaveProject(ctx, store.Project{Name: fmt.Sprintf("app-%d", index), Slug: fmt.Sprintf("app-%d", index), Status: store.StatusGenerated})
			if err != nil {
				t.Fatal(err)
			}
			for range size.versions {
				generation := seed.Generation
				generation.ProjectID = project.ID
				if _, err := database.AddGeneration(ctx, generation, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
		label := fmt.Sprintf("%d projects x %d versions", size.projects, size.versions)
		samples = append(samples, timeRuns(t, "list projects: "+label, func() func() {
			return func() {
				if _, err := database.ListProjects(ctx); err != nil {
					t.Fatal(err)
				}
			}
		}))
		samples = append(samples, timeRuns(t, "load one project: "+label, func() func() {
			return func() {
				if _, err := Load(ctx, dependencies.Workspace, "app-0"); err != nil {
					t.Fatal(err)
				}
			}
		}))
		project, err := database.FindProject(ctx, "app-0")
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, timeRuns(t, "a page of one project's history: "+label, func() func() {
			return func() {
				if _, _, err := database.GenerationSummaries(ctx, project.ID, store.HistoryPage, 0); err != nil {
					t.Fatal(err)
				}
			}
		}))
	}
	report(t, samples)
}
