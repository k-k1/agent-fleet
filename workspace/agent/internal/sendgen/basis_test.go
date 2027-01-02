package sendgen_test

import (
	"context"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// A write of a store only a draft is judged from moves Now's marks and no other, and waits nobody
// who takes All.
func TestBasisIsForNowAlone(t *testing.T) {
	all, err := sendgen.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	now := sendgen.Now()
	done := sendgen.Basis()
	during, err := sendgen.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !sendgen.UnderWay() || now.Stayed() || sendgen.Now().Stayed() {
		t.Error("a write under way is not seen")
	}
	done()
	if sendgen.UnderWay() || now.Stayed() || !all.Stayed() || !during.Stayed() || !sendgen.Now().Stayed() {
		t.Error("the marks do not tell the write apart")
	}
}
