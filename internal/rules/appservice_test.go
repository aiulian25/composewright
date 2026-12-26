package rules

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/extract"
	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/images"
	"github.com/aiulian25/composewright/internal/ir"
)

// planned builds a plan from files of the repository acme/shop, with the
// main service named when one is, and the images its CI publishes.
func planned(t *testing.T, files map[string]string, appService string, published ...string) *ir.IR {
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
	for _, reference := range published {
		facts.Images = append(facts.Images, extract.ImageMention{Reference: reference, Kind: extract.KindWorkflow,
			Location: extract.Location{File: ".github/workflows/release.yml", Line: 1}})
	}
	source := &fetch.Source{Kind: fetch.SourceLocal, Directory: directory, Owner: "acme", Repository: "shop", URL: "https://github.com/acme/shop"}
	return Build(context.Background(), Input{Facts: facts, Source: source, AppService: appService})
}

func appClaimOf(t *testing.T, plan *ir.IR) string {
	t.Helper()
	index := slices.IndexFunc(plan.Evidence, func(evidence ir.Evidence) bool { return strings.HasPrefix(evidence.Claim, "service ") })
	if index < 0 {
		t.Fatalf("the plan does not say why its app was chosen: %+v", plan.Evidence)
	}
	return plan.Evidence[index].Claim
}

func service(name, image, extra string) string {
	return "  " + name + ":\n    image: " + image + "\n" + extra
}

const (
	publishes = "    ports: [\"8080:80\"]\n"
	needsAPI  = "    depends_on: [api]\n"
)

// TestAppServiceRanksEvidence: the main service is the one the evidence
// names, not the first whose image shares a word with the owner or the
// repository.
func TestAppServiceRanksEvidence(t *testing.T) {
	cases := []struct {
		name    string
		files   map[string]string
		app     string
		because string
	}{
		{"an exact image beats a same-owner sibling listed first",
			map[string]string{"compose.yaml": "services:\n" + service("billing", "ghcr.io/acme/billing:1", publishes) + service("store", "ghcr.io/acme/shop:1", "")},
			"store", reasonAppExact},
		{"an exact image beats a look-alike listed first",
			map[string]string{"compose.yaml": "services:\n" + service("tools", "ghcr.io/other/shop-tools:1", publishes) + service("store", "ghcr.io/acme/shop:1", "")},
			"store", reasonAppExact},
		{"the exposed frontend beats the API and worker of one image",
			map[string]string{"compose.yaml": "services:\n" + service("worker", "ghcr.io/acme/shop:1", needsAPI) + service("api", "ghcr.io/acme/shop:1", "") +
				service("frontend", "ghcr.io/acme/shop:1", publishes+needsAPI)},
			"frontend", reasonAppPorts},
		{"a background job is not the app",
			map[string]string{"compose.yaml": "services:\n" + service("shop-worker", "ghcr.io/vendor/engine:1", "") + service("server", "ghcr.io/vendor/engine:1", "")},
			"server", ""},
		{"a build from the repository beats a look-alike image",
			map[string]string{"compose.yaml": "services:\n" + service("docs", "ghcr.io/someone/workshop-docs:1", "") + "  site:\n    build: .\n", "Dockerfile": "FROM scratch\n"},
			"site", reasonAppBuilt},
		{"generic names leave upstream's order to decide",
			map[string]string{"compose.yaml": "services:\n" + service("app", "ghcr.io/vendor/one:1", "") + service("web", "ghcr.io/vendor/two:1", "")},
			"app", reasonAppOrder},
		{"a database is the app only when nothing else runs",
			map[string]string{"compose.yaml": "services:\n" + service("db", "docker.io/library/postgres:17", publishes) + service("panel", "ghcr.io/vendor/panel:1", "")},
			"panel", ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			plan := planned(t, testCase.files, "")
			app := plan.AppService()
			claim := appClaimOf(t, plan)
			if app == nil || app.Name != testCase.app || !strings.HasPrefix(claim, "service "+testCase.app+" is the app") || !strings.Contains(claim, testCase.because) {
				t.Fatalf("app %+v, claim %q; want %s because %q", app, claim, testCase.app, testCase.because)
			}
		})
	}
}

// TestAppServicePublishedImage: the image the repository's CI publishes
// names the app over a service whose image merely resembles the name.
func TestAppServicePublishedImage(t *testing.T) {
	files := map[string]string{"compose.yaml": "services:\n" + service("helper", "ghcr.io/someone/shopping-helper:1", "") + service("web", "ghcr.io/acme/storefront:1", "")}
	if plan := planned(t, files, ""); plan.AppService().Name != "helper" {
		t.Fatalf("without publication evidence the look-alike should lead: %s", plan.AppService().Name)
	}
	plan := planned(t, files, "", "ghcr.io/acme/storefront")
	if plan.AppService().Name != "web" || !strings.Contains(appClaimOf(t, plan), reasonAppPublished) {
		t.Fatalf("app %s, claim %q", plan.AppService().Name, appClaimOf(t, plan))
	}
}

// TestAppServiceCloseCallAndCorrection: evidence too close to call is
// said on the app, naming the other service; a person naming the main
// service settles it, and a name the file lacks is reported.
func TestAppServiceCloseCallAndCorrection(t *testing.T) {
	files := map[string]string{"compose.yaml": "services:\n" + service("app", "ghcr.io/vendor/one:1", publishes) + service("web", "ghcr.io/vendor/two:1", publishes)}
	plan := planned(t, files, "")
	app := plan.AppService()
	if app.Name != "app" || !slices.ContainsFunc(app.Notes, func(note string) bool { return strings.HasPrefix(note, "web could be the app instead") }) {
		t.Fatalf("a close call was silent: %s %v", app.Name, app.Notes)
	}
	corrected := planned(t, files, "Web")
	chosen := corrected.AppService()
	if chosen.Name != "web" || !strings.Contains(appClaimOf(t, corrected), reasonAppChosen) || len(chosen.Notes) != 0 {
		t.Fatalf("the named service: %s, %q, %v", chosen.Name, appClaimOf(t, corrected), chosen.Notes)
	}
	if other, _ := corrected.Service("app"); other.Role == ir.RoleApp {
		t.Fatalf("the service passed over is still treated as the app: %+v", other)
	}
	missing := planned(t, files, "gone")
	if missing.AppService().Name != "app" || !slices.Contains(missing.PostInstallNotes, "main service gone not found in compose.yaml; the rules chose app") {
		t.Fatalf("a name the file lacks: %v", missing.PostInstallNotes)
	}
	clear := planned(t, map[string]string{"compose.yaml": "services:\n" + service("store", "ghcr.io/acme/shop:1", publishes) + service("billing", "ghcr.io/acme/billing:1", "")}, "")
	if notes := clear.AppService().Notes; slices.ContainsFunc(notes, func(note string) bool { return strings.Contains(note, "could be the app") }) {
		t.Fatalf("a clear choice was called close: %v", notes)
	}
}

// TestLabelledAppHint: when the app's image is labelled as another
// repository's and one other service's as this one's, the plan says which
// service is likely the main one; an image without a label says nothing.
func TestLabelledAppHint(t *testing.T) {
	const repository = "https://github.com/acme/shop"
	first, second := ir.Image{Registry: "ghcr.io", Repository: "vendor/one", Tag: "1"}, ir.Image{Registry: "ghcr.io", Repository: "vendor/two", Tag: "1"}
	build := func() *ir.IR {
		return &ir.IR{Services: []ir.Service{{Name: "app", Role: ir.RoleApp, Image: first}, {Name: "web", Role: ir.RoleWorker, Image: second}}}
	}
	hinted := func(plan *ir.IR) bool {
		return slices.ContainsFunc(plan.Services[0].Notes, func(note string) bool { return strings.HasPrefix(note, "the image of web is labelled") })
	}
	labelled := func(firstSource, secondSource string) map[string]images.Metadata {
		return map[string]images.Metadata{ImageKey(first): {ConfigRead: true, Source: firstSource}, ImageKey(second): {ConfigRead: true, Source: secondSource}}
	}
	plan := build()
	if ApplyImages(plan, labelled("https://github.com/vendor/one", repository), repository); !hinted(plan) {
		t.Fatalf("no hint: %v", plan.Services[0].Notes)
	}
	plan = build()
	if ApplyImages(plan, labelled("", repository), repository); hinted(plan) || len(plan.Services[0].Notes) != 0 {
		t.Fatalf("a missing label was taken as a mismatch: %v", plan.Services[0].Notes)
	}
	plan = build()
	if ApplyImages(plan, labelled(repository, repository), repository); hinted(plan) {
		t.Fatal("a matching app was second-guessed")
	}
	plan = build()
	if ApplyImages(plan, labelled("https://github.com/vendor/one", ""), repository); hinted(plan) {
		t.Fatal("an unlabelled service was named as likely")
	}
}

// TestWorkflowImageMustBeNamedAsTheRepository: a build gets the image the
// repository's CI publishes only when that image is named exactly as the
// repository; a tool or test image the workflows push is not the app.
func TestWorkflowImageMustBeNamedAsTheRepository(t *testing.T) {
	files := map[string]string{"compose.yaml": "services:\n  shop:\n    build: .\n    ports: [\"8080:80\"]\n", "Dockerfile": "FROM scratch\n"}
	for _, tool := range []string{"ghcr.io/acme/shop-test", "ghcr.io/acme/linter", "ghcr.io/other/shop"} {
		if image := planned(t, files, "", tool).AppService().Image; image.Repository != "" {
			t.Fatalf("%s was taken as the app's image: %s", tool, image.Reference())
		}
	}
	image := planned(t, files, "", "ghcr.io/acme/linter", "ghcr.io/acme/shop:1.4.0").AppService().Image
	if image.TaggedReference() != "ghcr.io/acme/shop:1.4.0" || image.Provenance.Source != ir.SourceCIWorkflow {
		t.Fatalf("the published image: %s from %s", image.TaggedReference(), image.Provenance.Source)
	}
}
