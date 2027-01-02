package assistmain

import (
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

func TestARecordSaveMovesTheDraftMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.json")
	k := &Keeper{Path: func() string { return path }}
	mark := sendgen.Now()
	if err := k.save(record{}, nil); err != nil {
		t.Fatal(err)
	}
	if mark.Stayed() {
		t.Error("the mark stayed")
	}
}
