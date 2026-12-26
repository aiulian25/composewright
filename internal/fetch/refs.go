package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aiulian25/composewright/internal/netguard"
)

const (
	headsNamespace = "heads/"
	tagsNamespace  = "tags/"
	refsPrefix     = "refs/"
	// refPageSize is the most refs GitHub lists at once; a full page may
	// have more behind it.
	refPageSize      = 100
	matchingRefsPath = "/git/matching-refs/"
	refPageQuery     = "?per_page="
	commitObject     = "commit"
	maxRefListBytes  = 1 << 20
	// refCacheLife is how long a repository's listed refs are reused: long
	// enough for a run that stops to ask and starts again, short enough
	// that a branch pushed meanwhile is seen.
	refCacheLife    = time.Minute
	refCacheEntries = 64

	ambiguousRefMessage = "ambiguous tree/blob link; choose one in Reference (--ref): %s"
	refChoiceLabel      = "%s (path %q)"
	refChoiceJoiner     = "; "
)

// RefChoice is one way to read a tree or blob link: the ref it would name
// and the path left after it.
type RefChoice struct {
	Ref  string
	Path string
}

// AmbiguousRef means a tree or blob link can be read in more than one way:
// a branch and a tag share a name, or a branch name reaches into what
// could be the path. Choices lists each reading; naming one as the ref
// settles it.
type AmbiguousRef struct {
	Choices []RefChoice
}

func (ambiguous *AmbiguousRef) Error() string {
	labels := make([]string, 0, len(ambiguous.Choices))
	for _, choice := range ambiguous.Choices {
		labels = append(labels, fmt.Sprintf(refChoiceLabel, choice.Ref, choice.Path))
	}
	return fmt.Sprintf(ambiguousRefMessage, strings.Join(labels, refChoiceJoiner))
}

// refListing is what a code host lists of one namespace of a repository's
// refs, heads/ or tags/, under a prefix.
type refListing struct {
	// commits are the refs that point at a commit, by name without the
	// namespace.
	commits map[string]string
	// indirect are the refs that point at something else, such as an
	// annotated tag: the commit has to be asked for.
	indirect map[string]bool
	// complete is false when the host may hold more refs than it listed.
	complete bool
}

// refLookup answers which commit a ref names with as few requests as it
// can: the branches and the tags that could match a link are listed once
// each, and only what the listings cannot settle is asked ref by ref. No
// ref is asked about twice.
type refLookup struct {
	// prefix is what every candidate ref of the link starts with.
	prefix string
	list   func(namespace, prefix string) (refListing, error)
	single refResolver
	listed map[string]*refListing
	asked  map[string]refAnswer
}

type refAnswer struct {
	commit string
	found  bool
}

func newRefLookup(prefix string, list func(namespace, prefix string) (refListing, error), single refResolver) *refLookup {
	return &refLookup{prefix: prefix, list: list, single: single, listed: map[string]*refListing{}, asked: map[string]refAnswer{}}
}

func (lookup *refLookup) resolve(ref string) (string, bool, error) {
	if answer, known := lookup.asked[ref]; known {
		return answer.commit, answer.found, nil
	}
	commit, found, err := lookup.find(ref)
	if err != nil {
		return "", false, err
	}
	lookup.asked[ref] = refAnswer{commit: commit, found: found}
	return commit, found, nil
}

func (lookup *refLookup) find(ref string) (string, bool, error) {
	for _, namespace := range []string{headsNamespace, tagsNamespace} {
		name, inNamespace := strings.CutPrefix(ref, namespace)
		if !inNamespace || !strings.HasPrefix(name, lookup.prefix) {
			continue
		}
		listing := lookup.listing(namespace)
		if commit, direct := listing.commits[name]; direct {
			return commit, true, nil
		}
		if listing.complete && !listing.indirect[name] {
			return "", false, nil
		}
	}
	return lookup.single(ref)
}

// listing lists a namespace once. A host that cannot list leaves every ref
// to be asked for by itself, as before.
func (lookup *refLookup) listing(namespace string) *refListing {
	if listed, done := lookup.listed[namespace]; done {
		return listed
	}
	listed, err := lookup.list(namespace, lookup.prefix)
	if err != nil {
		listed = refListing{}
	}
	lookup.listed[namespace] = &listed
	return &listed
}

// refCache keeps the refs listed of repositories for a short while.
type refCache struct {
	mutex   sync.Mutex
	entries map[string]cachedListing
	now     func() time.Time
}

type cachedListing struct {
	listing refListing
	kept    time.Time
}

var listedRefs = &refCache{entries: map[string]cachedListing{}, now: time.Now}

// key names a listing by its address and by who asked: a token may see
// refs an anonymous request does not.
func refCacheKey(address, token string) string {
	return fmt.Sprintf("%s#%x", address, sha256.Sum256([]byte(token)))
}

func (cache *refCache) get(key string) (refListing, bool) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	entry, found := cache.entries[key]
	if !found || cache.now().Sub(entry.kept) > refCacheLife {
		delete(cache.entries, key)
		return refListing{}, false
	}
	return entry.listing, true
}

func (cache *refCache) put(key string, listing refListing) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if len(cache.entries) >= refCacheEntries {
		// ponytail: emptied whole when full; evict the oldest entry if
		// many repositories are ever resolved within a minute.
		cache.entries = map[string]cachedListing{}
	}
	cache.entries[key] = cachedListing{listing: listing, kept: cache.now()}
}

// githubRefListing lists a repository's branches or tags that start with
// prefix in one request, through the guarded SCM client.
func githubRefListing(ctx context.Context, guard *netguard.Guard, token string, location GitHubLocation, namespace, prefix string) (refListing, error) {
	address := repositoryAPI(location.Owner, location.Repository) + matchingRefsPath + namespace + escapePath(prefix) + refPageQuery + fmt.Sprint(refPageSize)
	key := refCacheKey(address, token)
	if listing, kept := listedRefs.get(key); kept {
		return listing, nil
	}
	response, err := githubGet(ctx, guard, token, address)
	if err != nil {
		return refListing{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return refListing{}, fmt.Errorf(statusError, location.Owner+"/"+location.Repository, response.Status)
	}
	body, err := netguard.ReadBody(response, maxRefListBytes)
	if err != nil {
		return refListing{}, err
	}
	var listed []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		return refListing{}, err
	}
	listing := refListing{commits: map[string]string{}, indirect: map[string]bool{}, complete: len(listed) < refPageSize}
	for _, entry := range listed {
		name, inNamespace := strings.CutPrefix(entry.Ref, refsPrefix+namespace)
		switch {
		case !inNamespace:
		case entry.Object.Type == commitObject && commitPattern.MatchString(entry.Object.SHA):
			listing.commits[name] = entry.Object.SHA
		default:
			listing.indirect[name] = true
		}
	}
	listedRefs.put(key, listing)
	return listing, nil
}

// githubCommitOf asks GitHub which commit one ref names.
func githubCommitOf(ctx context.Context, guard *netguard.Guard, token string, location GitHubLocation, ref string) (string, bool, error) {
	response, err := githubGetAs(ctx, guard, token, repositoryAPI(location.Owner, location.Repository)+"/commits/"+url.PathEscape(ref), "application/vnd.github.sha")
	if err != nil {
		return "", false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return "", false, nil
	}
	if err := githubStatus(response, location.Owner, location.Repository); err != nil {
		return "", false, err
	}
	body, err := netguard.ReadBody(response, 128)
	return strings.TrimSpace(string(body)), true, err
}
