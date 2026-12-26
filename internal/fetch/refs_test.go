package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiulian25/composewright/internal/netguard"
)

const (
	branchCommit = "1111111111111111111111111111111111111111"
	tagCommit    = "2222222222222222222222222222222222222222"
)

// countedRefs is a repository's refs behind a listing and a ref-by-ref
// question, counting how often each is asked.
type countedRefs struct {
	heads, tags  refListing
	singles      map[string]string
	listErr      error
	lists, asked int
	askedRefs    []string
}

func (refs *countedRefs) list(namespace, _ string) (refListing, error) {
	refs.lists++
	if refs.listErr != nil {
		return refListing{}, refs.listErr
	}
	if namespace == headsNamespace {
		return refs.heads, nil
	}
	return refs.tags, nil
}

func (refs *countedRefs) single(ref string) (string, bool, error) {
	refs.asked++
	refs.askedRefs = append(refs.askedRefs, ref)
	commit, found := refs.singles[ref]
	return commit, found, nil
}

func listingOf(complete bool, commits map[string]string, indirect ...string) refListing {
	listing := refListing{commits: commits, indirect: map[string]bool{}, complete: complete}
	for _, name := range indirect {
		listing.indirect[name] = true
	}
	return listing
}

// TestRefLookupListsOnceInsteadOfProbing: a link six folders deep is
// settled by two listings, where each possible split used to cost two
// requests; the answer is the same.
func TestRefLookupListsOnceInsteadOfProbing(t *testing.T) {
	location, _, _ := ParseGitHubLocation("https://github.com/acme/mono/tree/feature/new/apps/api/deploy/prod")
	refs := &countedRefs{heads: listingOf(true, map[string]string{"feature/new": branchCommit, "feature-flags": tagCommit}), tags: listingOf(true, map[string]string{})}
	lookup := newRefLookup(location.Parts[0], refs.list, refs.single)
	selected, err := resolveTree(location, "", lookup.resolve)
	if err != nil || selected.Ref != "heads/feature/new" || selected.Path != "apps/api/deploy/prod" || selected.Commit != branchCommit {
		t.Fatalf("selection %+v %v", selected, err)
	}
	if refs.lists != 2 || refs.asked != 0 {
		t.Fatalf("%d listings and %d single questions, want 2 and 0", refs.lists, refs.asked)
	}
	probed := 0
	if _, err := resolveTree(location, "", func(ref string) (string, bool, error) {
		probed++
		return branchCommit, ref == "heads/feature/new", nil
	}); err != nil || probed != 2*len(location.Parts) {
		t.Fatalf("ref by ref it takes %d questions: %v", probed, err)
	}
}

// TestRefLookupAsksOnlyWhatListingsLeaveOpen: an annotated tag, a listing
// that may be partial and a host that cannot list are each asked ref by
// ref, never twice, and a failed listing changes no answer.
func TestRefLookupAsksOnlyWhatListingsLeaveOpen(t *testing.T) {
	location, _, _ := ParseGitHubLocation("https://github.com/acme/mono/tree/v2/docs")
	annotated := &countedRefs{heads: listingOf(true, map[string]string{}), tags: listingOf(true, map[string]string{}, "v2"), singles: map[string]string{"tags/v2": tagCommit}}
	lookup := newRefLookup(location.Parts[0], annotated.list, annotated.single)
	selected, err := resolveTree(location, "", lookup.resolve)
	if err != nil || selected.Ref != "tags/v2" || selected.Commit != tagCommit || selected.Path != "docs" {
		t.Fatalf("an annotated tag: %+v %v", selected, err)
	}
	if _, _, err := lookup.resolve("tags/v2"); err != nil || annotated.asked != 1 || strings.Join(annotated.askedRefs, ",") != "tags/v2" {
		t.Fatalf("asked %v", annotated.askedRefs)
	}

	partial := &countedRefs{heads: listingOf(false, map[string]string{"v2": branchCommit}), tags: listingOf(true, map[string]string{})}
	lookup = newRefLookup(location.Parts[0], partial.list, partial.single)
	if selected, err = resolveTree(location, "", lookup.resolve); err != nil || selected.Ref != "heads/v2" {
		t.Fatalf("a partial listing: %+v %v", selected, err)
	}
	if !strings.Contains(strings.Join(partial.askedRefs, ","), "heads/v2/docs") {
		t.Fatalf("a ref a partial listing lacks was taken as absent: %v", partial.askedRefs)
	}

	unlisted := &countedRefs{listErr: errors.New("no listing"), singles: map[string]string{"heads/v2": branchCommit}}
	lookup = newRefLookup(location.Parts[0], unlisted.list, unlisted.single)
	if selected, err = resolveTree(location, "", lookup.resolve); err != nil || selected.Ref != "heads/v2" || unlisted.lists != 2 {
		t.Fatalf("a host that cannot list: %+v %v after %d listings", selected, err, unlisted.lists)
	}
}

// TestAmbiguousRefListsItsChoices: a branch and a tag of one name, or a
// branch that reaches into the path, come back as choices, each naming the
// ref that settles it.
func TestAmbiguousRefListsItsChoices(t *testing.T) {
	location, _, _ := ParseGitHubLocation("https://github.com/acme/mono/tree/release/apps")
	refs := &countedRefs{heads: listingOf(true, map[string]string{"release": branchCommit, "release/apps": branchCommit}), tags: listingOf(true, map[string]string{"release": tagCommit})}
	_, err := resolveTree(location, "", newRefLookup(location.Parts[0], refs.list, refs.single).resolve)
	var ambiguous *AmbiguousRef
	if !errors.As(err, &ambiguous) {
		t.Fatalf("no structured choices: %v", err)
	}
	want := []RefChoice{{Ref: "heads/release", Path: "apps"}, {Ref: "tags/release", Path: "apps"}, {Ref: "heads/release/apps", Path: ""}}
	if len(ambiguous.Choices) != len(want) {
		t.Fatalf("choices %+v", ambiguous.Choices)
	}
	for index, choice := range want {
		if ambiguous.Choices[index] != choice {
			t.Fatalf("choice %d is %+v, want %+v", index, ambiguous.Choices[index], choice)
		}
		settled, err := resolveTree(location, choice.Ref, newRefLookup(location.Parts[0], refs.list, refs.single).resolve)
		if err != nil || settled.Ref != choice.Ref || settled.Path != choice.Path {
			t.Fatalf("naming %s did not settle it: %+v %v", choice.Ref, settled, err)
		}
	}
	if !strings.Contains(err.Error(), `heads/release (path "apps")`) || !strings.Contains(err.Error(), "--ref") {
		t.Fatalf("the message: %v", err)
	}
}

// TestGitHubRefListingIsAskedOnceAndKeptBriefly: over HTTP a tree link
// costs two listing requests and no ref-by-ref one; a second resolution
// within the minute costs none; another token and a later time ask again.
func TestGitHubRefListingIsAskedOnceAndKeptBriefly(t *testing.T) {
	var mutex sync.Mutex
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mutex.Lock()
		asked = append(asked, request.URL.Path)
		mutex.Unlock()
		type object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		}
		type listed struct {
			Ref    string `json:"ref"`
			Object object `json:"object"`
		}
		switch request.URL.Path {
		case "/repos/acme/mono/git/matching-refs/heads/feature":
			_ = json.NewEncoder(writer).Encode([]listed{{Ref: "refs/heads/feature/new", Object: object{SHA: branchCommit, Type: commitObject}}})
		case "/repos/acme/mono/git/matching-refs/tags/feature":
			_ = json.NewEncoder(writer).Encode([]listed{})
		default:
			http.NotFound(writer, request)
		}
	}))
	t.Cleanup(server.Close)
	address, _ := url.Parse(server.URL)
	PointGitHubAt(t, server.URL, server.URL, MaxArchiveBytes)
	guard, err := netguard.New(netguard.Policy{Hosts: map[netguard.Purpose][]string{netguard.SCM: {address.Hostname()}}, PrivateTargets: []string{address.Host}})
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	previous := listedRefs
	listedRefs = &refCache{entries: map[string]cachedListing{}, now: func() time.Time { return clock }}
	t.Cleanup(func() { listedRefs = previous })
	location, _, _ := ParseGitHubLocation("https://github.com/acme/mono/tree/feature/new/apps/api")
	resolve := func(token string) treeSelection {
		t.Helper()
		list := func(namespace, prefix string) (refListing, error) {
			return githubRefListing(context.Background(), guard, token, location, namespace, prefix)
		}
		single := func(ref string) (string, bool, error) {
			return githubCommitOf(context.Background(), guard, token, location, ref)
		}
		selected, err := resolveTree(location, "", newRefLookup(location.Parts[0], list, single).resolve)
		if err != nil || selected.Ref != "heads/feature/new" || selected.Path != "apps/api" || selected.Commit != branchCommit {
			t.Fatalf("selection %+v %v", selected, err)
		}
		return selected
	}
	count := func() int {
		mutex.Lock()
		defer mutex.Unlock()
		return len(asked)
	}
	resolve("")
	if count() != 2 || strings.Contains(strings.Join(asked, " "), "/commits/") {
		t.Fatalf("the first resolution asked %v", asked)
	}
	if resolve(""); count() != 2 {
		t.Fatalf("a second resolution within the minute asked again: %v", asked)
	}
	if resolve("another-token"); count() != 4 {
		t.Fatalf("another token reused what was listed without it: %d requests", count())
	}
	clock = clock.Add(refCacheLife + time.Second)
	if resolve(""); count() != 6 {
		t.Fatalf("an old listing was reused: %d requests", count())
	}
}
