package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/extract"
)

// monorepo is a repository of two apps in folders of their own, each with
// a setting the other must never see.
func monorepo(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	files := map[string]string{
		"README.md":               "# tools\n",
		"apps/alpha/README.md":    "# alpha\n",
		"apps/alpha/compose.yaml": "services:\n  alpha:\n    image: docker.io/library/nginx:1.27\n    ports: [\"8080:80\"]\n    environment:\n      ALPHA_MODE: ${ALPHA_MODE}\n",
		"apps/alpha/.env.example": "ALPHA_MODE=fast\n",
		"apps/beta/README.md":     "# beta\n",
		"apps/beta/compose.yaml":  "services:\n  beta:\n    image: ghcr.io/example/beta:2.0\n    environment:\n      BETA_MODE: ${BETA_MODE}\n",
		"apps/beta/.env.example":  "BETA_MODE=slow\n",
	}
	for name, content := range files {
		target := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

// TestAmbiguousRepositoryAsksBeforePlanning: a generation asked to check
// stops with the deployments before a plan, an image check or a project
// exists; with one chosen, the plan is built from that app's folder alone;
// unasked, the rules still start from their best.
func TestAmbiguousRepositoryAsksBeforePlanning(t *testing.T) {
	ctx := context.Background()
	docker := &scriptedDocker{}
	dependencies := testDependencies(t, docker)
	var steps []Step
	dependencies.Observer.Step = func(step Step) { steps = append(steps, step) }
	directory := monorepo(t)
	result, err := Generate(ctx, dependencies, Options{Source: directory, AskDeployment: true})
	var choice *DeploymentChoice
	if !errors.As(err, &choice) || result != nil {
		t.Fatalf("an ambiguous repository: %v", err)
	}
	if !strings.Contains(err.Error(), "apps/alpha/compose.yaml") || !strings.Contains(err.Error(), "apps/beta/compose.yaml") {
		t.Fatalf("the message does not name the deployments: %v", err)
	}
	beta, found := choice.Discovery.Deployment("apps/beta/compose.yaml")
	if !found || beta.Scope != "apps/beta" || !choice.Discovery.Ambiguous {
		t.Fatalf("discovery %+v", choice.Discovery)
	}
	reached := func(name string) bool {
		return slices.ContainsFunc(steps, func(step Step) bool { return step.Name == name && step.State != StateSkipped })
	}
	if reached(StepImages) || reached(StepRender) || reached(StepModel) {
		t.Fatalf("the choice came after later stages: %+v", steps)
	}
	if projects, err := dependencies.Workspace.Store.ListProjects(ctx); err != nil || len(projects) != 0 {
		t.Fatalf("a project was stored before the choice: %v %v", projects, err)
	}

	chosen, err := Generate(ctx, dependencies, Options{Source: directory, AskDeployment: true, ComposeFile: beta.Path, SourceRoot: beta.Scope})
	if err != nil {
		t.Fatal(err)
	}
	if chosen.Plan.App.Name != "beta" || len(chosen.Plan.Services) != 1 || chosen.Plan.Services[0].Name != "beta" {
		t.Fatalf("the chosen app: %s %+v", chosen.Plan.App.Name, chosen.Plan.Services)
	}
	fromAlpha := func(facts *extract.Facts) bool {
		_, variable := facts.Variable("ALPHA_MODE")
		return variable || slices.ContainsFunc(facts.ComposeFiles, func(file extract.ComposeFile) bool { return strings.HasPrefix(file.Path, "apps/alpha/") })
	}
	if fromAlpha(chosen.Facts) || strings.Contains(string(chosen.Files.Env), "ALPHA_MODE") {
		t.Fatalf("the sibling app reached the facts or the .env:\n%s", chosen.Files.Env)
	}
	stored := load(t, dependencies, "beta")
	if stored.Options.SourceRoot != "apps/beta" || stored.Options.ComposeFile != "apps/beta/compose.yaml" {
		t.Fatalf("the choice was not kept: %+v", stored.Options)
	}
	again, err := stored.Regeneration(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if regenerated, err := Generate(ctx, dependencies, again); err != nil || fromAlpha(regenerated.Facts) {
		t.Fatalf("a regeneration left the app's folder: %v", err)
	}

	unasked, err := Generate(ctx, dependencies, Options{Source: directory, Name: "unasked", StopAfter: StageIR})
	if err != nil || unasked.Plan == nil || !fromAlpha(unasked.Facts) {
		t.Fatalf("a run that does not ask no longer starts from the rules' best: %v", err)
	}
	if _, err := Generate(ctx, dependencies, Options{Source: directory, SourceRoot: "apps/missing"}); err == nil || !strings.Contains(err.Error(), "apps/missing") {
		t.Fatalf("a folder the repository lacks: %v", err)
	}
	if _, err := Generate(ctx, dependencies, Options{Source: directory, SourceRoot: "../outside"}); err == nil {
		t.Fatal("a folder outside the repository was accepted")
	}
}

// TestClearRepositoryIsNotAsked: one standard file with a proxy variant
// beside it starts unasked, and the variant can still be chosen by path.
func TestClearRepositoryIsNotAsked(t *testing.T) {
	ctx := context.Background()
	dependencies := testDependencies(t, &scriptedDocker{})
	directory := t.TempDir()
	plain := "services:\n  app:\n    image: docker.io/library/nginx:1.27\n    ports: [\"8080:80\"]\n"
	behindProxy := "services:\n  app:\n    image: docker.io/library/nginx:1.27\n    labels: [\"traefik.enable=true\"]\n"
	for name, content := range map[string]string{"docker-compose.yml": plain, "docker-compose.traefik.yml": behindProxy} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	options := Options{Source: directory, Name: "site", AskDeployment: true, StopAfter: StageIR}
	if _, err := Generate(ctx, dependencies, options); err != nil {
		t.Fatalf("a clear repository was asked about: %v", err)
	}
	options.ComposeFile = "docker-compose.traefik.yml"
	result, err := Generate(ctx, dependencies, options)
	if err != nil || len(result.Plan.Services) != 1 || len(result.Plan.Services[0].Ports) != 0 && result.Plan.Services[0].Ports[0].Publish {
		t.Fatalf("the proxy variant was not built from: %v", err)
	}
}
