package pipeline

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/ir"
)

// TestOutcomeReadsTheStoredCompose: what a stack mounts, joins and
// publishes is read from its compose.yaml as stored, so the Result page
// says exactly what starting it gives.
func TestOutcomeReadsTheStoredCompose(t *testing.T) {
	ctx := context.Background()
	dependencies := testDependencies(t, &scriptedDocker{})
	dependencies.Config.Profile.Storage.BasePath = "/srv/docker"
	dependencies.Config.Profile.Networks = []config.ProfileNetwork{{Name: "npm_default", Kind: "proxy", Provider: "npm", Default: true, Domain: "apps.example.com"}}
	request := ir.Need{Capability: ir.NeedBindMount, Service: "app", Detail: "/mnt/media"}
	options := Options{Source: mediaServer(t), Name: "player", Storage: "bind", AllowNeeds: []string{request.Grant()},
		Mounts: map[string]MountChoice{"db:/var/lib/postgresql/data": {Storage: ir.MountNamed}, "app:/media": {Storage: ir.MountHostPath, Source: "/mnt/media"}}}
	if _, err := Generate(ctx, dependencies, options); err != nil {
		t.Fatal(err)
	}
	outcome, err := load(t, dependencies, "player").Outcome(ctx, dependencies.Config.Profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/srv/docker/player/config → app:/config", "/mnt/media → app:/media (read-only)", "named volume db → db:/var/lib/postgresql/data"} {
		if !slices.Contains(outcome.Mounts, want) {
			t.Errorf("mounts lack %q: %v", want, outcome.Mounts)
		}
	}
	if !slices.Equal(outcome.ExternalNetworks, []string{"npm_default"}) || !slices.Equal(outcome.HostPaths, []string{"/mnt/media", "/srv/docker/player/config"}) {
		t.Fatalf("networks %v, host paths %v", outcome.ExternalNetworks, outcome.HostPaths)
	}
	if len(outcome.Ports) != 0 || !strings.Contains(outcome.URL, "player.apps.example.com") {
		t.Fatalf("behind a proxy network: ports %v, address %q", outcome.Ports, outcome.URL)
	}
	local := Options{Source: mediaServer(t), Name: "local", ExposeVia: "local"}
	if _, err := Generate(ctx, dependencies, local); err != nil {
		t.Fatal(err)
	}
	if outcome, err = load(t, dependencies, "local").Outcome(ctx, dependencies.Config.Profile); err != nil || len(outcome.Ports) != 1 ||
		!strings.HasPrefix(outcome.Ports[0], "127.0.0.1:8080 → app:80/tcp") {
		t.Fatalf("published on this machine only: %v %v", outcome.Ports, err)
	}
}
