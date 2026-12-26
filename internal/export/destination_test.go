package export

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiulian25/composewright/internal/config"
)

// mounted makes checkDestination see mounts until the test ends.
func mounted(t *testing.T, mounts ...mount) {
	t.Helper()
	previous := readMounts
	readMounts = func() []mount { return mounts }
	t.Cleanup(func() { readMounts = previous })
}

// TestDestinationPreflight: a save folder that only exists inside
// composewright's container, or in memory, or that it may not write to, is
// refused before anything is written, with what to do; a folder mounted
// from the host, and any folder when composewright runs on the host
// itself, is saved to.
func TestDestinationPreflight(t *testing.T) {
	root := t.TempDir()
	hostMount, memory := filepath.Join(root, "docker"), filepath.Join(root, "scratch")
	for _, folder := range []string{hostMount, memory} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	container := []mount{{point: "/", filesystem: "overlay"}, {point: hostMount, filesystem: "ext4"}, {point: memory, filesystem: "tmpfs"}}
	cases := []struct {
		name   string
		mounts []mount
		target string
		want   string
	}{
		{"a folder mounted from the host", container, filepath.Join(hostMount, "miniflux"), ""},
		{"deeper in a folder mounted from the host", container, filepath.Join(hostMount, "stacks", "miniflux"), ""},
		{"a path nothing mounts", container, filepath.Join(root, "elsewhere", "miniflux"), "inside composewright's own container"},
		{"a folder kept in memory", container, filepath.Join(memory, "miniflux"), "kept in memory (tmpfs at " + memory + ")"},
		{"the same path on the host itself", []mount{{point: "/", filesystem: "ext4"}}, filepath.Join(root, "elsewhere", "miniflux"), ""},
		{"no mount table to read", nil, filepath.Join(root, "unknown", "miniflux"), ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			mounted(t, testCase.mounts...)
			written, err := Write(testCase.target, config.Default().Profile, bundle(), false)
			if testCase.want == "" {
				if err != nil || len(written.Files) != 3 {
					t.Fatalf("the save: %+v %v", written, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("got %v, want a refusal with %q", err, testCase.want)
			}
			if _, statErr := os.Stat(testCase.target); !os.IsNotExist(statErr) {
				t.Fatalf("the refused folder was created: %v", statErr)
			}
			if !strings.Contains(err.Error(), testCase.target) {
				t.Fatalf("the refusal does not name the folder: %v", err)
			}
		})
	}
	mounted(t, container...)
	_, err := Write(filepath.Join(root, "elsewhere", "miniflux"), config.Default().Profile, bundle(), false)
	if hint := "-v " + filepath.Join(root, "elsewhere") + ":" + filepath.Join(root, "elsewhere"); err == nil || !strings.Contains(err.Error(), hint) {
		t.Fatalf("the refusal does not say how to mount the folder: %v", err)
	}
}

// TestDestinationMustBeAWritableFolder: a folder composewright may not
// write to, and a path below a file, are refused with the folder named.
func TestDestinationMustBeAWritableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write anywhere")
	}
	mounted(t, mount{point: "/", filesystem: "ext4"})
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := Write(filepath.Join(locked, "miniflux"), config.Default().Profile, bundle(), false)
	if err == nil || !strings.Contains(err.Error(), locked+" is not writable by composewright") {
		t.Fatalf("an unwritable folder: %v", err)
	}
	file := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(filepath.Join(file, "miniflux"), config.Default().Profile, bundle(), false); err == nil || !strings.Contains(err.Error(), "is a file, not a folder") {
		t.Fatalf("a path below a file: %v", err)
	}
}

// TestCoveringMount: a path lies on the deepest mount that holds it, and
// an overlay root marks a container.
func TestCoveringMount(t *testing.T) {
	mounts := []mount{{point: "/", filesystem: "overlay"}, {point: "/data", filesystem: "ext4"}, {point: "/data/exports", filesystem: "xfs"}, {point: "/tmp", filesystem: "tmpfs"}}
	for target, want := range map[string]string{"/data/projects": "/data", "/data/exports/app": "/data/exports", "/database": "/", "/tmp/x": "/tmp", "/home/me/docker": "/"} {
		if covering, inContainer := coveringMount(target, mounts); covering.point != want || !inContainer {
			t.Errorf("%s lies on %s, want %s (container %v)", target, covering.point, want, inContainer)
		}
	}
	if _, inContainer := coveringMount("/srv", []mount{{point: "/", filesystem: "ext4"}}); inContainer {
		t.Error("a host was taken for a container")
	}
}

// TestLookWritesNothing: a preview names the folder and every file a save
// would write, the ones already there and why the folder cannot be saved
// to, and leaves the disk as it was.
func TestLookWritesNothing(t *testing.T) {
	mounted(t, mount{point: "/", filesystem: "ext4"})
	root := t.TempDir()
	target := filepath.Join(root, "miniflux")
	saved := bundle()
	saved.Secrets = map[string][]byte{"secrets/db_password": []byte("s3cret")}
	saved.Config = map[string][]byte{"config/app.conf": []byte("listen 80;\n")}
	preview, err := Look(target, config.Default().Profile, saved)
	want := []string{".env", "DEPLOY.md", "compose.yaml", "config/app.conf", "secrets/db_password"}
	if err != nil || preview.Directory != target || preview.Problem != nil || len(preview.Existing) != 0 || strings.Join(preview.Files, " ") != strings.Join(want, " ") {
		t.Fatalf("the preview: %+v %v", preview, err)
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("looking created the folder: %v", statErr)
	}
	if _, err := Write(target, config.Default().Profile, saved, false); err != nil {
		t.Fatal(err)
	}
	if preview, err = Look(target, config.Default().Profile, saved); err != nil || len(preview.Existing) != len(want) {
		t.Fatalf("after a save the preview finds %v: %v", preview.Existing, err)
	}
	templates := filepath.Join(root, "templates")
	arcane, err := Look(arcanePrefix+templates, config.Default().Profile, saved)
	if err != nil || arcane.Directory != filepath.Join(templates, saved.Project) || strings.Join(arcane.Files, " ") != ".env.example compose.yaml config/app.conf" {
		t.Fatalf("the Arcane preview: %+v %v", arcane, err)
	}
	mounted(t, mount{point: "/", filesystem: "overlay"})
	if refused, err := Look(filepath.Join(root, "elsewhere"), config.Default().Profile, saved); err != nil || refused.Problem == nil {
		t.Fatalf("a folder nothing mounts: %+v %v", refused, err)
	}
	crafted := bundle()
	crafted.Config = map[string][]byte{ComposeName: []byte("services: {}\n")}
	if _, err := Look(target, config.Default().Profile, crafted); err == nil {
		t.Fatal("a bundle that fails its check was previewed")
	}
}
