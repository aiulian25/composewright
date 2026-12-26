package fetch

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

const (
	httpsScheme     = "https"
	httpScheme      = "http"
	schemeSeparator = "://"
	gitSuffix       = ".git"
	sshUser         = "git@"
	gitlabMarker    = "-"
	giteaSource     = "src"
	githubRawHost   = "raw.githubusercontent.com"
	githubGistHost  = "gist.github.com"
	dockerHubHost   = "hub.docker.com"
	headsPrefix     = "refs/heads/"
	tagsPrefix      = "refs/tags/"
	treePage        = "tree"
	blobPage        = "blob"
	releasesPage    = "releases"
	releaseTagPage  = "tag"
	tagsPage        = "tags"
	commitPage      = "commit"
	commitsPage     = "commits"
	branchPage      = "branch"
	maxLinkLength   = 8192
	// maxNamespaceDepth is how many groups GitLab nests above a project.
	maxNamespaceDepth = 20

	linkTooLong         = "the link is too long to be a repository link"
	linkCredentials     = "the link carries a user name or password; remove it and store a token for %s in Settings instead"
	linkSSH             = "an SSH address is read only for GitHub; give the repository's https link, as https://%s/%s"
	linkFrontPage       = "%s is the code host's front page, not a repository; give a link such as https://%s/<owner>/<repository>"
	linkOwnerOnly       = "%s names an owner or a group, not a repository; add the repository, as https://%s/%s/<repository>"
	linkGist            = "a gist is not a repository; give the link of the repository the app lives in"
	linkImagePage       = "this is an image's page on Docker Hub, not its source; give the link of the repository it is built from"
	linkDownload        = "this links to a downloaded file, not a repository page; give the repository's link, with the branch or tag in Reference"
	linkUnknownPage     = "%q is not a page of a repository composewright reads; give the repository's link, or on GitHub a link to a folder (/tree/...) or a file (/blob/...)"
	linkFolderOffGitHub = "a link into a folder or file is read only for GitHub; give the repository's link, the branch or tag in Reference, and the folder as the app directory"
	linkRawTooShort     = "this raw file link names no file; give the repository's link"
)

// benignPages are the pages of a repository that say nothing about which
// commit or folder is meant: a link to one means the repository.
var benignPages = []string{"issues", "pulls", "pull", "merge_requests", "actions", "pipelines", "wiki", "wikis", "discussions", "projects", "security",
	"pulse", "graphs", "network", "settings", "stargazers", "forks", "watchers", "branches", "packages", "activity", "milestones", "labels", "boards"}

// downloadPages serve files instead of describing the repository.
var downloadPages = []string{"archive", "raw", "download", "releases/download", "zipball", "tarball"}

// Link is a pasted repository link in the form the parsers read, with the
// ref the link itself names, when it names one.
type Link struct {
	// Source is the repository's canonical link, or on GitHub a tree or
	// blob link without its query and fragment.
	Source string
	// Ref is the tag, commit or branch a release, commit or branch page
	// names; empty when the link names none.
	Ref string
}

// Normalize reads a pasted link to a repository on a code host. Different
// spellings of one repository come out as one link: the host in lower
// case without www, no query, fragment, trailing slash or .git, and a page
// of the repository such as its issues reduced to the repository. A link
// to a release, tag or commit keeps that as the ref. A link that is no
// repository is refused with what to give instead; text that is no link at
// all, such as a folder, is returned as it is, unrecognised.
func Normalize(input string) (link Link, recognised bool, err error) {
	text := strings.TrimSpace(input)
	if len(text) > maxLinkLength {
		return Link{}, true, errors.New(linkTooLong)
	}
	if rest, isSSH := strings.CutPrefix(text, sshUser); isSSH {
		return normalizeSSH(text, rest)
	}
	if !strings.Contains(text, schemeSeparator) {
		host, _, _ := strings.Cut(text, "/")
		if _, known := codeHosts[strings.TrimPrefix(strings.ToLower(host), wwwPrefix)]; !known {
			return Link{Source: input}, false, nil
		}
		text = httpsScheme + schemeSeparator + text
	}
	parsed, parseErr := url.Parse(text)
	if parseErr != nil {
		return Link{Source: input}, false, nil //nolint:nilerr // Text that is no URL is left to the other source kinds, which say what they accept.
	}
	if (parsed.Scheme != httpsScheme && parsed.Scheme != httpScheme) || parsed.Hostname() == "" {
		return Link{Source: input}, false, nil
	}
	host := strings.TrimPrefix(strings.ToLower(parsed.Hostname()), wwwPrefix)
	if parsed.User != nil {
		return Link{}, true, fmt.Errorf(linkCredentials, host)
	}
	base := parsed.Scheme + schemeSeparator + host
	if port := parsed.Port(); port != "" {
		base += ":" + port
	}
	segments := pathSegments(parsed.EscapedPath())
	switch host {
	case githubGistHost:
		return Link{}, true, errors.New(linkGist)
	case dockerHubHost:
		return Link{}, true, errors.New(linkImagePage)
	case githubRawHost:
		link, err := rawGitHubLink(segments)
		return link, true, err
	case GitHubHost:
		link, err := githubLink(base, host, segments)
		return link, true, err
	}
	link, err = forgeLink(base, host, segments)
	return link, true, err
}

// normalizeSSH keeps GitHub's SSH address, which is read as it is, and
// says what to give for any other host's.
func normalizeSSH(text, rest string) (Link, bool, error) {
	host, repository, _ := strings.Cut(rest, ":")
	if strings.EqualFold(host, GitHubHost) {
		return Link{Source: text}, true, nil
	}
	return Link{}, true, fmt.Errorf(linkSSH, strings.ToLower(host), strings.TrimSuffix(repository, gitSuffix))
}

// pathSegments are the parts of a URL path, without empty ones and
// without the .git that may end the last.
func pathSegments(escaped string) []string {
	segments := slices.DeleteFunc(strings.Split(escaped, "/"), func(segment string) bool { return segment == "" })
	if last := len(segments) - 1; last >= 0 {
		segments[last] = strings.TrimSuffix(segments[last], gitSuffix)
	}
	return segments
}

func githubLink(base, host string, segments []string) (Link, error) {
	switch len(segments) {
	case 0:
		return Link{}, fmt.Errorf(linkFrontPage, host, host)
	case 1:
		return Link{}, fmt.Errorf(linkOwnerOnly, host+"/"+segments[0], host, segments[0])
	}
	root := base + "/" + segments[0] + "/" + segments[1]
	if len(segments) == 2 {
		return Link{Source: root}, nil
	}
	page, rest := segments[2], segments[3:]
	if page == treePage || page == blobPage {
		// The ref and the path are told apart by asking GitHub.
		return Link{Source: root + "/" + strings.Join(segments[2:], "/")}, nil
	}
	return pageLink(root, page, rest)
}

// rawGitHubLink turns a raw file link into the blob link of the same file.
func rawGitHubLink(segments []string) (Link, error) {
	if len(segments) < 4 {
		return Link{}, errors.New(linkRawTooShort)
	}
	rest := strings.Join(segments[2:], "/")
	for _, prefix := range []string{headsPrefix, tagsPrefix} {
		rest = strings.TrimPrefix(rest, prefix)
	}
	return Link{Source: githubWeb + "/" + segments[0] + "/" + segments[1] + "/" + blobPage + "/" + rest}, nil
}

// forgeLink reads a link on GitLab, Gitea or a host of either: the
// project, under as many groups as GitLab nests, then the page after
// GitLab's /-/ or Gitea's page name.
func forgeLink(base, host string, segments []string) (Link, error) {
	project, page := segments, []string(nil)
	if marker := slices.Index(segments, gitlabMarker); marker >= 0 {
		project, page = segments[:marker], segments[marker+1:]
	} else if len(segments) > 2 && isRepositoryPage(segments[2]) {
		project, page = segments[:2], segments[2:]
	}
	switch {
	case len(project) == 0:
		return Link{}, fmt.Errorf(linkFrontPage, host, host)
	case len(project) == 1:
		return Link{}, fmt.Errorf(linkOwnerOnly, host+"/"+project[0], host, project[0])
	case len(project) > maxNamespaceDepth+1:
		return Link{}, fmt.Errorf(linkUnknownPage, strings.Join(project, "/"))
	}
	root := base + "/" + strings.Join(project, "/")
	if len(page) == 0 {
		return Link{Source: root}, nil
	}
	return pageLink(root, page[0], page[1:])
}

// isRepositoryPage reports whether a path part after owner/name is a page
// of the repository and not a deeper group.
func isRepositoryPage(segment string) bool {
	pages := []string{giteaSource, treePage, blobPage, releasesPage, tagsPage, commitPage, commitsPage}
	return slices.Contains(pages, segment) || slices.Contains(benignPages, segment) || slices.Contains(downloadPages, segment)
}

// pageLink reads the page of the repository at root: one that names a tag
// or commit gives the ref; one that says nothing of either gives the
// repository; a download or a folder is refused with what to give.
func pageLink(root, page string, rest []string) (Link, error) {
	joined := strings.Join(rest, "/")
	unescaped, err := url.PathUnescape(joined)
	if err != nil {
		return Link{}, fmt.Errorf(linkUnknownPage, page)
	}
	names := len(rest) > 0
	switch {
	case page == releasesPage && names && rest[0] == releaseTagPage && len(rest) > 1:
		return refLink(root, strings.TrimPrefix(unescaped, releaseTagPage+"/"))
	case page == releasesPage && names && rest[0] == "download":
		return Link{}, errors.New(linkDownload)
	case page == releasesPage && len(rest) == 1 && rest[0] != "latest":
		return refLink(root, unescaped)
	case page == releasesPage, page == tagsPage && !names, page == commitsPage && !names:
		return Link{Source: root}, nil
	case (page == tagsPage || page == commitPage || page == commitsPage) && names:
		return refLink(root, unescaped)
	case page == giteaSource && len(rest) == 2 && slices.Contains([]string{branchPage, releaseTagPage, commitPage}, rest[0]):
		return refLink(root, strings.TrimPrefix(unescaped, rest[0]+"/"))
	case page == treePage && len(rest) == 1:
		return refLink(root, unescaped)
	case page == giteaSource, page == treePage, page == blobPage:
		return Link{}, errors.New(linkFolderOffGitHub)
	case slices.Contains(downloadPages, page):
		return Link{}, errors.New(linkDownload)
	case slices.Contains(benignPages, page):
		return Link{Source: root}, nil
	}
	return Link{}, fmt.Errorf(linkUnknownPage, page)
}

func refLink(root, ref string) (Link, error) {
	if !validRef(ref) {
		return Link{}, fmt.Errorf(invalidRef, ref)
	}
	return Link{Source: root, Ref: ref}, nil
}
