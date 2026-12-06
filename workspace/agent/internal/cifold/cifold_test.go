package cifold

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold/cifoldtest"
)

func TestFoldSharedCases(t *testing.T) {
	for _, tc := range cifoldtest.Cases() {
		t.Run(tc.Name, func(t *testing.T) {
			var runs []Run
			for _, r := range tc.CheckRuns {
				runs = append(runs, Run{r.Status, r.Conclusion})
			}
			var sts []Status
			for _, s := range tc.Statuses {
				sts = append(sts, Status{s.State})
			}
			c := Fold(runs, sts)
			want := Counts{tc.Want.Total, tc.Want.Pending, tc.Want.Failed}
			if c != want || c.State() != tc.Want.State {
				t.Errorf("Fold = %+v (%q), want %+v (%q)", c, c.State(), want, tc.Want.State)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  Kind
		want Kind
	}{
		{"run queued", ClassifyRun("queued", ""), Pending},
		{"run completed upper-case", ClassifyRun("COMPLETED", "FAILURE"), Failed},
		{"run neutral", ClassifyRun("completed", "neutral"), Settled},
		{"run skipped", ClassifyRun("completed", "skipped"), Settled},
		{"run completed without conclusion", ClassifyRun("completed", ""), Settled},
		{"status unknown state is waiting", ClassifyStatus("whatever"), Pending},
		{"status error", ClassifyStatus("error"), Failed},
		{"rollup run requested", ClassifyRollupRun("REQUESTED"), Pending},
		{"rollup run stale", ClassifyRollupRun("STALE"), Failed},
		{"rollup run completed", ClassifyRollupRun("COMPLETED"), Settled},
		{"rollup run neutral", ClassifyRollupRun("NEUTRAL"), Settled},
		{"rollup status expected", ClassifyRollupStatus("EXPECTED"), Pending},
		{"rollup status success", ClassifyRollupStatus("SUCCESS"), Settled},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}
