package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/doctor"
	"github.com/aiulian25/composewright/internal/pipeline"
)

func homeServerConvention() doctor.Convention {
	return doctor.Convention{Stacks: 4, Network: doctor.FoundNetwork{Network: "npm_default", Kind: "proxy", Provider: "npm", Proxy: "Nginx Proxy Manager"},
		Proposals: []doctor.Proposal{
			{Key: doctor.KeyStorageStyle, Value: "bind", Evidence: "3 of 4 stacks keep their data in folders on the host; 1 use named volumes only", Confidence: doctor.ConfidenceMedium},
			{Key: doctor.KeyBasePath, Value: "/home/iulian/docker", Evidence: "3 of 4 Compose stacks were started from a folder directly under it", Confidence: doctor.ConfidenceMedium},
			{Key: doctor.KeyLayout, Value: "{base}/{project}/{volume}", Evidence: "3 of 3 stacks with data folders mount them this way", Confidence: doctor.ConfidenceHigh},
			{Key: doctor.KeyOwner, Value: "1000:1000", Evidence: "3 of 4 containers that set PUID and PGID use 1000:1000", Confidence: doctor.ConfidenceMedium},
			{Key: doctor.KeyPUID, Value: "1000", Evidence: "3 of 4 containers that set PUID and PGID use 1000:1000", Confidence: doctor.ConfidenceMedium},
			{Key: doctor.KeyTimeZone, Value: "Europe/London", Evidence: "3 of 4 containers that set TZ use it", Confidence: doctor.ConfidenceMedium,
				Alternatives: []doctor.Alternative{{Value: "Europe/Bucharest", Stacks: 1}}},
			{Key: doctor.KeyNetworks, Value: "npm_default", Evidence: "Nginx Proxy Manager reaches 3 of your apps on it", Confidence: doctor.ConfidenceHigh},
		},
		Observations: []string{"/mnt/media is mounted by 3 stacks (jellyfin, radarr, sonarr)"},
		Exceptions:   []string{"vault-app-1 runs as 568:568"}}
}

// TestFollowMyExistingSetup: the page shows each proposal with its
// evidence beside what the profile holds, ticks only what is still open
// and agreed on, previews a new app, and writes only the ticked settings;
// a setting a person set, and one the stacks disagree on, are left to
// them, and an existing project keeps its own choices.
func TestFollowMyExistingSetup(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	lookups := 0
	harness.server.options.Convention = func(context.Context, config.Config, string) (doctor.Convention, error) {
		lookups++
		return homeServerConvention(), nil
	}
	response, page := harness.post("/new", url.Values{"source": {minifluxPath}, "engine": {pipeline.EngineRules}, "test": {skipTest}})
	status(t, response, http.StatusSeeOther, page)
	if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
		t.Fatalf("generation: %s", job.Failure)
	}
	before, err := pipeline.Load(context.Background(), harness.server.workspace(), "miniflux")
	if err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(harness.server.paths().ConfigFile, map[string]string{"profile.defaults.puid": "568"}); err != nil {
		t.Fatal(err)
	}
	if err := harness.server.reload(); err != nil {
		t.Fatal(err)
	}

	response, page = harness.get("/settings?section=profile")
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, `href="/settings/convention"`) {
		t.Fatal("the profile page does not lead to it")
	}
	response, page = harness.get("/settings/convention")
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	for _, want := range []string{"Follow my existing setup", "4 running stacks", "only PUID, PGID and TZ",
		`name="apply" value="profile.storage.base_path" aria-label="Apply Stack root" checked`,
		`name="apply" value="profile.storage.style" aria-label="Apply Storage" checked`,
		`name="apply" value="profile.defaults.puid" aria-label="Apply PUID">`, "set by you",
		`name="apply" value="profile.defaults.tz" aria-label="Apply Time zone">`, "Your stacks disagree", "Europe/Bucharest</span> (1)",
		"already so", "3 of 4 Compose stacks were started from a folder directly under it", "/home/iulian/docker/example-app/data",
		"/mnt/media is mounted by 3 stacks", "vault-app-1 runs as 568:568"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page lacks %q", want)
		}
	}
	if profile := harness.server.config().Profile; profile.Storage.BasePath != "" || profile.Defaults.PUID != 568 || lookups != 1 {
		t.Fatalf("looking changed the profile, or did not look once: %+v after %d lookups", profile.Storage, lookups)
	}

	form := url.Values{conventionApplyField: {doctor.KeyStorageStyle, doctor.KeyBasePath, doctor.KeyNetworks},
		conventionValueField + doctor.KeyBasePath: {"/srv/apps"}, conventionValueField + doctor.KeyStorageStyle: {"bind"},
		conventionValueField + doctor.KeyNetworks: {"npm_default"}, "action": {actionPreview}}
	response, page = harness.post("/settings/convention", form)
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, "/srv/apps/example-app/data") || harness.server.config().Profile.Storage.BasePath != "" {
		t.Fatal("the preview does not show the edited root, or saved it")
	}
	form.Set("action", "apply")
	response, page = harness.post("/settings/convention", form)
	status(t, response, http.StatusSeeOther, page)
	profile := harness.server.config().Profile
	if profile.Storage.Style != config.StorageBind || profile.Storage.BasePath != "/srv/apps" || len(profile.Networks) != 1 ||
		profile.Networks[0] != (config.ProfileNetwork{Name: "npm_default", Kind: "proxy", Provider: "npm", Default: true}) {
		t.Fatalf("the ticked settings: %+v %+v", profile.Storage, profile.Networks)
	}
	if profile.Defaults.PUID != 568 || profile.Defaults.TZ != "" || profile.Storage.Owner != "1000:1000" {
		t.Fatalf("an unticked setting changed: %+v, owner %s", profile.Defaults, profile.Storage.Owner)
	}
	response, page = harness.get(response.Header.Get("Location"))
	status(t, response, http.StatusOK, page)
	if !strings.Contains(page, "The profile follows your existing setup") {
		t.Fatal("no notice after applying")
	}
	after, err := pipeline.Load(context.Background(), harness.server.workspace(), "miniflux")
	if err != nil || after.Generation.ID != before.Generation.ID || after.Generation.ComposeYAML != before.Generation.ComposeYAML || after.Options.Storage != before.Options.Storage {
		t.Fatalf("an existing project changed: %v", err)
	}

	response, page = harness.get("/settings/convention")
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	if !strings.Contains(page, `name="apply" value="profile.storage.base_path" aria-label="Apply Stack root">`) || !strings.Contains(page, "set by you") {
		t.Fatal("a root the person set is ticked again for the stacks' one")
	}
	response, page = harness.post("/settings/convention", url.Values{"action": {"apply"}})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, conventionNothing) {
		t.Fatalf("nothing ticked: %d", response.StatusCode)
	}
	response, page = harness.post("/settings/convention", url.Values{conventionApplyField: {doctor.KeyPUID}, conventionValueField + doctor.KeyPUID: {"me"}, "action": {"apply"}})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, "PUID must be a whole number") || harness.server.config().Profile.Defaults.PUID != 568 {
		t.Fatalf("a PUID that is no number: %d", response.StatusCode)
	}
	response, page = harness.post("/settings/convention", url.Values{conventionApplyField: {doctor.KeyBasePath}, conventionValueField + doctor.KeyBasePath: {"relative/apps"}, "action": {"apply"}})
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(page, "must be absolute") || harness.server.config().Profile.Storage.BasePath != "/srv/apps" {
		t.Fatalf("a root the profile refuses: %d", response.StatusCode)
	}

	harness.server.options.Convention = func(context.Context, config.Config, string) (doctor.Convention, error) {
		return doctor.Convention{}, errors.New("docker is not running")
	}
	response, page = harness.get("/settings/convention")
	if response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(page, "The Docker host could not be asked how its stacks are set up: docker is not running.") {
		t.Fatalf("an unreachable host: %d", response.StatusCode)
	}
}
