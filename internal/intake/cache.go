// Package intake keeps what reading a repository cost to get: the files
// kept of a commit, and the facts read from a set of files, so the same
// commit is not fetched and the same files are not parsed twice.
package intake

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	// MaxBytes and MaxEntries bound the cache: past either, the entries
	// used longest ago go first.
	MaxBytes   = 512 << 20
	MaxEntries = 64

	blobsDir     = "facts"
	treesDir     = "sources"
	treeFiles    = "files"
	treeMeta     = "meta.json"
	entryMode    = 0o700
	fileMode     = 0o600
	partialGlob  = "*.partial-*"
	partialInfix = ".partial-"
)

// Cache is a private folder of entries, each under the hash of its key.
// It holds repository files and facts, never rendered files, values or
// secrets. Every method of a nil Cache finds nothing and keeps nothing, so
// a run without one works as before.
type Cache struct {
	directory  string
	maxBytes   int64
	maxEntries int
	mutex      sync.Mutex
}

// Open uses directory, made private when first written to.
func Open(directory string) *Cache {
	return &Cache{directory: directory, maxBytes: MaxBytes, maxEntries: MaxEntries}
}

// Key hashes the parts that tell one entry from another. A part that
// changes, such as the commit, the token or the extractor's version, makes
// another entry: nothing is ever found under a key that differs in one.
func Key(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		hash.Write([]byte(part))
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// Blob is the data kept under key, such as facts as JSON.
func (cache *Cache) Blob(key string) ([]byte, bool) {
	if cache == nil {
		return nil, false
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	name := filepath.Join(cache.directory, blobsDir, key)
	content, err := os.ReadFile(name)
	if err != nil {
		return nil, false
	}
	used(name)
	return content, true
}

// KeepBlob keeps data under key.
func (cache *Cache) KeepBlob(key string, data []byte) error {
	if cache == nil {
		return nil
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	folder := filepath.Join(cache.directory, blobsDir)
	if err := os.MkdirAll(folder, entryMode); err != nil {
		return err
	}
	partial, err := os.CreateTemp(folder, key+partialInfix+"*")
	if err != nil {
		return err
	}
	_, writeErr := partial.Write(data)
	if err := errors.Join(writeErr, partial.Close()); err != nil {
		return errors.Join(err, os.Remove(partial.Name()))
	}
	if err := os.Rename(partial.Name(), filepath.Join(folder, key)); err != nil {
		return errors.Join(err, os.Remove(partial.Name()))
	}
	return cache.evict()
}

// Tree copies the files kept under key into a new private folder the
// caller owns, and returns what was kept beside them. The copy is the
// caller's to remove: an entry evicted meanwhile takes nothing from it.
func (cache *Cache) Tree(key string) (directory string, meta []byte, found bool) {
	if cache == nil {
		return "", nil, false
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	entry := filepath.Join(cache.directory, treesDir, key)
	meta, err := os.ReadFile(filepath.Join(entry, treeMeta))
	if err != nil {
		return "", nil, false
	}
	directory, err = os.MkdirTemp("", "composewright-intake-*")
	if err != nil {
		return "", nil, false
	}
	if err := os.CopyFS(directory, os.DirFS(filepath.Join(entry, treeFiles))); err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, false
	}
	used(entry)
	return directory, meta, true
}

// KeepTree keeps a copy of the files under directory, with meta beside
// them, under key. An entry already there is left as it is: a commit's
// files do not change.
func (cache *Cache) KeepTree(key, directory string, meta []byte) error {
	if cache == nil {
		return nil
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	folder := filepath.Join(cache.directory, treesDir)
	entry := filepath.Join(folder, key)
	if _, err := os.Stat(entry); err == nil {
		used(entry)
		return nil
	}
	if err := os.MkdirAll(folder, entryMode); err != nil {
		return err
	}
	partial, err := os.MkdirTemp(folder, key+partialInfix+"*")
	if err != nil {
		return err
	}
	kept := func() error {
		if err := os.CopyFS(filepath.Join(partial, treeFiles), os.DirFS(directory)); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(partial, treeMeta), meta, fileMode); err != nil {
			return err
		}
		return os.Rename(partial, entry)
	}()
	if kept != nil {
		return errors.Join(kept, os.RemoveAll(partial))
	}
	return cache.evict()
}

// used marks an entry as just used, for eviction to spare it.
func used(name string) {
	now := time.Now()
	_ = os.Chtimes(name, now, now)
}

// stored is one entry with its size and when it was last used.
type stored struct {
	name string
	size int64
	used time.Time
}

// evict removes what a failed write left behind, then the entries used
// longest ago until the cache is within its limits. The caller holds the
// lock.
func (cache *Cache) evict() error {
	var entries []stored
	var total int64
	for _, kind := range []string{blobsDir, treesDir} {
		folder := filepath.Join(cache.directory, kind)
		leftovers, _ := filepath.Glob(filepath.Join(folder, partialGlob))
		for _, leftover := range leftovers {
			if info, err := os.Stat(leftover); err == nil && time.Since(info.ModTime()) > time.Hour {
				_ = os.RemoveAll(leftover)
			}
		}
		listed, err := os.ReadDir(folder)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, each := range listed {
			name := filepath.Join(folder, each.Name())
			info, err := os.Stat(name)
			if err != nil {
				continue
			}
			entry := stored{name: name, size: sizeOf(name), used: info.ModTime()}
			entries, total = append(entries, entry), total+entry.size
		}
	}
	sort.Slice(entries, func(first, second int) bool { return entries[first].used.Before(entries[second].used) })
	for len(entries) > 0 && (total > cache.maxBytes || len(entries) > cache.maxEntries) {
		if err := os.RemoveAll(entries[0].name); err != nil {
			return err
		}
		total, entries = total-entries[0].size, entries[1:]
	}
	return nil
}

// sizeOf is the size of a file, or of every file below a folder.
func sizeOf(name string) int64 {
	var size int64
	_ = filepath.WalkDir(name, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil //nolint:nilerr // A file that vanished or cannot be read adds nothing to the size.
		}
		if info, err := entry.Info(); err == nil {
			size += info.Size()
		}
		return nil
	})
	return size
}
