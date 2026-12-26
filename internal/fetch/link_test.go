package fetch

import (
	"strings"
	"testing"
)

// TestNormalizeGivesOneLinkPerRepository: the spellings people paste of
// one repository come out as one link, with the tag, commit or branch a
// page names kept as the ref.
func TestNormalizeGivesOneLinkPerRepository(t *testing.T) {
	const github, gitlab, nested, codeberg = "https://github.com/miniflux/v2", "https://gitlab.com/group/project", "https://gitlab.com/group/sub/deep/project", "https://codeberg.org/forgejo/forgejo"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	cases := map[string]Link{
		github:                   {Source: github},
		"github.com/miniflux/v2": {Source: github},
		"  https://www.GitHub.com/miniflux/v2/  ": {Source: github},
		github + ".git":                            {Source: github},
		github + "?tab=readme-ov-file":             {Source: github},
		github + "#installation":                   {Source: github},
		github + "/issues/1234":                    {Source: github},
		github + "/pull/9/files":                   {Source: github},
		github + "/actions/workflows/ci.yml":       {Source: github},
		github + "/wiki":                           {Source: github},
		github + "/releases":                       {Source: github},
		github + "/releases/latest":                {Source: github},
		github + "/tags":                           {Source: github},
		github + "/releases/tag/2.2.6":             {Source: github, Ref: "2.2.6"},
		github + "/releases/tag/server%2Fv1.0":     {Source: github, Ref: "server/v1.0"},
		github + "/commit/" + commit:               {Source: github, Ref: commit},
		github + "/commits/main":                   {Source: github, Ref: "main"},
		github + "/tree/main/packaging?plain=1#L4": {Source: github + "/tree/main/packaging"},
		github + "/blob/main/contrib/compose.yml":  {Source: github + "/blob/main/contrib/compose.yml"},
		"https://raw.githubusercontent.com/miniflux/v2/main/contrib/compose.yml":            {Source: github + "/blob/main/contrib/compose.yml"},
		"https://raw.githubusercontent.com/miniflux/v2/refs/heads/main/contrib/compose.yml": {Source: github + "/blob/main/contrib/compose.yml"},
		"git@github.com:miniflux/v2.git":                                                    {Source: "git@github.com:miniflux/v2.git"},

		gitlab:                                    {Source: gitlab},
		"gitlab.com/group/project/":               {Source: gitlab},
		gitlab + ".git":                           {Source: gitlab},
		gitlab + "/-/issues/5":                    {Source: gitlab},
		gitlab + "/-/merge_requests":              {Source: gitlab},
		gitlab + "/-/releases":                    {Source: gitlab},
		gitlab + "/-/releases/v1.2.0":             {Source: gitlab, Ref: "v1.2.0"},
		gitlab + "/-/tags/v1.2.0":                 {Source: gitlab, Ref: "v1.2.0"},
		gitlab + "/-/commit/" + commit:            {Source: gitlab, Ref: commit},
		gitlab + "/-/tree/main":                   {Source: gitlab, Ref: "main"},
		nested:                                    {Source: nested},
		nested + "/-/tree/develop?ref_type=heads": {Source: nested, Ref: "develop"},
		"https://git.example.com:8443/team/platform/app/-/pipelines": {Source: "https://git.example.com:8443/team/platform/app"},

		codeberg: {Source: codeberg},
		"https://Codeberg.org/forgejo/forgejo.git/": {Source: codeberg},
		codeberg + "/issues":                        {Source: codeberg},
		codeberg + "/releases/tag/v9.0.0":           {Source: codeberg, Ref: "v9.0.0"},
		codeberg + "/src/branch/forgejo":            {Source: codeberg, Ref: "forgejo"},
		codeberg + "/src/tag/v9.0.0":                {Source: codeberg, Ref: "v9.0.0"},
		codeberg + "/src/commit/" + commit:          {Source: codeberg, Ref: commit},
		codeberg + "/commit/" + commit:              {Source: codeberg, Ref: commit},
		"http://192.168.1.10:3000/me/app/wiki":      {Source: "http://192.168.1.10:3000/me/app"},
	}
	for input, want := range cases {
		got, recognised, err := Normalize(input)
		if err != nil || !recognised || got != want {
			t.Errorf("Normalize(%q) = %+v, %v, %v; want %+v", input, got, recognised, err, want)
		}
	}
}

// TestNormalizeSaysWhatToGiveInstead: a link that is no repository is
// refused with an explanation that names the fix, and never passed on.
func TestNormalizeSaysWhatToGiveInstead(t *testing.T) {
	cases := map[string]string{
		"https://github.com":                                             "front page",
		"https://github.com/miniflux":                                    "add the repository",
		"https://gitlab.com/group":                                       "add the repository",
		"https://gist.github.com/someone/0123456789abcdef":               "gist",
		"https://hub.docker.com/r/miniflux/miniflux":                     "Docker Hub",
		"https://github.com/miniflux/v2/releases/download/2.2.6/app.tgz": "downloaded file",
		"https://github.com/miniflux/v2/archive/refs/heads/main.zip":     "downloaded file",
		"https://gitlab.com/group/project/-/archive/main/project.tar.gz": "downloaded file",
		"https://github.com/miniflux/v2/blame/main/README.md":            "not a page of a repository",
		"https://gitlab.com/group/project/-/tree/main/deploy":            "only for GitHub",
		"https://gitlab.com/group/project/-/blob/main/compose.yaml":      "only for GitHub",
		"https://codeberg.org/forgejo/forgejo/src/branch/forgejo/docker": "only for GitHub",
		"https://user:secret@github.com/miniflux/v2":                     "remove it",
		"git@codeberg.org:forgejo/forgejo.git":                           "https://codeberg.org/forgejo/forgejo",
		"https://raw.githubusercontent.com/miniflux/v2":                  "names no file",
		"https://github.com/miniflux/v2/releases/tag/bad%20tag":          "not a branch, tag or commit",
		"https://github.com/miniflux/v2/commit/..%2F..%2Fetc":            "not a branch, tag or commit",
		"https://github.com/" + strings.Repeat("a", 9000):                "too long",
	}
	for input, want := range cases {
		got, recognised, err := Normalize(input)
		if err == nil || !recognised || !strings.Contains(err.Error(), want) || got != (Link{}) {
			t.Errorf("Normalize(%q) = %+v, %v, %v; want an explanation with %q", input, got, recognised, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("the explanation repeats the password: %v", err)
		}
	}
}

// TestNormalizeLeavesOtherTextAlone: a folder, an archive or any text that
// is no link to a code host is not its business.
func TestNormalizeLeavesOtherTextAlone(t *testing.T) {
	for _, input := range []string{"/srv/apps/miniflux", "./repository", "upload.zip", "codeberg.example/a/b", "file:///etc/passwd", "ftp://codeberg.org/a/b", "miniflux/v2"} {
		got, recognised, err := Normalize(input)
		if err != nil || recognised || got.Source != input || got.Ref != "" {
			t.Errorf("Normalize(%q) = %+v, %v, %v", input, got, recognised, err)
		}
	}
}
