package mcpreg

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

func TestAnOptOutMovesTheDraftMark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mark := sendgen.Now()
	if err := saveOptOut(map[string]bool{"x": true}); err != nil {
		t.Fatal(err)
	}
	if mark.Stayed() {
		t.Error("the mark stayed")
	}
}
