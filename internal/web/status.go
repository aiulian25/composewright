package web

import (
	"context"
	"sync"
	"time"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/sandbox"
)

const (
	statusRefresh    = time.Minute
	statusTimeout    = 3 * time.Second
	dockerPrefix     = "Docker "
	dockerMissing    = "Docker not found"
	dockerChecking   = "Docker: checking"
	checkedAgo       = "Checked %s ago."
	sandboxWaiting   = " · %d waiting"
	agePrecision     = time.Second
	cliMissingFix    = "The docker CLI was not found: install Docker Engine with the compose plugin, or set docker.cli_path."
	gVisorText       = ", gVisor"
	runscMissingText = ", no gVisor"
	runscMissingFix  = "The sandbox tier is runsc, but this daemon has no runsc runtime: install gVisor on the host (composewright doctor --setup-runsc shows how)."
)

var providerNames = map[string]string{
	config.ProviderAnthropic:        "Anthropic",
	config.ProviderOpenAICompatible: "OpenAI-compatible",
	config.ProviderOllama:           "Ollama",
}

// dockerState is what the status bar says about Docker, and when Docker
// cannot be used, what to change.
type dockerState struct {
	Text string
	Tone string
	Fix  string
}

// statusCache answers what Docker's state was when last checked, at once,
// and checks again in the background when that is a minute old: no page
// waits for Docker. One check runs at a time. A check begun before the
// settings changed keeps nothing, and another follows it.
type statusCache struct {
	now   func() time.Time
	check func(context.Context) dockerState
	mutex sync.Mutex
	// known is false until a check has answered since the last forget.
	known   bool
	checked time.Time
	state   dockerState
	// forgets counts forget calls, so a check that began before one does
	// not store a state from the old settings.
	forgets uint64
	// refreshing is closed when the check in flight ends; nil when none
	// runs.
	refreshing chan struct{}
}

func newStatusCache(server *Server) *statusCache {
	return &statusCache{now: server.options.Now, check: server.dockerStatus}
}

// forget drops what is known, after Settings changed, and has Docker
// checked again.
func (cache *statusCache) forget() {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	cache.known = false
	cache.forgets++
	cache.refresh()
}

// docker is Docker's state as last checked and how long ago that was,
// without waiting: before any check has answered it says one is running.
// A state a minute old starts a check behind the page.
func (cache *statusCache) docker() (dockerState, time.Duration) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if !cache.known {
		cache.refresh()
		return dockerState{Text: dockerChecking, Tone: toneNeutral}, 0
	}
	age := cache.now().Sub(cache.checked)
	if age >= statusRefresh {
		cache.refresh()
	}
	return cache.state, age
}

// refresh starts a check unless one runs. The caller holds the lock.
func (cache *statusCache) refresh() {
	if cache.refreshing != nil {
		return
	}
	done := make(chan struct{})
	cache.refreshing = done
	go func() {
		defer close(done)
		for !cache.checkOnce(context.Background()) {
		}
		cache.mutex.Lock()
		cache.refreshing = nil
		cache.mutex.Unlock()
	}()
}

// checkOnce asks Docker and keeps the answer, unless the settings changed
// meanwhile: then it reports false and keeps nothing.
func (cache *statusCache) checkOnce(ctx context.Context) bool {
	cache.mutex.Lock()
	forgets := cache.forgets
	cache.mutex.Unlock()
	state := cache.check(ctx)
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if cache.forgets != forgets {
		return false
	}
	cache.known, cache.checked, cache.state = true, cache.now(), state
	return true
}

// checkNow asks Docker while the caller waits, for a person who asked for
// a check, and returns what it said.
func (cache *statusCache) checkNow(ctx context.Context) dockerState {
	for !cache.checkOnce(ctx) && ctx.Err() == nil {
	}
	state, _ := cache.docker()
	return state
}

func (server *Server) dockerStatus(ctx context.Context) dockerState {
	runner, err := sandbox.FromConfig(server.config(), server.paths().ProjectsDir())
	if err != nil {
		return dockerState{Text: dockerMissing, Tone: toneDanger, Fix: cliMissingFix}
	}
	checkCtx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	environment, err := runner.Info(checkCtx)
	if err != nil {
		problem := sandbox.Diagnose(sandbox.DockerHost(server.config().Docker.Host))
		return dockerState{Text: problem.Status, Tone: toneDanger, Fix: problem.Fix}
	}
	return daemonState(environment)
}

// daemonState is what the status bar says about a reachable daemon.
func daemonState(environment sandbox.Environment) dockerState {
	if environment.MissingRuntime() != nil {
		return dockerState{Text: dockerPrefix + environment.EngineVersion + runscMissingText, Tone: toneDanger, Fix: runscMissingFix}
	}
	state := dockerState{Text: dockerPrefix + environment.EngineVersion + ", rootful", Tone: toneWarn}
	if environment.Rootless {
		state = dockerState{Text: dockerPrefix + environment.EngineVersion + ", rootless", Tone: toneOk}
	}
	if environment.Tier == config.SandboxTierRunsc {
		state.Text += gVisorText
	}
	return state
}
