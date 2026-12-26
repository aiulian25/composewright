package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/doctor"
	"github.com/aiulian25/composewright/internal/pipeline"
)

// TestResultSavesWhereTheProfileSays: with a base path in the profile a
// new project is offered its folder there, not the data folder; the page
// lists every file by its path with what starting the stack gives and the
// checks made; the Docker host is asked only on request; a save is
// remembered, so the next visit and a later version go to the same folder
// without choosing again; saving starts nothing.
func TestResultSavesWhereTheProfileSays(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	base := filepath.Join(harness.root, "docker")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(harness.server.paths().ConfigFile, map[string]string{"profile.storage.base_path": quote(base),
		"profile.networks": `[{"name":"npm_default","kind":"proxy","provider":"npm","default":true}]`}); err != nil {
		t.Fatal(err)
	}
	if err := harness.server.reload(); err != nil {
		t.Fatal(err)
	}
	asked := 0
	harness.server.options.HostCheck = func(_ context.Context, _ config.Config, _ string, networks []string, project string) (doctor.HostCheck, error) {
		asked++
		if len(networks) != 1 || networks[0] != "npm_default" || project != "miniflux" {
			t.Errorf("the host was asked about %v and %s", networks, project)
		}
		return doctor.HostCheck{MissingNetworks: []string{"npm_default"}, Running: []string{"miniflux-app-1", "miniflux-db-1"}}, nil
	}
	response, page := harness.post("/new", url.Values{"source": {minifluxPath}, "engine": {pipeline.EngineRules}, "test": {skipTest}})
	status(t, response, http.StatusSeeOther, page)
	if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
		t.Fatalf("generation: %s", job.Failure)
	}
	// The run just made is measured, and Maintenance shows it.
	if response, page = harness.get("/settings?section=maintenance"); !strings.Contains(page, `id="speed"`) || !strings.Contains(page, ">generate</th><td>total</td>") {
		t.Fatalf("Maintenance does not show how long the run took: %d", response.StatusCode)
	}
	folder := filepath.Join(base, "miniflux")
	response, page = harness.get("/projects/miniflux/files")
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	for _, want := range []string{`name="location" value="profile"`, folder + "/compose.yaml", folder + "/.env", folder + "/DEPLOY.md",
		"The folder can be written to.", "Nothing of this stack is in the folder yet.", "The Docker host was not asked",
		"npm_default <span class=\"chip\">must exist</span>", "→ db:/var/lib/postgresql", "Saving writes these files and nothing else", "not checked"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the Result page lacks %q", want)
		}
	}
	if asked != 0 {
		t.Fatal("the Docker host was asked without being asked to")
	}
	response, page = harness.get("/projects/miniflux/files?check")
	status(t, response, http.StatusOK, page)
	for _, want := range []string{"The Docker host has no network npm_default", "A stack called miniflux is already running (2 containers). Saving does not stop, restart or change it."} {
		if !strings.Contains(page, want) {
			t.Fatalf("after asking the host the page lacks %q", want)
		}
	}
	if asked != 1 {
		t.Fatalf("the host was asked %d times", asked)
	}
	harness.server.options.HostCheck = func(context.Context, config.Config, string, []string, string) (doctor.HostCheck, error) {
		return doctor.HostCheck{}, errors.New("docker is not running")
	}
	if _, page = harness.get("/projects/miniflux/files?check"); !strings.Contains(page, "The Docker host could not be asked: docker is not running") {
		t.Fatal("an unreachable host is not reported")
	}

	custom := filepath.Join(harness.root, "stacks")
	response, page = harness.post("/projects/miniflux/save", url.Values{"folder": {"feeds"}, "location": {locationCustom}, "custom": {custom}})
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, "Saved, not started") || !strings.Contains(page, "What was written and what starting it gives") {
		t.Fatal("the page does not say the stack was saved but not started")
	}
	response, page = harness.get("/projects/miniflux/files")
	status(t, response, http.StatusOK, page)
	chosen := filepath.Join(custom, "feeds")
	if !strings.Contains(page, chosen+"/compose.yaml") || !strings.Contains(page, `name="location" value="custom"`) || strings.Contains(page, folder+"/compose.yaml") {
		t.Fatal("the next visit does not offer the folder the project was saved to")
	}
	if !strings.Contains(page, "3 of these files are already there") || !strings.Contains(page, `<span class="chip chip-warn">exists</span>`) {
		t.Fatal("the files already there are not pointed out before saving")
	}
	response, page = harness.get("/projects/miniflux/files?location=data&folder=miniflux")
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, filepath.Join(harness.server.paths().DataDir, exportsDir, "miniflux", "compose.yaml")) {
		t.Fatal("a place named in the address is not used over the remembered one")
	}
	stored, err := pipeline.Load(context.Background(), harness.server.workspace(), "miniflux")
	if err != nil {
		t.Fatal(err)
	}
	if saved, found := pipeline.SavedDestination(context.Background(), harness.server.workspace().Store, stored.Project); !found ||
		saved != (pipeline.Destination{Location: locationCustom, Custom: custom, Folder: "feeds"}) {
		t.Fatalf("looking at another place changed the remembered one: %+v", saved)
	}
	if _, err := pipeline.Remove(context.Background(), harness.server.workspace(), "miniflux", nil); err != nil {
		t.Fatal(err)
	}
	if _, found := pipeline.SavedDestination(context.Background(), harness.server.workspace().Store, stored.Project); found {
		t.Fatal("a removed project's destination is still remembered")
	}
}
