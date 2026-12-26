package extract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
)

// Version names what Extract makes of a set of files. Raise it whenever
// the same files would give other facts, so facts kept by an earlier
// extractor are never taken for this one's.
const Version = "1"

// Kept is where facts are kept between runs, by a key.
type Kept interface {
	Blob(key string) ([]byte, bool)
	KeepBlob(key string, data []byte) error
}

// Memo keeps the facts read from a set of files and gives them back when
// exactly those files are read again by the same extractor and release.
// The key is the content itself, so a file that changed, was added or
// removed gives other facts, and nobody finds facts of files they do not
// already hold. A nil Memo reads the files every time.
type Memo struct {
	// Store keeps the facts.
	Store Kept
	// Release is the running composewright's version: a new release
	// reads everything again, whatever Version says.
	Release string
}

// facts reads the facts of files, or takes them as kept.
func (memo *Memo) facts(ctx context.Context, files []sourceFile, unreadable []string, initial *Facts) (*Facts, error) {
	if memo == nil || memo.Store == nil {
		return factsFromFiles(ctx, files, unreadable, initial)
	}
	key := memo.key(files, unreadable, initial)
	if encoded, found := memo.Store.Blob(key); found {
		var kept Facts
		if json.Unmarshal(encoded, &kept) == nil {
			return &kept, nil
		}
	}
	facts, err := factsFromFiles(ctx, files, unreadable, initial)
	if err != nil {
		return nil, err
	}
	// Facts that cannot be kept are still the facts.
	if encoded, encodeErr := json.Marshal(facts); encodeErr == nil {
		_ = memo.Store.KeepBlob(key, encoded)
	}
	return facts, nil
}

// key hashes everything the facts are made from: the extractor and the
// release, the app folder and the shared files it was given, the files
// left unread, and every file's name, kind and content.
func (memo *Memo) key(files []sourceFile, unreadable []string, initial *Facts) string {
	hash := sha256.New()
	part := func(text string) {
		hash.Write([]byte(strconv.Itoa(len(text))))
		hash.Write([]byte{0})
		hash.Write([]byte(text))
	}
	part(Version)
	part(memo.Release)
	part(initial.SourceRoot)
	for _, group := range [][]string{initial.SharedFiles, unreadable} {
		part(strconv.Itoa(len(group)))
		for _, name := range group {
			part(name)
		}
	}
	for _, file := range files {
		part(file.relative)
		part(strconv.Itoa(int(file.kind)))
		part(strconv.FormatBool(file.shared))
		part(string(file.content))
	}
	return hex.EncodeToString(hash.Sum(nil))
}
