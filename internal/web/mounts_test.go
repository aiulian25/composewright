package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/pipeline"
)

// TestReviewChoosesStoragePerMount: Review lists each mount; the database
// is kept a named volume while the project uses folders, and the media
// folder becomes an existing host path, read-only, which is mounted only
// after its request is ticked under Needs.
func TestReviewChoosesStoragePerMount(t *testing.T) {
	harness := newHarness(t)
	harness.signUp()
	if err := config.UpdateFile(harness.server.paths().ConfigFile, map[string]string{"profile.storage.base_path": `"/srv/docker"`}); err != nil {
		t.Fatal(err)
	}
	if err := harness.server.reload(); err != nil {
		t.Fatal(err)
	}
	repository := filepath.Join(harness.root, "player")
	compose := "services:\n  app:\n    image: ghcr.io/example/player:1.0\n    ports: [\"8080:80\"]\n    volumes:\n      - ./config:/config\n      - ./media:/media:ro\n" +
		"  db:\n    image: docker.io/library/postgres:17\n    environment:\n      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}\n    volumes:\n      - db:/var/lib/postgresql/data\nvolumes:\n  db: {}\n"
	if err := os.MkdirAll(repository, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repository, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	response, page := harness.post("/new", url.Values{"source": {repository}, "engine": {pipeline.EngineRules}, "name": {"player"}, "test": {skipTest}})
	status(t, response, http.StatusSeeOther, page)
	if job := harness.waitForJob(response.Header.Get("Location")); job.Failure != "" {
		t.Fatalf("generation: %s", job.Failure)
	}
	response, page = harness.get("/projects/player/review")
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	for _, want := range []string{"Mounts", `name="mount_storage.app:/media"`, `name="mount_ro.app:/media" aria-label="Mount app:/media read-only" checked`,
		`name="mount_storage.db:/var/lib/postgresql/data"`, "existing path on the Docker host"} {
		if !strings.Contains(page, want) {
			t.Fatalf("Review lacks %q", want)
		}
	}
	form := func(needs ...string) url.Values {
		values := url.Values{"storage": {"bind"}, "action": {actionApply}, "need": needs}
		for _, key := range []string{"app:/config", "app:/media", "db:/var/lib/postgresql/data"} {
			values.Set(mountField+key, "1")
		}
		values.Set(mountStorageField+"app:/media", ir.MountHostPath)
		values.Set(mountSourceField+"app:/media", " /mnt/media ")
		values.Set(mountReadOnly+"app:/media", "on")
		values.Set(mountStorageField+"db:/var/lib/postgresql/data", ir.MountNamed)
		return values
	}
	response, page = harness.post("/projects/player/review", form())
	status(t, response, http.StatusSeeOther, page)
	stored, err := pipeline.Load(context.Background(), harness.server.workspace(), "player")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Generation.ComposeYAML, "/mnt/media") || !stored.Report.Blocked() {
		t.Fatalf("the host path was mounted before its request was granted:\n%s", stored.Generation.ComposeYAML)
	}
	response, page = harness.get("/projects/player/review")
	status(t, response, http.StatusOK, page)
	harness.remember(page)
	grant := ir.Need{Capability: ir.NeedBindMount, Service: "app", Detail: "/mnt/media"}.Grant()
	if !strings.Contains(page, `name="need" value="`+grant+`"`) || !strings.Contains(page, "you chose the host path /mnt/media for /media") {
		t.Fatal("Needs does not offer the request for the host path")
	}
	response, page = harness.post("/projects/player/review", form(grant))
	status(t, response, http.StatusSeeOther, page)
	if stored, err = pipeline.Load(context.Background(), harness.server.workspace(), "player"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"/srv/docker/player/config:/config"`, `"/mnt/media:/media:ro"`, `"db:/var/lib/postgresql/data"`} {
		if !strings.Contains(stored.Generation.ComposeYAML, want) {
			t.Fatalf("compose.yaml lacks %s:\n%s", want, stored.Generation.ComposeYAML)
		}
	}
	if stored.Report.Blocked() || len(stored.Options.Mounts) != 2 {
		t.Fatalf("after granting: blocked %v, choices %+v", stored.Report.Blocked(), stored.Options.Mounts)
	}
	if unchanged := mountChoices(form(grant), stored.Plan); len(unchanged) != 0 {
		t.Fatalf("the page sent back unchanged still chooses %+v", unchanged)
	}
	writable := form(grant)
	writable.Del(mountReadOnly + "app:/media")
	if changed := mountChoices(writable, stored.Plan); len(changed) != 1 || changed["app:/media"].Mode != pipeline.MountReadWrite {
		t.Fatalf("unticking read-only: %+v", changed)
	}
}
