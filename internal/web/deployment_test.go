package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/pipeline"
)

// TestAmbiguousRepositoryAsksWhichDeployment: a repository of two apps
// stops after Analyse on a page that lists both, with their folders and
// services; choosing one starts the generation again from that app alone;
// no choice and an unsafe path are refused; uploaded files are never asked
// about.
func TestAmbiguousRepositoryAsksWhichDeployment(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	repository := filepath.Join(harness.root, "tools")
	files := map[string]string{
		"apps/alpha/README.md":        "# alpha\n",
		"apps/alpha/compose.yaml":     "services:\n  alpha:\n    image: docker.io/library/nginx:1.27\n    ports: [\"8080:80\"]\n",
		"apps/beta/README.md":         "# beta\n",
		"apps/beta/compose.yaml":      "services:\n  beta:\n    image: ghcr.io/example/beta:2.0\n    ports: [\"8081:80\"]\n",
		"apps/beta/compose.caddy.yml": "services:\n  beta:\n    image: ghcr.io/example/beta:2.0\n",
	}
	for name, content := range files {
		target := filepath.Join(repository, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	form := url.Values{"source": {repository}, "engine": {pipeline.EngineRules}, "test": {skipTest}}
	response, page := harness.post("/new", form)
	status(t, response, http.StatusSeeOther, page)
	jobURL := response.Header.Get("Location")
	job := harness.waitForJob(jobURL)
	choose := jobURL + "/" + pageDeployment
	if job.Failure != "" || job.Next != choose || job.Choice == nil {
		t.Fatalf("the run did not stop to ask: failure %q, next %q", job.Failure, job.Next)
	}
	if projects, err := harness.server.workspace().Store.ListProjects(context.Background()); err != nil || len(projects) != 0 {
		t.Fatalf("a project exists before the choice: %v %v", projects, err)
	}
	response, _ = harness.get(jobURL)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != choose {
		t.Fatalf("the run's page does not lead to the choice: %d %s", response.StatusCode, response.Header.Get("Location"))
	}
	response, page = harness.get(choose)
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	for _, want := range []string{"Which deployment?", `value="apps/alpha/compose.yaml"`, `value="apps/beta/compose.yaml"`, `value="apps/beta/compose.caddy.yml"`,
		`App folder <span class="mono">apps/beta</span>`, "beta (ghcr.io/example/beta:2.0)", `<span class="chip">proxy</span>`, "Other variants"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the choice page lacks %q:\n%s", want, page)
		}
	}
	response, page = harness.post(choose, nil)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, deploymentUnchosen) {
		t.Fatalf("no choice: %d", response.StatusCode)
	}
	response, page = harness.post(choose, url.Values{fieldCustomDeployment: {"../outside/compose.yaml"}})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, "stays inside the repository") {
		t.Fatalf("an unsafe path: %d", response.StatusCode)
	}
	response, page = harness.post(choose, url.Values{fieldDeployment: {"apps/beta/compose.yaml"}})
	status(t, response, http.StatusSeeOther, page)
	if second := harness.waitForJob(response.Header.Get("Location")); second.Failure != "" || second.Choice != nil {
		t.Fatalf("the chosen deployment: failure %q", second.Failure)
	}
	stored, err := pipeline.Load(context.Background(), harness.server.workspace(), "beta")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Options.SourceRoot != "apps/beta" || stored.Options.ComposeFile != "apps/beta/compose.yaml" || len(stored.Plan.Services) != 1 {
		t.Fatalf("the project was not built from the chosen app: %+v", stored.Options)
	}
	for _, file := range stored.Facts.ComposeFiles {
		if strings.HasPrefix(file.Path, "apps/alpha/") {
			t.Fatalf("the sibling app's %s reached the facts", file.Path)
		}
	}

	response, page = harness.get("/jobs/unknown/" + pageDeployment)
	if response.StatusCode == http.StatusOK {
		t.Fatalf("an unknown run answered: %s", page)
	}
	pasted := map[string]string{"engine": pipeline.EngineRules, "name": "pasted", "test": skipTest}
	uploads := map[string][]byte{"compose.postgres.yml": []byte(files["apps/alpha/compose.yaml"]), "compose.sqlite.yml": []byte(files["apps/alpha/compose.yaml"])}
	response, page = harness.uploadForm("/new", pasted, uploads)
	status(t, response, http.StatusSeeOther, page)
	if uploaded := harness.waitForJob(response.Header.Get("Location")); uploaded.Failure != "" || uploaded.Choice != nil {
		t.Fatalf("uploaded files were asked about: failure %q", uploaded.Failure)
	}
}
