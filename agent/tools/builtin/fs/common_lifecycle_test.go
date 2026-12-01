package fs

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPathMutationLocksAreReleased(t *testing.T) {
	const path = "/tmp/cortex-path-lock-lifecycle-test"
	unlock := lockPathMutation(path)

	pathMutationLocksMu.Lock()
	_, present := pathMutationLocks[path]
	pathMutationLocksMu.Unlock()
	if !present {
		t.Fatal("lock entry missing while held")
	}

	unlock()

	pathMutationLocksMu.Lock()
	_, present = pathMutationLocks[path]
	pathMutationLocksMu.Unlock()
	if present {
		t.Fatal("lock entry retained after the last unlock")
	}
}

func TestFileReadHashesAreBounded(t *testing.T) {
	// Isolate the package-level table: other tests may use it concurrently.
	fileReadHashesMu.Lock()
	old := fileReadHashes
	fileReadHashes = make(map[string]fileReadSnapshot)
	fileReadHashesMu.Unlock()
	t.Cleanup(func() {
		fileReadHashesMu.Lock()
		fileReadHashes = old
		fileReadHashesMu.Unlock()
	})

	for i := 0; i < maxFileReadHashes+100; i++ {
		recordFileRead(fmt.Sprintf("/tmp/cortex-hash-%d", i), []byte("content"))
	}

	fileReadHashesMu.Lock()
	size := len(fileReadHashes)
	_, oldestPresent := fileReadHashes["/tmp/cortex-hash-0"]
	fileReadHashesMu.Unlock()

	if size > maxFileReadHashes {
		t.Fatalf("fileReadHashes size = %d, want <= %d", size, maxFileReadHashes)
	}
	if oldestPresent {
		t.Fatal("oldest snapshot should have been evicted")
	}
}

func TestFileReadHashExpires(t *testing.T) {
	const path = "/tmp/cortex-hash-expiry-test"
	recordFileRead(path, []byte("old"))
	fileReadHashesMu.Lock()
	snap := fileReadHashes[path]
	snap.at = time.Now().Add(-2 * fileReadHashTTL)
	fileReadHashes[path] = snap
	fileReadHashesMu.Unlock()

	if err := checkFileUnchanged(path, []byte("changed")); err != nil {
		t.Fatalf("expired snapshot should be ignored, got %v", err)
	}
}

func TestCheckFileUnchangedDetectsEdit(t *testing.T) {
	const path = "/tmp/cortex-hash-change-test"
	recordFileRead(path, []byte("before"))
	if err := checkFileUnchanged(path, []byte("after")); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("checkFileUnchanged() = %v, want changed-since-read error", err)
	}
	if err := checkFileUnchanged(path, []byte("before")); err != nil {
		t.Fatalf("unchanged content rejected: %v", err)
	}
}
