package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/pipeline"
)

// TestReviewCorrectsTheMainService: Review shows which service the plan
// treats as the app and why, offers the others that could be, and choosing
// one generates the project again around it under the same name; a
// regeneration keeps the choice.
func TestReviewCorrectsTheMainService(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	repository := filepath.Join(harness.root, "shop")
	compose := "services:\n  app:\n    image: ghcr.io/vendor/one:1\n    ports: [\"8080:80\"]\n  web:\n    image: ghcr.io/vendor/two:1\n    ports: [\"8081:80\"]\n" +
		"  db:\n    image: docker.io/library/postgres:17\n"
	if err := os.MkdirAll(repository, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	response, page := harness.post("/new", url.Values{"source": {repository}, "engine": {pipeline.EngineRules}, "name": {"shop"}, "test": {skipTest}})
	status(t, response, http.StatusSeeOther, page)
	if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
		t.Fatalf("generation: %s", job.Failure)
	}
	response, page = harness.get("/projects/shop/review")
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	for _, want := range []string{"Main service", `name="app_service" value="app" checked`, `name="app_service" value="web"`, "Chosen because: upstream publishes its port",
		"web could be the app instead"} {
		if !strings.Contains(page, want) {
			t.Fatalf("Review lacks %q", want)
		}
	}
	if strings.Contains(page, `name="app_service" value="db"`) {
		t.Fatal("the database is offered as the main service")
	}
	response, page = harness.post("/projects/shop/review", url.Values{appServiceField: {"web"}, "action": {actionApply}})
	status(t, response, http.StatusSeeOther, page)
	if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
		t.Fatalf("regeneration: %s", job.Failure)
	}
	stored, err := pipeline.Load(context.Background(), harness.server.workspace(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if app := stored.Plan.AppService(); app.Name != "web" || stored.Options.AppService != "web" || stored.Generation.Number < 2 {
		t.Fatalf("the main service after the correction: %s, kept %q, version %d", app.Name, stored.Options.AppService, stored.Generation.Number)
	}
	if other, _ := stored.Plan.Service("app"); other.Role != ir.RoleWorker {
		t.Fatalf("the service passed over has role %s", other.Role)
	}
	response, page = harness.get("/projects/shop/review")
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, `name="app_service" value="web" checked`) || !strings.Contains(page, "a person chose it as the main service") {
		t.Fatal("Review does not show the corrected main service and why")
	}
	again, err := stored.Regeneration(nil, "")
	if err != nil || again.AppService != "web" {
		t.Fatalf("a regeneration forgot the choice: %q %v", again.AppService, err)
	}
}
