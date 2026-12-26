package rules

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aiulian25/composewright/internal/extract"
	"github.com/aiulian25/composewright/internal/fetch"
)

const (
	alphaCompose = "services:\n  alpha:\n    image: ghcr.io/example/alpha:1.0\n    ports: [\"8080:80\"]\n"
	betaCompose  = "services:\n  beta:\n    image: ghcr.io/example/beta:1.0\n    ports: [\"8081:80\"]\n"
)

// discovered writes files into a new repository and discovers its
// deployments.
func discovered(t *testing.T, files map[string]string) Discovery {
	t.Helper()
	directory := t.TempDir()
	for name, content := range files {
		target := filepath.Join(directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	facts, err := extract.Extract(context.Background(), directory)
	if err != nil {
		t.Fatal(err)
	}
	return Discover(Input{Facts: facts, Source: &fetch.Source{Kind: fetch.SourceLocal, Directory: directory}})
}

func deployment(t *testing.T, discovery Discovery, file string) Deployment {
	t.Helper()
	found, ok := discovery.Deployment(file)
	if !ok {
		t.Fatalf("no deployment for %s in %+v", file, discovery.Deployments)
	}
	return found
}

// TestDiscoverChoosesOnlyWithAMargin: one standard file at the top is
// started from unasked; two files nothing tells apart are a question.
func TestDiscoverChoosesOnlyWithAMargin(t *testing.T) {
	clear := discovered(t, map[string]string{"docker-compose.yml": alphaCompose, "docker-compose.sqlite.yml": alphaCompose})
	if clear.Ambiguous || clear.Chosen != "docker-compose.yml" {
		t.Fatalf("a standard file beside a variant: %+v", clear)
	}
	if reasons := deployment(t, clear, "docker-compose.yml").Reasons; !slices.Contains(reasons, reasonPreferred) || !slices.Contains(reasons, reasonShallow) {
		t.Fatalf("the reasons do not say why it leads: %v", reasons)
	}
	even := discovered(t, map[string]string{"docker-compose.postgres.yml": alphaCompose, "docker-compose.sqlite.yml": alphaCompose})
	if !even.Ambiguous || len(even.Deployments) != 2 {
		t.Fatalf("two variants nothing tells apart: %+v", even)
	}
	if single := discovered(t, map[string]string{"compose.yaml": alphaCompose}); single.Ambiguous || single.Chosen != "compose.yaml" {
		t.Fatalf("one file: %+v", single)
	}
}

// TestDiscoverSeparatesSiblingApps: apps in folders of their own are each
// a deployment scoped to its folder; a compose file in a plain folder of a
// one-app repository is not scoped away from the repository's README.
func TestDiscoverSeparatesSiblingApps(t *testing.T) {
	monorepo := discovered(t, map[string]string{
		"README.md":                  "# tools\n",
		"apps/alpha/README.md":       "# alpha\n",
		"apps/alpha/compose.yaml":    alphaCompose,
		"apps/beta/Dockerfile":       "FROM scratch\n",
		"apps/beta/compose.yaml":     betaCompose,
		"apps/beta/deploy/extra.yml": betaCompose,
	})
	if !monorepo.Ambiguous {
		t.Fatalf("sibling apps were not a question: %+v", monorepo)
	}
	alpha, beta, nested := deployment(t, monorepo, "apps/alpha/compose.yaml"), deployment(t, monorepo, "apps/beta/compose.yaml"), deployment(t, monorepo, "apps/beta/deploy/extra.yml")
	if alpha.Scope != "apps/alpha" || beta.Scope != "apps/beta" || nested.Directory != "apps/beta" {
		t.Fatalf("scopes %q, %q; the nested file belongs to %q", alpha.Scope, beta.Scope, nested.Directory)
	}
	if len(alpha.Services) != 1 || alpha.Services[0] != "alpha (ghcr.io/example/alpha:1.0)" {
		t.Fatalf("service summary %v", alpha.Services)
	}
	single := discovered(t, map[string]string{"README.md": "# app\n", "docker/Dockerfile": "FROM scratch\n", "docker/docker-compose.yml": alphaCompose})
	if found := deployment(t, single, "docker/docker-compose.yml"); single.Ambiguous || found.Scope != "" {
		t.Fatalf("a one-app repository: ambiguous %v, scope %q", single.Ambiguous, found.Scope)
	}
}

// TestDiscoverReadsMentionsAsPaths: a page that names a file with its
// folders, or a file beside it, raises that file alone; a bare name shared
// by files elsewhere raises none of them.
func TestDiscoverReadsMentionsAsPaths(t *testing.T) {
	byPath := discovered(t, map[string]string{
		"README.md":                "Start it with `docker compose -f deploy/full/compose.yaml up -d`.\n",
		"deploy/full/compose.yaml": alphaCompose,
		"deploy/lite/compose.yaml": alphaCompose,
	})
	full, lite := deployment(t, byPath, "deploy/full/compose.yaml"), deployment(t, byPath, "deploy/lite/compose.yaml")
	if !slices.Contains(full.Reasons, reasonMentioned) || slices.Contains(lite.Reasons, reasonMentioned) || byPath.Chosen != full.Path || byPath.Ambiguous {
		t.Fatalf("the named path did not win alone: chosen %s, ambiguous %v, lite %v", byPath.Chosen, byPath.Ambiguous, lite.Reasons)
	}
	bare := discovered(t, map[string]string{
		"README.md":                "Copy compose.yaml and start it.\n",
		"deploy/full/compose.yaml": alphaCompose,
		"deploy/lite/compose.yaml": alphaCompose,
	})
	for _, found := range bare.Deployments {
		if slices.Contains(found.Reasons, reasonMentioned) {
			t.Fatalf("a bare name raised %s", found.Path)
		}
	}
	if !bare.Ambiguous {
		t.Fatal("a bare name shared by two files settled the choice")
	}
	beside := discovered(t, map[string]string{
		"deploy/full/README.md":    "Edit compose.yaml first.\n",
		"deploy/full/compose.yaml": alphaCompose,
		"deploy/lite/compose.yaml": alphaCompose,
	})
	if !slices.Contains(deployment(t, beside, "deploy/full/compose.yaml").Reasons, reasonMentioned) ||
		slices.Contains(deployment(t, beside, "deploy/lite/compose.yaml").Reasons, reasonMentioned) {
		t.Fatalf("a bare name did not mean the file beside the page: %+v", beside.Deployments)
	}
	link := discovered(t, map[string]string{
		"README.md":                "Download https://raw.githubusercontent.com/example/app/main/deploy/lite/compose.yaml\n",
		"deploy/full/compose.yaml": alphaCompose,
		"deploy/lite/compose.yaml": alphaCompose,
	})
	if link.Chosen != "deploy/lite/compose.yaml" {
		t.Fatalf("a link to the file chose %s", link.Chosen)
	}
}

// TestDiscoverKeepsVariantsAndLayers: proxy and development variants are
// listed, marked and never started from unasked; the files a command
// layers over a base stay in the order it names them, the override file
// Compose reads by itself last.
func TestDiscoverKeepsVariantsAndLayers(t *testing.T) {
	discovery := discovered(t, map[string]string{
		"README.md":                   "Run `docker compose -f docker-compose.yml -f docker-compose.prod.yml -f docker-compose.gpu.yml up -d`.\n",
		"docker-compose.yml":          alphaCompose,
		"docker-compose.prod.yml":     alphaCompose,
		"docker-compose.gpu.yml":      alphaCompose,
		"docker-compose.override.yml": alphaCompose,
		"docker-compose.traefik.yml":  alphaCompose,
		"docker-compose.dev.yml":      alphaCompose,
	})
	base := deployment(t, discovery, "docker-compose.yml")
	want := []string{"docker-compose.prod.yml", "docker-compose.gpu.yml", "docker-compose.override.yml"}
	if !slices.Equal(base.Overrides, want) || len(base.Questions) != 1 {
		t.Fatalf("layers %v, want %v; questions %v", base.Overrides, want, base.Questions)
	}
	proxy, development := deployment(t, discovery, "docker-compose.traefik.yml"), deployment(t, discovery, "docker-compose.dev.yml")
	if proxy.Automatic || !slices.Contains(proxy.Signals, signalProxy) || development.Automatic || !slices.Contains(development.Signals, signalDevelopment) {
		t.Fatalf("variants: proxy %+v, development %+v", proxy, development)
	}
	if production := deployment(t, discovery, "docker-compose.prod.yml"); !slices.Contains(production.Signals, signalProduction) {
		t.Fatalf("production signals %v", production.Signals)
	}
	if discovery.Chosen != "docker-compose.yml" || discovery.Ambiguous || discovery.Deployments[0].Path != "docker-compose.yml" {
		t.Fatalf("chosen %s, ambiguous %v, first %s", discovery.Chosen, discovery.Ambiguous, discovery.Deployments[0].Path)
	}
	last := discovery.Deployments[len(discovery.Deployments)-1]
	if last.Automatic {
		t.Fatalf("a variant the rules leave aside is not listed last: %s", last.Path)
	}
}
