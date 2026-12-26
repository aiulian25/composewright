package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/ir"
)

// TestParseMountChoice: a choice names a mount by service and container
// path and gives it a storage, a host path or the project's default back,
// with the mode after it.
func TestParseMountChoice(t *testing.T) {
	valid := map[string]struct {
		key    string
		choice MountChoice
	}{
		"db:/var/lib/postgresql/data=named": {"db:/var/lib/postgresql/data", MountChoice{Storage: ir.MountNamed}},
		"app:/config/=folder":               {"app:/config", MountChoice{Storage: ir.MountFolder}},
		"app:/media=/mnt/media:ro":          {"app:/media", MountChoice{Storage: ir.MountHostPath, Source: "/mnt/media", Mode: MountReadOnly}},
		"app:/media=/mnt/my media/":         {"app:/media", MountChoice{Storage: ir.MountHostPath, Source: "/mnt/my media"}},
		"app:/data=default:rw":              {"app:/data", MountChoice{Mode: MountReadWrite}},
	}
	for text, want := range valid {
		key, choice, err := ParseMountChoice(text)
		if err != nil || key != want.key || choice != want.choice {
			t.Errorf("ParseMountChoice(%q) = %q, %+v, %v; want %q, %+v", text, key, choice, err, want.key, want.choice)
		}
	}
	for _, text := range []string{"", "app:/data", "app=/mnt/x", ":/data=named", "app:data=named", "app:/data=nowhere", "app:/data=relative/path", "app:/data=host_path"} {
		if key, choice, err := ParseMountChoice(text); err == nil {
			t.Errorf("ParseMountChoice(%q) accepted as %q %+v", text, key, choice)
		}
	}
}

// mediaServer is an app with its own data, a database and a media folder
// upstream mounts read-only.
func mediaServer(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	compose := "services:\n  app:\n    image: ghcr.io/example/player:1.0\n    ports: [\"8080:80\"]\n    volumes:\n      - ./config:/config\n      - ./media:/media:ro\n" +
		"  db:\n    image: docker.io/library/postgres:17\n    environment:\n      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}\n    volumes:\n      - db:/var/lib/postgresql/data\nvolumes:\n  db: {}\n"
	if err := os.WriteFile(filepath.Join(directory, "compose.yaml"), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}

// TestMountChoicesMixStorageInOneStack: with the project kept in folders,
// the database stays a named volume and the media comes read-only from an
// existing host path; that path is not mounted, and the plan is blocked,
// until its exact request is granted; the choices are stored and a
// revision and a regeneration keep them.
func TestMountChoicesMixStorageInOneStack(t *testing.T) {
	ctx := context.Background()
	dependencies := testDependencies(t, &scriptedDocker{})
	dependencies.Config.Profile.Storage.BasePath = "/srv/docker"
	mounts := map[string]MountChoice{
		"db:/var/lib/postgresql/data": {Storage: ir.MountNamed},
		"app:/media":                  {Storage: ir.MountHostPath, Source: "/mnt/media"},
	}
	options := Options{Source: mediaServer(t), Name: "player", Storage: "bind", Mounts: mounts}
	result, err := Generate(ctx, dependencies, options)
	if err != nil {
		t.Fatal(err)
	}
	compose := string(result.Files.Compose)
	if !result.Report.Blocked() || strings.Contains(compose, "/mnt/media") {
		t.Fatalf("an ungranted host path: blocked %v\n%s", result.Report.Blocked(), compose)
	}
	request := ir.Need{Capability: ir.NeedBindMount, Service: "app", Detail: "/mnt/media"}
	asked := slices.ContainsFunc(result.Plan.Needs, func(need ir.Need) bool { return need.Grant() == request.Grant() && need.Reason != "" })
	if !asked {
		t.Fatalf("the plan does not request the host path: %+v", result.Plan.Needs)
	}
	media, _ := result.Plan.Service("app")
	if index := slices.IndexFunc(media.Volumes, func(volume ir.Volume) bool { return volume.ContainerPath == "/media" }); index < 0 || !media.Volumes[index].ReadOnly {
		t.Fatalf("upstream's read-only mark was lost: %+v", media.Volumes)
	}

	stored := load(t, dependencies, "player")
	revision := Revision{ExposeVia: stored.Options.ExposeVia, Networks: stored.Options.Networks, Storage: "bind", AllowNeeds: []string{request.Grant()}}
	revised, err := Revise(ctx, dependencies, "player", revision)
	if err != nil {
		t.Fatal(err)
	}
	compose = string(revised.Files.Compose)
	for _, want := range []string{`"/srv/docker/player/config:/config"`, `"/mnt/media:/media:ro"`, `"db:/var/lib/postgresql/data"`, "\nvolumes:\n  db: {}"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose.yaml lacks %s:\n%s", want, compose)
		}
	}
	if revised.Report.Blocked() || strings.Count(compose, "/mnt/media") != 1 {
		t.Fatalf("the granted stack: blocked %v, findings %+v\n%s", revised.Report.Blocked(), revised.Report.Findings, compose)
	}
	deploy := string(revised.Files.Deploy)
	for _, want := range []string{"deletes them: db.", "mkdir -p -- /srv/docker/player/config", "- /mnt/media, mounted read-only at /media in app"} {
		if !strings.Contains(deploy, want) {
			t.Errorf("DEPLOY.md lacks %q:\n%s", want, deploy)
		}
	}
	if strings.Contains(deploy, "/srv/docker/player/db") {
		t.Errorf("DEPLOY.md prepares a folder for the named database volume:\n%s", deploy)
	}
	kept := load(t, dependencies, "player")
	if len(kept.Options.Mounts) != 2 || kept.Options.Mounts["app:/media"].Source != "/mnt/media" {
		t.Fatalf("the choices were not kept: %+v", kept.Options.Mounts)
	}
	again, err := kept.Regeneration(nil, "")
	if err != nil || len(again.Mounts) != 2 {
		t.Fatalf("a regeneration forgot the choices: %+v %v", again.Mounts, err)
	}

	writable := revision
	writable.Mounts = map[string]MountChoice{"app:/media": {Mode: MountReadWrite}}
	reset, err := Revise(ctx, dependencies, "player", writable)
	if err != nil {
		t.Fatal(err)
	}
	if compose = string(reset.Files.Compose); !strings.Contains(compose, `"/srv/docker/player/media:/media"`) || strings.Contains(compose, "/mnt/media") {
		t.Fatalf("taking the choice back did not return the mount to the project's style, read-write:\n%s", compose)
	}
	if slices.ContainsFunc(reset.Plan.Needs, func(need ir.Need) bool { return need.Capability == ir.NeedBindMount }) {
		t.Fatalf("the host path's request outlived its mount: %+v", reset.Plan.Needs)
	}
	unknown := revision
	unknown.Mounts = map[string]MountChoice{"app:/nowhere": {Storage: ir.MountNamed}}
	if _, err := Revise(ctx, dependencies, "player", unknown); !errors.Is(err, ErrUnknownMount) {
		t.Fatalf("a mount the plan lacks: %v", err)
	}
}
