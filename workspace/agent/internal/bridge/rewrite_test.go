package bridge

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRewriteLeavesAPrunedEntryGone(t *testing.T) {
	p := filepath.Join(t.TempDir(), "1.json")
	rewriteQueued(p, queued{Attempts: 1})
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("a pruned entry came back: %v", err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	rewriteQueued(p, queued{Attempts: 2})
	if q, ok := readQueued(p); !ok || q.Attempts != 2 {
		t.Fatalf("the attempt count was not saved: %+v %v", q, ok)
	}
}
