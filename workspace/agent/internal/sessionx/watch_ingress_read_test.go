package sessionx

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/workitems"
)

// #5502: the detail's vocabulary maps onto the cache's, and an unrecognised word is never read as
// a clean merge.
func TestMergeReadVocabularyMapsTheDetailWords(t *testing.T) {
	at := time.Now()
	for _, c := range []struct {
		in         workitems.PRRead
		state, mrg string
	}{
		{workitems.PRRead{State: "open", Mergeable: "clean"}, "open", "MERGEABLE"},
		{workitems.PRRead{State: "in_progress", Draft: true, Mergeable: "conflict"}, "open", "CONFLICTING"},
		{workitems.PRRead{State: "done", Merged: true, Mergeable: "unknown"}, "merged", "UNKNOWN"},
		{workitems.PRRead{State: "done", Mergeable: "weird"}, "closed", "UNKNOWN"},
		{workitems.PRRead{State: "other"}, "", "UNKNOWN"},
	} {
		c.in.SentAt = at
		got := cacheReadOf(c.in)
		if got.State != c.state || got.Mergeable != c.mrg || !got.At.Equal(at) || got.Draft != c.in.Draft {
			t.Errorf("%+v -> %+v, want state %q mergeable %q", c.in, got, c.state, c.mrg)
		}
	}
	got := cacheReadOf(workitems.PRRead{Checks: "failure", ChecksPending: true, ChecksHeld: true, ChecksRead: true, MergeableRead: true, HeadSHA: "h", Title: "t"})
	if got.Checks != "failure" || !got.ChecksPending || !got.ChecksHeld || !got.ChecksRead || !got.MergeableRead || got.Head != "h" || got.Title != "t" {
		t.Errorf("pass-through fields: %+v", got)
	}
}
