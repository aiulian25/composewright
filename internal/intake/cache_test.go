package intake

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func source(t *testing.T, files map[string]string) string {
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
	return directory
}

// TestKeyTellsEntriesApart: any part that differs gives another key, and
// parts cannot be shifted into one another.
func TestKeyTellsEntriesApart(t *testing.T) {
	base := Key("https://github.com/acme/app", "0123", "", "token-a", "v1")
	for name, other := range map[string]string{
		"another commit":    Key("https://github.com/acme/app", "4567", "", "token-a", "v1"),
		"another folder":    Key("https://github.com/acme/app", "0123", "apps/web", "token-a", "v1"),
		"another token":     Key("https://github.com/acme/app", "0123", "", "token-b", "v1"),
		"no token":          Key("https://github.com/acme/app", "0123", "", "", "v1"),
		"another extractor": Key("https://github.com/acme/app", "0123", "", "token-a", "v2"),
		"shifted parts":     Key("https://github.com/acme/app0123", "", "", "token-a", "v1"),
	} {
		if other == base {
			t.Errorf("%s has the same key", name)
		}
	}
	if again := Key("https://github.com/acme/app", "0123", "", "token-a", "v1"); again != base {
		t.Error("the same parts gave two keys")
	}
}

// TestCacheKeepsAndReturnsCopies: facts come back as kept; a commit's
// files come back as a copy of the caller's own, with what was kept
// beside them; a key never kept finds nothing; a nil cache does nothing.
func TestCacheKeepsAndReturnsCopies(t *testing.T) {
	cache := Open(filepath.Join(t.TempDir(), "cache"))
	if _, found := cache.Blob("missing"); found {
		t.Fatal("a blob never kept was found")
	}
	if err := cache.KeepBlob("facts-1", []byte(`{"files":[]}`)); err != nil {
		t.Fatal(err)
	}
	if content, found := cache.Blob("facts-1"); !found || string(content) != `{"files":[]}` {
		t.Fatalf("the blob: %q %v", content, found)
	}
	kept := source(t, map[string]string{"compose.yaml": "services: {}\n", "docs/README.md": "# app\n"})
	if err := cache.KeepTree("commit-1", kept, []byte(`{"commit":"1"}`)); err != nil {
		t.Fatal(err)
	}
	copied, meta, found := cache.Tree("commit-1")
	if !found || string(meta) != `{"commit":"1"}` {
		t.Fatalf("the tree: %q %v", meta, found)
	}
	t.Cleanup(func() { _ = os.RemoveAll(copied) })
	for name, want := range map[string]string{"compose.yaml": "services: {}\n", "docs/README.md": "# app\n"} {
		if content, err := os.ReadFile(filepath.Join(copied, name)); err != nil || string(content) != want {
			t.Fatalf("%s in the copy: %q %v", name, content, err)
		}
	}
	if copied == kept || strings.HasPrefix(copied, cache.directory) {
		t.Fatalf("the copy %s is not the caller's own", copied)
	}
	if err := os.WriteFile(filepath.Join(copied, "compose.yaml"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, _, _ := cache.Tree("commit-1")
	t.Cleanup(func() { _ = os.RemoveAll(again) })
	if content, _ := os.ReadFile(filepath.Join(again, "compose.yaml")); string(content) != "services: {}\n" {
		t.Fatalf("changing a copy changed the cache: %q", content)
	}
	if _, _, found := cache.Tree("commit-2"); found {
		t.Fatal("a tree never kept was found")
	}
	if info, err := os.Stat(cache.directory); err != nil || info.Mode().Perm() != entryMode {
		t.Fatalf("the cache folder is not private: %v %v", info, err)
	}
	var none *Cache
	if _, found := none.Blob("x"); found || none.KeepBlob("x", nil) != nil || none.KeepTree("x", kept, nil) != nil {
		t.Fatal("a nil cache kept or found something")
	}
	if _, _, found := none.Tree("x"); found {
		t.Fatal("a nil cache found a tree")
	}
}

// TestCacheStaysWithinItsLimits: past the entry or byte limit the entries
// used longest ago go, and one just used stays.
func TestCacheStaysWithinItsLimits(t *testing.T) {
	cache := Open(filepath.Join(t.TempDir(), "cache"))
	cache.maxEntries = 3
	age := func(kind, key string, ago time.Duration) {
		t.Helper()
		moment := time.Now().Add(-ago)
		if err := os.Chtimes(filepath.Join(cache.directory, kind, key), moment, moment); err != nil {
			t.Fatal(err)
		}
	}
	for index, key := range []string{"a", "b", "c"} {
		if err := cache.KeepBlob(key, []byte("facts")); err != nil {
			t.Fatal(err)
		}
		age(blobsDir, key, time.Duration(10-index)*time.Hour)
	}
	if _, found := cache.Blob("a"); !found {
		t.Fatal("the oldest entry went before the limit was passed")
	}
	if err := cache.KeepTree("d", source(t, map[string]string{"compose.yaml": "x"}), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, found := cache.Blob("b"); found {
		t.Fatal("the entry used longest ago stayed past the entry limit")
	}
	for _, key := range []string{"a", "c"} {
		if _, found := cache.Blob(key); !found {
			t.Fatalf("%s, used more recently, was evicted", key)
		}
	}
	cache.maxEntries, cache.maxBytes = 100, 2000
	big := source(t, map[string]string{"data.bin": strings.Repeat("x", 1500)})
	if err := cache.KeepTree("big-1", big, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	age(treesDir, "big-1", time.Hour)
	if err := cache.KeepTree("big-2", big, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, _, found := cache.Tree("big-1"); found {
		t.Fatal("the cache grew past its byte limit")
	}
	copied, _, found := cache.Tree("big-2")
	if !found {
		t.Fatal("the newest entry was evicted to make room for itself")
	}
	_ = os.RemoveAll(copied)
	var total int64
	_ = filepath.Walk(cache.directory, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	if total > cache.maxBytes {
		t.Fatalf("the cache holds %d bytes, over its limit of %d", total, cache.maxBytes)
	}
}
