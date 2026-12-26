package backup

import (
	"testing"

	"github.com/aiulian25/composewright/internal/ir"
)

// TestBundledFilesProblem: a restored version's bundled files must each be
// declared once, directly under config/, for a service of the plan, and
// present; one that would take the place of compose.yaml is refused.
func TestBundledFilesProblem(t *testing.T) {
	services := []ir.Service{{Name: "app"}}
	declares := func(files ...ir.ConfigFile) *ir.IR { return &ir.IR{Services: services, ConfigFiles: files} }
	conf := ir.ConfigFile{Service: "app", Path: "config/app.conf", Source: "app.conf", ContainerPath: "/etc/app.conf"}
	named := func(kept string) ir.ConfigFile { changed := conf; changed.Path = kept; return changed }
	content := []byte("listen 80;\n")
	cases := []struct {
		name     string
		plan     *ir.IR
		files    map[string][]byte
		accepted bool
	}{
		{"none", declares(), nil, true},
		{"declared and present", declares(conf), map[string][]byte{conf.Path: content}, true},
		{"named as compose.yaml", declares(named("compose.yaml")), map[string][]byte{"compose.yaml": content}, false},
		{"named as .env", declares(named(".env")), map[string][]byte{".env": content}, false},
		{"named as DEPLOY.md", declares(named("DEPLOY.md")), map[string][]byte{"DEPLOY.md": content}, false},
		{"named as a secret", declares(named("secrets/db_password")), map[string][]byte{"secrets/db_password": content}, false},
		{"in a deeper folder", declares(named("config/a/b.conf")), map[string][]byte{"config/a/b.conf": content}, false},
		{"through its folder", declares(named("config/../compose.yaml")), map[string][]byte{"config/../compose.yaml": content}, false},
		{"declared twice", declares(conf, conf), map[string][]byte{conf.Path: content}, false},
		{"for a service the plan lacks", &ir.IR{ConfigFiles: []ir.ConfigFile{conf}}, map[string][]byte{conf.Path: content}, false},
		{"declared and missing", declares(conf), nil, false},
		{"present and undeclared", declares(), map[string][]byte{conf.Path: content}, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := bundledFilesProblem(testCase.plan, testCase.files)
			if accepted := err == nil; accepted != testCase.accepted {
				t.Fatalf("accepted %v (%v), want %v", accepted, err, testCase.accepted)
			}
		})
	}
}
