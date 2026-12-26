package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/pipeline"
)

// TestNewPageRefusesLinksThatAreNoRepository: a link to something else
// than a repository is refused on the New page at once, with what to give
// instead, without starting a run.
func TestNewPageRefusesLinksThatAreNoRepository(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	cases := map[string]string{
		"https://hub.docker.com/r/miniflux/miniflux":                 "Docker Hub",
		"https://github.com/miniflux":                                "add the repository",
		"https://gist.github.com/someone/0123456789abcdef":           "gist",
		"https://gitlab.com/group/project/-/tree/main/deploy":        "only for GitHub",
		"https://someone:hunter2@github.com/miniflux/v2":             "remove it and store a token",
		"https://github.com/miniflux/v2/archive/refs/heads/main.zip": "downloaded file",
	}
	for source, want := range cases {
		response, page := harness.post("/new", url.Values{"source": {source}, "engine": {pipeline.EngineRules}})
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, want) {
			t.Errorf("%s: status %d, want an explanation with %q", source, response.StatusCode, want)
		}
	}
	harness.server.jobs.mutex.Lock()
	started := len(harness.server.jobs.byID)
	harness.server.jobs.mutex.Unlock()
	if started != 0 {
		t.Fatalf("%d runs were started", started)
	}
}

// TestAmbiguousLinkOffersItsReadings: a run that stopped on a link with
// more than one reading leads to a page listing them; choosing one starts
// the run again with it as the ref; a reading that was not offered is
// refused.
func TestAmbiguousLinkOffersItsReadings(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	ask := generationRequest{source: minifluxPath, engine: pipeline.EngineRules, filesOnly: true}
	readings := []fetch.RefChoice{{Ref: "heads/release", Path: "apps"}, {Ref: "tags/release", Path: "apps"}, {Ref: "heads/release/apps"}}
	stopped, err := harness.server.jobs.start(jobGenerate, ask.source, "", func(_ context.Context, running *job) (string, *pipeline.Result, error) {
		running.chooseReading(&linkReadings{choices: readings, ask: ask})
		return readingsURL(running.ID), nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if job := harness.waitForJob("/jobs/" + stopped.ID); job.Failure != "" || job.Readings == nil {
		t.Fatalf("the run: %+v", job)
	}
	choose := readingsURL(stopped.ID)
	response, _ := harness.get("/jobs/" + stopped.ID)
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != choose {
		t.Fatalf("the run's page does not lead to the readings: %d %s", response.StatusCode, response.Header.Get("Location"))
	}
	response, page := harness.get(choose)
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	for _, want := range []string{"Which branch or tag?", `value="heads/release"`, `value="tags/release"`, `value="heads/release/apps"`, "folder apps", "the whole repository"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page lacks %q", want)
		}
	}
	for _, refused := range []string{"", "heads/other"} {
		response, page = harness.post(choose, url.Values{fieldReference: {refused}})
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, referenceUnchosen) {
			t.Fatalf("reading %q: %d", refused, response.StatusCode)
		}
	}
	response, page = harness.post(choose, url.Values{fieldReference: {"tags/release"}})
	status(t, response, http.StatusSeeOther, page)
	if again := harness.waitForJob(response.Header.Get("Location")); again.Failure != "" || again.Readings != nil {
		t.Fatalf("the run with the chosen reading: %q", again.Failure)
	}
	stored, err := pipeline.Load(context.Background(), harness.server.workspace(), "miniflux")
	if err != nil || stored.Options.Ref != "tags/release" {
		t.Fatalf("the chosen reading was not the run's ref: %+v %v", stored.Options.Ref, err)
	}
}
