package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGenAsksWhichDeployment: gen on a repository of two apps stops, lists
// both with the flags that choose each, and builds the one named from its
// folder alone.
func TestGenAsksWhichDeployment(t *testing.T) {
	environment := isolate(t)
	repository := filepath.Join(environment, "tools")
	files := map[string]string{
		"apps/alpha/README.md":        "# alpha\n",
		"apps/alpha/compose.yaml":     "services:\n  alpha:\n    image: docker.io/library/nginx:1.27\n    ports: [\"8080:80\"]\n",
		"apps/beta/README.md":         "# beta\n",
		"apps/beta/compose.yaml":      "services:\n  beta:\n    image: ghcr.io/example/beta:2.0\n    ports: [\"8081:80\"]\n",
		"apps/beta/compose.caddy.yml": "services:\n  beta:\n    image: ghcr.io/example/beta:2.0\n",
	}
	for name, content := range files {
		target := filepath.Join(repository, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	asked := run(t, environment, "gen", "--offline", "--stop-after", "ir", repository)
	if asked.code == exitOK {
		t.Fatalf("gen started without asking: %s", asked.stdout)
	}
	for _, want := range []string{"--compose-file", "apps/alpha/compose.yaml", "apps/beta/compose.yaml", "add --app-dir apps/beta",
		"Variants left aside unless named:", "apps/beta/compose.caddy.yml [proxy]", "beta (ghcr.io/example/beta:2.0)"} {
		if !strings.Contains(asked.stderr, want) {
			t.Fatalf("the list lacks %q:\n%s", want, asked.stderr)
		}
	}
	chosen := run(t, environment, "gen", "--offline", "--stop-after", "ir", "--compose-file", "apps/beta/compose.yaml", "--app-dir", "apps/beta", repository)
	if chosen.code != exitOK || !strings.Contains(chosen.stdout, "ghcr.io/example/beta") || strings.Contains(chosen.stdout, "alpha") {
		t.Fatalf("the chosen deployment: code %d\n%s\n%s", chosen.code, chosen.stdout, chosen.stderr)
	}
}
