package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/intake"
)

// TestRegenerationReusesTheKeptCommit: a repository fetched once is kept
// by its commit, so generating the project again asks its code host
// nothing; a branch is fetched again, as it may have moved; a run holding
// another token does not find files fetched with the first; and a release
// of composewright that reads files otherwise reads them again.
func TestRegenerationReusesTheKeptCommit(t *testing.T) {
	ctx := context.Background()
	host := newGiteaHost(t)
	dependencies := testDependencies(t, &scriptedDocker{})
	dependencies.Guard = host.guard
	dependencies.Intake = intake.Open(filepath.Join(t.TempDir(), "cache"))
	address := strings.TrimPrefix(host.server.URL, "http://")
	hostname, _, _ := strings.Cut(address, ":")
	options := Options{Source: host.server.URL + forgeRepository, StopAfter: StageRender}
	first, err := Generate(ctx, dependencies, options)
	if err != nil || first.Source.Commit != forgeCommit || len(host.askedRefs()) != 1 {
		t.Fatalf("the first generation: %v, asked %v", err, host.askedRefs())
	}
	stored := load(t, dependencies, notesProject)
	again, err := stored.Regeneration(nil, "")
	if err != nil || again.Ref != forgeCommit {
		t.Fatalf("the regeneration's ref: %q %v", again.Ref, err)
	}
	again.StopAfter = StageRender
	regenerated, err := Generate(ctx, dependencies, again)
	if err != nil {
		t.Fatal(err)
	}
	if asked := host.askedRefs(); len(asked) != 1 {
		t.Fatalf("an unchanged regeneration fetched again: %v", asked)
	}
	if string(regenerated.Files.Compose) != string(first.Files.Compose) || regenerated.Source.Commit != forgeCommit ||
		regenerated.Source.Kind != fetch.SourceGitea || regenerated.Source.Note != restoredNote {
		t.Fatalf("the regeneration from kept files: %+v", regenerated.Source)
	}
	if _, err := os.Stat(regenerated.Source.Directory); !os.IsNotExist(err) {
		t.Fatalf("the copy of the kept files was left behind: %v", err)
	}

	branch := options
	branch.Ref, branch.Name = "main", notesProject
	if _, err := Generate(ctx, dependencies, branch); err != nil {
		t.Fatal(err)
	}
	if asked := host.askedRefs(); len(asked) != 2 || asked[1] != "main" {
		t.Fatalf("a branch was taken from the cache without asking: %v", asked)
	}

	other := dependencies
	other.Tokens = map[string]string{hostname: "another-token"}
	if _, err := Generate(ctx, other, again); err != nil {
		t.Fatal(err)
	}
	if asked := host.askedRefs(); len(asked) != 3 || asked[2] != forgeCommit {
		t.Fatalf("a run with another token found files fetched without it: %v", asked)
	}
	if _, err := Generate(ctx, other, again); err != nil || len(host.askedRefs()) != 3 {
		t.Fatalf("the files kept for that token were not reused: %v %v", host.askedRefs(), err)
	}

	offline := dependencies
	offline.Guard = nil
	if _, err := Generate(ctx, offline, again); err == nil {
		t.Fatal("an offline run read a repository from the cache")
	}
	none := dependencies
	none.Intake = nil
	if _, err := Generate(ctx, none, again); err != nil || len(host.askedRefs()) != 4 {
		t.Fatalf("a run without a cache: %v, asked %v", err, host.askedRefs())
	}
}

// TestFactsAreTakenAsKeptForUnchangedFiles: a second generation from the
// same folder takes its facts as kept; a file that changes is read again;
// another release reads everything again.
func TestFactsAreTakenAsKeptForUnchangedFiles(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	compose := filepath.Join(directory, "compose.yaml")
	if err := os.WriteFile(compose, []byte(notesCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	dependencies := testDependencies(t, &scriptedDocker{})
	cache := filepath.Join(t.TempDir(), "cache")
	dependencies.Intake = intake.Open(cache)
	options := Options{Source: directory, Name: notesProject, StopAfter: StageRender}
	kept := func() []string {
		t.Helper()
		entries, err := filepath.Glob(filepath.Join(cache, "facts", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	first, err := Generate(ctx, dependencies, options)
	if err != nil || len(kept()) != 1 {
		t.Fatalf("the first generation kept %d sets of facts: %v", len(kept()), err)
	}
	// A mark put in the kept facts shows in the next run only if they
	// were taken as kept.
	blob := kept()[0]
	content, err := os.ReadFile(blob)
	if err != nil {
		t.Fatal(err)
	}
	marked := strings.Replace(string(content), `"problems":null`, `"problems":["taken as kept"]`, 1)
	if marked == string(content) {
		t.Fatalf("the kept facts have no problems field to mark: %.200s", content)
	}
	if err := os.WriteFile(blob, []byte(marked), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := Generate(ctx, dependencies, options)
	if err != nil || len(second.Facts.Problems) != 1 || second.Facts.Problems[0] != "taken as kept" || len(kept()) != 1 {
		t.Fatalf("the second generation read the files again: %v %v", second.Facts.Problems, err)
	}
	if string(second.Files.Compose) != string(first.Files.Compose) {
		t.Fatal("kept facts gave another plan")
	}
	if err := os.WriteFile(compose, []byte(strings.Replace(notesCompose, "1.27", "1.28", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := Generate(ctx, dependencies, options)
	if err != nil || len(changed.Facts.Problems) != 0 || !strings.Contains(string(changed.Files.Compose), "nginx:1.28") || len(kept()) != 2 {
		t.Fatalf("a changed file was not read again: %v, %d kept", err, len(kept()))
	}
	newer := dependencies
	newer.Version = "next"
	if _, err := Generate(ctx, newer, options); err != nil || len(kept()) != 3 {
		t.Fatalf("another release took the facts as kept: %v, %d kept", err, len(kept()))
	}
}

// TestSparseRepositoryIsRememberedPerToken: a repository whose archive
// was past the limits is read file by file at once the next time, for
// the token it was fetched with and no other.
func TestSparseRepositoryIsRememberedPerToken(t *testing.T) {
	dependencies := Dependencies{Intake: intake.Open(filepath.Join(t.TempDir(), "cache")), Tokens: map[string]string{fetch.GitHubHost: "token"}}
	options := Options{Source: "https://github.com/acme/huge"}
	if retrievalOf(dependencies, options).SparseFirst {
		t.Fatal("a repository never fetched is read file by file")
	}
	directory := t.TempDir()
	source := &fetch.Source{Kind: fetch.SourceGitHub, URL: "https://github.com/acme/huge", Commit: forgeCommit, Directory: directory, Sparse: true}
	keepSource(dependencies, options, source)
	if !retrievalOf(dependencies, options).SparseFirst {
		t.Fatal("a repository past the limits was not remembered")
	}
	folder := Options{Source: "https://github.com/acme/huge/tree/main/apps/web"}
	if !retrievalOf(dependencies, folder).SparseFirst {
		t.Fatal("a folder of that repository is fetched by its archive again")
	}
	other := dependencies
	other.Tokens = map[string]string{fetch.GitHubHost: "another"}
	if retrievalOf(other, options).SparseFirst || retrievalOf(dependencies, Options{Source: "https://github.com/acme/small"}).SparseFirst {
		t.Fatal("the note reached another token or another repository")
	}
	if retrievalOf(dependencies, Options{Source: directory}).SparseFirst {
		t.Fatal("a folder on this machine has a retrieval note")
	}
}
