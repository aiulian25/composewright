package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/pipeline"
	"github.com/aiulian25/composewright/internal/store"
)

// TestHistoryIsShownAPageAtATime: a project with more versions than a
// page holds shows the newest page with a link to older ones, on its own
// page and on Result; an older, tested version is still opened by its
// link; a page past the end shows none and leads back.
func TestHistoryIsShownAPageAtATime(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	response, page := harness.post("/new", url.Values{"source": {minifluxPath}, "engine": {pipeline.EngineRules}, "test": {skipTest}})
	status(t, response, http.StatusSeeOther, page)
	if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
		t.Fatal(job.Failure)
	}
	ctx, database := context.Background(), harness.server.workspace().Store
	stored, err := pipeline.Load(ctx, harness.server.workspace(), "miniflux")
	if err != nil {
		t.Fatal(err)
	}
	old := stored.Generation
	old.ValidationJSON = `{"result":"FAIL","reason":"unhealthy","detail":"miniflux is unhealthy"}`
	failed, err := database.AddGeneration(ctx, old, nil)
	if err != nil {
		t.Fatal(err)
	}
	const added = store.HistoryPage + 3
	for range added {
		if _, err := database.AddGeneration(ctx, stored.Generation, nil); err != nil {
			t.Fatal(err)
		}
	}
	total := added + 2
	// The rows of the history card alone: other cards have tables too.
	rows := func(page, marker string) int {
		_, history, _ := strings.Cut(page, `id="history-title"`)
		history, _, _ = strings.Cut(history, "</section>")
		return strings.Count(history, marker)
	}
	for path, marker := range map[string]string{"/projects/miniflux": `<td class="muted nowrap">`, "/projects/miniflux/files": `<th scope="row" class="mono">v`} {
		response, page = harness.get(path)
		status(t, response, http.StatusOK, page)
		if rows(page, marker) != store.HistoryPage || !strings.Contains(page, "Page 1 of 2") || !strings.Contains(page, path+"?history=2#history-title") ||
			strings.Contains(page, ">Newer<") {
			t.Fatalf("%s shows %d versions on its first page of %d", path, rows(page, marker), total)
		}
		response, page = harness.get(path + "?history=2")
		status(t, response, http.StatusOK, page)
		if rows(page, marker) != total-store.HistoryPage || !strings.Contains(page, "Page 2 of 2") || !strings.Contains(page, ">Newer<") ||
			strings.Contains(page, ">Older<") {
			t.Fatalf("%s shows %d versions on its second page", path, rows(page, marker))
		}
		if !strings.Contains(page, "generation="+failed.ID) || !strings.Contains(page, "miniflux is unhealthy") {
			t.Fatalf("%s does not show the older failed version on its page", path)
		}
		response, page = harness.get(path + "?history=9")
		status(t, response, http.StatusOK, page)
		if rows(page, marker) != 0 || !strings.Contains(page, path+"?history=2#history-title") {
			t.Fatalf("%s past the end shows %d versions", path, rows(page, marker))
		}
		if response, page = harness.get(path + "?history=nonsense"); rows(page, marker) != store.HistoryPage {
			t.Fatalf("%s with no page number: %d", path, response.StatusCode)
		}
	}
	response, page = harness.get("/projects/miniflux/validate?generation=" + failed.ID)
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, "miniflux is unhealthy") {
		t.Fatal("an older tested version is not opened by its link")
	}
	response, page = harness.get("/projects/miniflux/review")
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, "FAIL (unhealthy): miniflux is unhealthy") {
		t.Fatal("Review does not name the last failed run")
	}
}
