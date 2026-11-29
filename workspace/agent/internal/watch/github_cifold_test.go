package watch

import (
	"encoding/json"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold/cifoldtest"
)

// The watch source counts the shared fixtures (cifoldtest) as the table says, the same table the
// work-item panel and the rail run in workitems/workitems_cifold_test.go.
func TestSummarizeChecksCountsSharedCases(t *testing.T) {
	for _, tc := range cifoldtest.Cases() {
		t.Run(tc.Name, func(t *testing.T) {
			var runs ghCheckRuns
			var st ghStatus
			if err := json.Unmarshal(tc.CheckRunsBody(), &runs); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(tc.StatusBody(), &st); err != nil {
				t.Fatal(err)
			}
			v := summarizeChecks(runs, st).view(0)
			if v.Total != tc.Want.Total || v.Pending != tc.Want.Pending || v.Failed != tc.Want.Failed || v.Partial {
				t.Errorf("watch = %+v, want total=%d pending=%d failed=%d", v, tc.Want.Total, tc.Want.Pending, tc.Want.Failed)
			}
		})
	}
}
