package pipeline

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/aiulian25/composewright/internal/config"
	"github.com/aiulian25/composewright/internal/extract"
	"github.com/aiulian25/composewright/internal/fetch"
	"github.com/aiulian25/composewright/internal/intake"
)

const (
	intakeCacheDir = "cache"
	intakeDir      = "intake"
	// The kinds of entry, each the first part of its key.
	keptSourceKind = "source"
	sparseHintKind = "sparse"
	restoredNote   = "the files of this commit were kept from an earlier fetch"
)

// intakeCache is the cache under the data folder; nil without one.
func intakeCache(paths config.Paths) *intake.Cache {
	if paths.DataDir == "" {
		return nil
	}
	return intake.Open(filepath.Join(paths.DataDir, intakeCacheDir, intakeDir))
}

// remoteSource says where options' source is fetched from: the link as
// stored, its host, and whether it is a repository on a code host at all.
// A folder or an upload can change at any time and is never kept.
func remoteSource(options Options) (link, host string, remote bool) {
	if tree, isTree, err := fetch.ParseGitHubLocation(options.Source); err == nil && isTree {
		return tree.URL, fetch.GitHubHost, true
	}
	if location, isRemote := fetch.ParseRepository(options.Source); isRemote {
		return location.URL(), location.Host, true
	}
	return "", "", false
}

// sourceKey names the kept files of one commit of a repository as read
// for one app folder with one token: a private repository's files are
// found only by a run that holds the token they were fetched with.
func sourceKey(dependencies Dependencies, link, host, commit, root string) string {
	return intake.Key(keptSourceKind, link, commit, root, dependencies.Tokens[host])
}

// restoredSource is the source as kept from an earlier fetch, when
// options name a commit, which never changes: a branch or a tag is
// fetched again, as it may have moved.
func restoredSource(dependencies Dependencies, options Options) (*fetch.Source, bool) {
	link, host, remote := remoteSource(options)
	if !remote || dependencies.Guard == nil || !fetch.IsCommit(options.Ref) {
		return nil, false
	}
	directory, meta, found := dependencies.Intake.Tree(sourceKey(dependencies, link, host, options.Ref, options.SourceRoot))
	if !found {
		return nil, false
	}
	var record fetch.Source
	if err := json.Unmarshal(meta, &record); err != nil {
		return nil, false
	}
	record.Ref, record.Note = options.Ref, restoredNote
	return fetch.Restored(record, directory), true
}

// keepSource keeps a fetched repository's files under its commit, and
// notes a repository whose archive was past the limits so that it is read
// file by file at once next time. Failing to keep either costs only the
// next fetch.
func keepSource(dependencies Dependencies, options Options, source *fetch.Source) {
	link, host, remote := remoteSource(options)
	if !remote || !fetch.IsCommit(source.Commit) {
		return
	}
	if meta, err := json.Marshal(source); err == nil {
		root := cmp.Or(source.Subdir, options.SourceRoot)
		_ = dependencies.Intake.KeepTree(sourceKey(dependencies, link, host, source.Commit, root), source.Directory, meta)
	}
	if source.Sparse {
		_ = dependencies.Intake.KeepBlob(sparseHint(dependencies, source, host), []byte(source.Commit))
	}
}

// sparseHint names the note that a repository's archive was past the
// limits.
func sparseHint(dependencies Dependencies, source *fetch.Source, host string) string {
	return intake.Key(sparseHintKind, source.RepositoryURL(), dependencies.Tokens[host])
}

// retrievalOf is what an earlier fetch taught about the repository
// options name.
func retrievalOf(dependencies Dependencies, options Options) fetch.Retrieval {
	link, host, remote := remoteSource(options)
	if !remote {
		return fetch.Retrieval{}
	}
	repository := &fetch.Source{URL: link}
	_, sparse := dependencies.Intake.Blob(sparseHint(dependencies, repository, host))
	return fetch.Retrieval{SparseFirst: sparse}
}

// factsMemo keeps facts between runs, by the files they were read from.
func factsMemo(dependencies Dependencies) *extract.Memo {
	if dependencies.Intake == nil {
		return nil
	}
	return &extract.Memo{Store: dependencies.Intake, Release: dependencies.Version}
}

// openKept is openSource, taking a commit's files as kept when they are
// and keeping what it fetches.
func openKept(ctx context.Context, dependencies Dependencies, options Options) (*fetch.Source, error) {
	if source, kept := restoredSource(dependencies, options); kept {
		return source, nil
	}
	source, err := openSource(ctx, dependencies, options)
	if err != nil {
		return nil, err
	}
	keepSource(dependencies, options, source)
	return source, nil
}
