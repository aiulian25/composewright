package extract

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aiulian25/composewright/internal/corpus"
	"github.com/aiulian25/composewright/internal/fetch"
)

// keptFacts is a store that counts what is taken from it and kept in it.
type keptFacts struct {
	blobs       map[string][]byte
	hits, keeps int
}

func (kept *keptFacts) Blob(key string) ([]byte, bool) {
	content, found := kept.blobs[key]
	if found {
		kept.hits++
	}
	return content, found
}

func (kept *keptFacts) KeepBlob(key string, data []byte) error {
	kept.keeps++
	kept.blobs[key] = data
	return nil
}

func encoded(t *testing.T, facts *Facts) string {
	t.Helper()
	text, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// TestMemoGivesTheSameFacts: for every corpus repository the facts taken
// from the memo are the facts read afresh, the first read keeps them and
// the second takes them.
func TestMemoGivesTheSameFacts(t *testing.T) {
	entries, err := corpus.Load("../../testdata/corpus")
	if err != nil || len(entries) == 0 {
		t.Fatalf("corpus: %v", err)
	}
	for _, entry := range entries {
		t.Run(entry.Slug, func(t *testing.T) {
			ctx := context.Background()
			fresh, err := Extract(ctx, entry.Directory)
			if err != nil {
				t.Fatal(err)
			}
			store := &keptFacts{blobs: map[string][]byte{}}
			memo := &Memo{Store: store, Release: "test"}
			source := &fetch.Source{Directory: entry.Directory}
			first, err := ExtractSourceWith(ctx, source, memo)
			if err != nil || store.keeps != 1 || store.hits != 0 {
				t.Fatalf("the first read: %d kept, %d taken, %v", store.keeps, store.hits, err)
			}
			second, err := ExtractSourceWith(ctx, source, memo)
			if err != nil || store.keeps != 1 || store.hits != 1 {
				t.Fatalf("the second read: %d kept, %d taken, %v", store.keeps, store.hits, err)
			}
			if want := encoded(t, fresh); encoded(t, first) != want || encoded(t, second) != want {
				t.Fatal("facts from the memo differ from facts read afresh")
			}
		})
	}
}

// TestMemoFollowsTheFiles: a file that changes, appears or goes, another
// app folder, another extractor version and another release each read
// the files again; the same files in another place do not.
func TestMemoFollowsTheFiles(t *testing.T) {
	ctx := context.Background()
	write := func(directory string, files map[string]string) {
		t.Helper()
		for name, content := range files {
			target := filepath.Join(directory, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := map[string]string{"compose.yaml": "services:\n  app:\n    image: nginx:1.27\n", "apps/web/compose.yaml": "services:\n  web:\n    image: nginx:1.27\n",
		"README.md": "# app\n"}
	directory := t.TempDir()
	write(directory, files)
	store := &keptFacts{blobs: map[string][]byte{}}
	memo := &Memo{Store: store, Release: "1.0"}
	read := func(source *fetch.Source, with *Memo) *Facts {
		t.Helper()
		facts, err := ExtractSourceWith(ctx, source, with)
		if err != nil {
			t.Fatal(err)
		}
		return facts
	}
	read(&fetch.Source{Directory: directory}, memo)
	elsewhere := t.TempDir()
	write(elsewhere, files)
	if read(&fetch.Source{Directory: elsewhere}, memo); store.hits != 1 || store.keeps != 1 {
		t.Fatalf("the same files in another folder were read again: %d taken, %d kept", store.hits, store.keeps)
	}
	misses := func(name string, change func() (*fetch.Source, *Memo)) {
		t.Helper()
		before := store.keeps
		source, with := change()
		facts := read(source, with)
		if store.keeps != before+1 {
			t.Fatalf("%s: the facts were taken as kept", name)
		}
		fresh, err := ExtractSource(ctx, source)
		if err != nil || encoded(t, facts) != encoded(t, fresh) {
			t.Fatalf("%s: the facts are not those of the files: %v", name, err)
		}
	}
	misses("a changed file", func() (*fetch.Source, *Memo) {
		write(directory, map[string]string{"compose.yaml": "services:\n  app:\n    image: nginx:1.28\n"})
		return &fetch.Source{Directory: directory}, memo
	})
	misses("a new file", func() (*fetch.Source, *Memo) {
		write(directory, map[string]string{".env.example": "TOKEN=\n"})
		return &fetch.Source{Directory: directory}, memo
	})
	misses("a removed file", func() (*fetch.Source, *Memo) {
		if err := os.Remove(filepath.Join(directory, "README.md")); err != nil {
			t.Fatal(err)
		}
		return &fetch.Source{Directory: directory}, memo
	})
	misses("another app folder", func() (*fetch.Source, *Memo) {
		return &fetch.Source{Directory: directory, Subdir: "apps/web"}, memo
	})
	misses("another release", func() (*fetch.Source, *Memo) {
		return &fetch.Source{Directory: directory}, &Memo{Store: store, Release: "1.1"}
	})
	if read(&fetch.Source{Directory: directory}, nil); store.hits != 1 {
		t.Fatal("a read without a memo used one")
	}
	if first, second := memo.key(nil, nil, &Facts{}), (&Memo{Release: "1.0"}).key(nil, nil, &Facts{SourceRoot: "x"}); first == second {
		t.Fatal("the app folder is not part of the key")
	}
}
