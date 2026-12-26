package rules

import (
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/images"
	"github.com/aiulian25/composewright/internal/ir"
)

func TestApplyImages(t *testing.T) {
	appImage := ir.Image{Registry: "docker.io", Repository: "example/app", Tag: "1.0"}
	dbImage := ir.Image{Registry: "docker.io", Repository: "library/postgres", Tag: "18"}
	plan := &ir.IR{Services: []ir.Service{
		{Name: "app", Role: ir.RoleApp, Image: appImage,
			Healthcheck: ir.Healthcheck{Test: []string{"CMD", "guess"}, Provenance: ir.Provenance{Source: ir.SourceDockerfile}}},
		{Name: "db", Role: ir.RoleDB, Image: dbImage,
			Volumes:     []ir.Volume{{Name: "db-data", ContainerPath: "/var/lib/postgresql/data", Provenance: ir.Provenance{Source: ir.SourceSidecarRule}}},
			Healthcheck: ir.Healthcheck{Test: []string{"CMD", "pg_isready"}, Provenance: ir.Provenance{Source: ir.SourceCompose}}},
	}}
	digest := "sha256:" + strings.Repeat("a", 64)
	inspected := map[string]images.Metadata{
		ImageKey(appImage): {Reference: "docker.io/example/app:1.0", Digest: digest, ConfigRead: true, Source: "https://github.com/someone/else",
			ExposedPorts: []string{"8080/tcp"}, Volumes: []string{"/data"}, Healthcheck: []string{"CMD-SHELL", "curl -f http://localhost:$PORT/"}},
		ImageKey(dbImage): {Reference: "docker.io/library/postgres:18", Digest: digest, ConfigRead: true, Source: "https://github.com/docker-library/postgres",
			Volumes: []string{"/var/lib/postgresql"}, Healthcheck: []string{"CMD", "image-check"}},
	}
	ApplyImages(plan, inspected, "https://github.com/example/app")
	app, db := plan.Services[0], plan.Services[1]
	if app.Image.Digest != digest || app.Healthcheck.Test[1] != "curl -f http://localhost:$$PORT/" || app.Healthcheck.Provenance.Source != ir.SourceOCILabel {
		t.Fatalf("app not enriched: %+v", app)
	}
	if len(app.Ports) != 1 || !app.Ports[0].Publish || app.Volumes[0].ContainerPath != "/data" {
		t.Fatalf("app ports/volumes: %+v", app)
	}
	if len(app.Notes) != 1 || !strings.Contains(app.Notes[0], "someone/else") {
		t.Fatalf("source label mismatch not reported: %v", app.Notes)
	}
	if db.Healthcheck.Test[1] != "pg_isready" || db.Volumes[0].ContainerPath != "/var/lib/postgresql" || len(db.Notes) != 0 {
		t.Fatalf("db: compose healthcheck must win, data path must follow the image, no label note: %+v", db)
	}
}

// TestSourceLabelMatchesTheRepository: the app image's source label is held
// against the repository, whichever of its links the source was read from;
// another repository is still reported.
func TestSourceLabelMatchesTheRepository(t *testing.T) {
	const root, label = "https://github.com/example/app", "https://github.com/Example/App.git"
	image := ir.Image{Registry: "ghcr.io", Repository: "example/app", Tag: "1.0"}
	cases := []struct {
		name    string
		source  string
		matches bool
	}{
		{"root link", root, true},
		{"tree link to a folder", root + "/tree/main/apps/web", true},
		{"tree link to a ref", root + "/tree/v1.0", true},
		{"blob link to a file", root + "/blob/main/deploy/compose.yaml", true},
		{"another repository", "https://github.com/example/other", false},
		{"a folder of another repository", "https://github.com/example/other/tree/main/app", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			plan := &ir.IR{Services: []ir.Service{{Name: "app", Role: ir.RoleApp, Image: image}}}
			inspected := map[string]images.Metadata{ImageKey(image): {Reference: image.TaggedReference(), ConfigRead: true, Source: label}}
			source := &fetch.Source{URL: testCase.source}
			ApplyImages(plan, inspected, source.RepositoryURL())
			matched := len(plan.Services[0].Notes) == 0 && len(plan.Evidence) == 1
			if matched != testCase.matches {
				t.Fatalf("matched %v, want %v: notes %v", matched, testCase.matches, plan.Services[0].Notes)
			}
			if !testCase.matches && !strings.Contains(plan.Services[0].Notes[0], "not "+source.RepositoryURL()+";") {
				t.Fatalf("the note does not name the repository: %v", plan.Services[0].Notes)
			}
		})
	}
}

// TestImageVolumesStayPrivate: two images that both declare /data get two
// volumes, not one shared by accident.
func TestImageVolumesStayPrivate(t *testing.T) {
	first := ir.Image{Registry: "docker.io", Repository: "example/first", Tag: "1"}
	second := ir.Image{Registry: "docker.io", Repository: "example/second", Tag: "1"}
	plan := &ir.IR{Services: []ir.Service{{Name: "first", Image: first}, {Name: "second", Image: second}}}
	inspected := map[string]images.Metadata{
		ImageKey(first):  {Reference: "docker.io/example/first:1", ConfigRead: true, Volumes: []string{"/data"}},
		ImageKey(second): {Reference: "docker.io/example/second:1", ConfigRead: true, Volumes: []string{"/data"}},
	}
	ApplyImages(plan, inspected, "")
	if plan.Services[0].Volumes[0].Name != "data" || plan.Services[1].Volumes[0].Name != "second-data" {
		t.Fatalf("volumes: %+v / %+v", plan.Services[0].Volumes, plan.Services[1].Volumes)
	}
}

// TestImageUser: a fixed non-root user the image declares becomes explicit;
// upstream's user wins, and root or a named user stays implicit.
func TestImageUser(t *testing.T) {
	cases := []struct {
		name, upstream, image, want string
	}{
		{"fixed uid and gid", "", "65532:65532", "65532:65532"},
		{"uid only", "", "1000", "1000"},
		{"root", "", "0:0", ""},
		{"a name", "", "nonroot", ""},
		{"upstream wins", "1001", "65532:65532", "1001"},
	}
	for _, testCase := range cases {
		service := ir.Service{User: testCase.upstream}
		imageUser(&service, images.Metadata{User: testCase.image})
		if service.User != testCase.want {
			t.Errorf("%s: user = %q, want %q", testCase.name, service.User, testCase.want)
		}
	}
}

// TestImageHealthcheckSetsTheProbePath: the image's HEALTHCHECK arrives
// after the rules, and the probe follows the URL it asks.
func TestImageHealthcheckSetsTheProbePath(t *testing.T) {
	appImage := ir.Image{Registry: "docker.io", Repository: "example/app", Tag: "1.0"}
	plan := &ir.IR{Services: []ir.Service{{Name: "app", Role: ir.RoleApp, Image: appImage,
		Ports: []ir.Port{{Container: 8080, Protocol: ir.ProtocolTCP}}}}, Probe: ir.Probe{Service: "app", Port: 8080, Path: defaultProbePath}}
	inspected := map[string]images.Metadata{ImageKey(appImage): {Reference: "docker.io/example/app:1.0", ConfigRead: true,
		Healthcheck: []string{"CMD-SHELL", "wget -qO- http://127.0.0.1:8080/ping || exit 1"}}}
	ApplyImages(plan, inspected, "")
	if plan.Probe.Path != "/ping" || !slices.Equal(plan.Probe.Expect, probeAccepted) {
		t.Fatalf("probe %+v", plan.Probe)
	}
}

// TestImageHealthcheckDropsAnEarlierExpectation: a HEALTHCHECK that takes
// any answer replaces the documented path and its expectation together.
func TestImageHealthcheckDropsAnEarlierExpectation(t *testing.T) {
	appImage := ir.Image{Registry: "docker.io", Repository: "example/app", Tag: "1.0"}
	plan := &ir.IR{Services: []ir.Service{{Name: "app", Role: ir.RoleApp, Image: appImage,
		Ports: []ir.Port{{Container: 8080, Protocol: ir.ProtocolTCP}}}},
		Probe: ir.Probe{Service: "app", Port: 8080, Path: "/healthz", Expect: slices.Clone(probeAccepted)}}
	inspected := map[string]images.Metadata{ImageKey(appImage): {Reference: "docker.io/example/app:1.0", ConfigRead: true,
		Healthcheck: []string{"CMD-SHELL", "curl http://localhost:8080/ || exit 1"}}}
	ApplyImages(plan, inspected, "")
	if plan.Probe.Path != defaultProbePath || len(plan.Probe.Expect) > 0 {
		t.Fatalf("probe %+v", plan.Probe)
	}
}
