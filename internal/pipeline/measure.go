package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/aiulian25/composewright/internal/netguard"
	"github.com/aiulian25/composewright/internal/store"
)

// The kinds of run that are measured.
const (
	RunGenerate = "generate"
	RunRevise   = "revise"
	RunValidate = "validate"

	measurementsRead = 2000
	median           = 0.50
	slowest          = 0.95
	totalStage       = "total"
	// queuedStage is the time a run's stages waited for a resource.
	queuedStage = "queued"
)

// Measurement is what one run cost: how long each stage took, what was
// asked of code hosts, registries and a model, and what the image cache
// saved. It counts and times only: no address, file, variable or secret
// is in it.
type Measurement struct {
	Kind   string `json:"kind"`
	Engine string `json:"engine,omitempty"`
	// Stopped is true for a run that ended early: an error, or a question
	// for the person.
	Stopped bool  `json:"stopped,omitempty"`
	TotalMS int64 `json:"total_ms"`
	// StagesMS are the stages' durations in milliseconds, by step name.
	StagesMS map[string]int64 `json:"stages_ms"`
	// Requests are the requests sent and the bytes read back, by purpose:
	// scm, registry and llm.
	Requests         map[netguard.Purpose]netguard.Usage `json:"requests,omitempty"`
	ImageCacheHits   int64                               `json:"image_cache_hits,omitempty"`
	ImageCacheMisses int64                               `json:"image_cache_misses,omitempty"`
	ModelCalls       int64                               `json:"model_calls,omitempty"`
	InputTokens      int64                               `json:"input_tokens,omitempty"`
	OutputTokens     int64                               `json:"output_tokens,omitempty"`
}

// counters are a run's dependencies' running totals at one moment; a
// measurement is the difference between two of them, as one set of
// dependencies may serve several runs.
type counters struct {
	requests               map[netguard.Purpose]netguard.Usage
	cacheHits, cacheMisses int64
	calls, inputs, outputs int64
}

func countersOf(dependencies Dependencies) counters {
	var counted counters
	if dependencies.Guard != nil {
		counted.requests = dependencies.Guard.Usage()
	}
	if dependencies.Inspector != nil {
		counted.cacheHits, counted.cacheMisses = dependencies.Inspector.CacheUse()
	}
	if dependencies.Assistant != nil {
		counted.calls, counted.inputs, counted.outputs = dependencies.Assistant.Use()
	}
	return counted
}

// meter times a run's stages as its observer is told of them.
type meter struct {
	mutex   sync.Mutex
	started time.Time
	before  counters
	running map[string]time.Time
	// queued is when each stage began waiting for a resource other runs
	// held; that time is counted apart from the stage's own.
	queued map[string]time.Time
	stages map[string]int64
}

// measured starts a meter for a run and returns the dependencies to run
// it with: their observer also feeds the meter.
func measured(dependencies Dependencies) (*meter, Dependencies) {
	timed := &meter{started: time.Now(), before: countersOf(dependencies), running: map[string]time.Time{}, queued: map[string]time.Time{}, stages: map[string]int64{}}
	forward := dependencies.Observer.Step
	dependencies.Observer.Step = func(step Step) {
		timed.step(step)
		if forward != nil {
			forward(step)
		}
	}
	return timed, dependencies
}

// step starts a stage's clock when it begins and adds its time when it
// ends; a stage run more than once, as a repair's test is, adds up.
func (timed *meter) step(step Step) {
	timed.mutex.Lock()
	defer timed.mutex.Unlock()
	if _, waiting := timed.queued[step.Name]; step.State == StateQueued && !waiting {
		timed.queued[step.Name] = time.Now()
	}
	if step.State == StateQueued {
		return
	}
	if began, waited := timed.queued[step.Name]; waited {
		timed.stages[queuedStage] += time.Since(began).Milliseconds()
		delete(timed.queued, step.Name)
	}
	if step.State == StateRunning {
		timed.running[step.Name] = time.Now()
		return
	}
	if began, running := timed.running[step.Name]; running {
		timed.stages[step.Name] += time.Since(began).Milliseconds()
		delete(timed.running, step.Name)
	}
}

// record stores what the run cost. A run without a workspace, such as
// gen --stop-after facts, is not stored; a failure to store never fails
// the run it measured.
func (timed *meter) record(ctx context.Context, dependencies Dependencies, kind, engine, project string, err error) {
	if dependencies.Workspace == nil {
		return
	}
	timed.mutex.Lock()
	measurement := Measurement{Kind: kind, Engine: engine, Stopped: err != nil, TotalMS: time.Since(timed.started).Milliseconds(), StagesMS: timed.stages}
	timed.mutex.Unlock()
	after := countersOf(dependencies)
	measurement.ImageCacheHits, measurement.ImageCacheMisses = after.cacheHits-timed.before.cacheHits, after.cacheMisses-timed.before.cacheMisses
	measurement.ModelCalls, measurement.InputTokens = after.calls-timed.before.calls, after.inputs-timed.before.inputs
	measurement.OutputTokens = after.outputs - timed.before.outputs
	for purpose, usage := range after.requests {
		earlier := timed.before.requests[purpose]
		spent := netguard.Usage{Requests: usage.Requests - earlier.Requests, Bytes: usage.Bytes - earlier.Bytes}
		if spent.Requests == 0 {
			continue
		}
		if measurement.Requests == nil {
			measurement.Requests = map[netguard.Purpose]netguard.Usage{}
		}
		measurement.Requests[purpose] = spent
	}
	encoded, encodeErr := json.Marshal(measurement)
	if encodeErr != nil {
		return
	}
	// The run's own context may be over; its measurement is still worth
	// keeping.
	storeCtx := context.WithoutCancel(ctx)
	_ = dependencies.Workspace.Store.AddMeasurement(storeCtx, store.Measurement{Project: project, Kind: kind, Summary: string(encoded)})
}

// StageStats are one stage's durations over the runs of one kind.
type StageStats struct {
	Kind  string `json:"kind"`
	Stage string `json:"stage"`
	Runs  int    `json:"runs"`
	P50MS int64  `json:"p50_ms"`
	P95MS int64  `json:"p95_ms"`
	MaxMS int64  `json:"max_ms"`
}

// Stats summarises the stored measurements: for each kind of run, the
// median, the 95th percentile and the longest of the whole run and of
// each stage, newest runs first read.
func Stats(ctx context.Context, database *store.Store) ([]StageStats, error) {
	rows, err := database.Measurements(ctx, measurementsRead)
	if err != nil {
		return nil, err
	}
	durations := map[[2]string][]int64{}
	for _, row := range rows {
		var measurement Measurement
		if json.Unmarshal([]byte(row.Summary), &measurement) != nil {
			continue
		}
		durations[[2]string{row.Kind, totalStage}] = append(durations[[2]string{row.Kind, totalStage}], measurement.TotalMS)
		for stage, spent := range measurement.StagesMS {
			durations[[2]string{row.Kind, stage}] = append(durations[[2]string{row.Kind, stage}], spent)
		}
	}
	stats := make([]StageStats, 0, len(durations))
	for key, values := range durations {
		slices.Sort(values)
		stats = append(stats, StageStats{Kind: key[0], Stage: key[1], Runs: len(values), P50MS: Percentile(values, median), P95MS: Percentile(values, slowest),
			MaxMS: values[len(values)-1]})
	}
	slices.SortFunc(stats, func(first, second StageStats) int {
		return cmp.Or(cmp.Compare(first.Kind, second.Kind), cmp.Compare(stageOrder(first.Stage), stageOrder(second.Stage)), cmp.Compare(first.Stage, second.Stage))
	})
	return stats, nil
}

// stageOrder lists the whole run first, then the stages as a run goes
// through them.
func stageOrder(stage string) int {
	return slices.Index([]string{totalStage, queuedStage, StepFetch, StepExtract, StepPlan, StepImages, StepModel, StepPolicy, StepRender, StepValidate, StepRepair}, stage)
}

// Percentile is the value below which share of sorted lies, by the
// nearest rank; 0 for none.
func Percentile(sorted []int64, share float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(float64(len(sorted))*share)) - 1
	return sorted[min(max(rank, 0), len(sorted)-1)]
}
