package watch

import (
	"context"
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
			v := summarizeChecks(runs, st).view(0, false)
			if v.Total != tc.Want.Total || v.Pending != tc.Want.Pending || v.Failed != tc.Want.Failed || v.Partial {
				t.Errorf("watch = %+v, want total=%d pending=%d failed=%d", v, tc.Want.Total, tc.Want.Pending, tc.Want.Failed)
			}
		})
	}
}

// The row's counts are cifold's, but which events fire stays an exact match on the lower-case
// values GitHub sends. Each case pins both for the same fetch: a head the shared fold reads as
// failed or pending must not change what the watch has always announced.
func TestGitHubPollEventsKeepTheirExactMatchWhileCountsAreShared(t *testing.T) {
	run := func(status, conclusion string) map[string]any {
		return map[string]any{"id": 1, "name": "j", "status": status, "conclusion": conclusion, "completed_at": "t"}
	}
	runs := func(rs ...map[string]any) []any {
		out := make([]any, 0, len(rs))
		for _, r := range rs {
			r["id"] = len(out) + 1
			out = append(out, r)
		}
		return out
	}
	status := func(state string) []any { return []any{map[string]any{"context": "ci/x", "state": state}} }
	for _, tc := range []struct {
		name     string
		runs     []any
		statuses []any
		events   string
		view     ViewChecks
	}{
		{"stale alone is completed, not failed", runs(run("completed", "stale")), nil,
			"pr.checks.completed,pr.mergeable,pr.ready", ViewChecks{State: ChecksFailed, Total: 1, Failed: 1}},
		{"stale with a queued run is not failing", runs(run("completed", "stale"), run("queued", "")), nil,
			"pr.mergeable", ViewChecks{State: ChecksRunning, Total: 2, Pending: 1, Failed: 1}},
		{"expected status does not hold the completion", nil, status("expected"),
			"pr.checks.completed,pr.mergeable,pr.ready", ViewChecks{State: ChecksRunning, Total: 1, Pending: 1}},
		{"unknown status does not hold the completion", nil, status("whatever"),
			"pr.checks.completed,pr.mergeable,pr.ready", ViewChecks{State: ChecksRunning, Total: 1, Pending: 1}},
		{"upper-case PENDING status does not hold the completion", nil, status("PENDING"),
			"pr.checks.completed,pr.mergeable,pr.ready", ViewChecks{State: ChecksRunning, Total: 1, Pending: 1}},
		{"upper-case COMPLETED run still holds the completion", runs(run("COMPLETED", "success")), nil,
			"pr.mergeable", ViewChecks{State: ChecksPassed, Total: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGitHub()
			f.bodies[pullPath] = openPull(boolp(true), "clean")
			// An absent list is an empty array in a real answer: null is a defective one (Unverified).
			runs, statuses := append([]any{}, tc.runs...), append([]any{}, tc.statuses...)
			f.bodies[runsPath] = map[string]any{"total_count": len(runs), "check_runs": runs}
			f.bodies[statusPath] = map[string]any{"total_count": len(statuses), "statuses": statuses}
			f.bodies[reviewsPath] = []any{}
			g := newTestGitHub(t, f)
			evs, _, hint, err := g.Poll(context.Background(), "github:o/r#7", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := types(evs); got != tc.events {
				t.Errorf("events = %s, want %s", got, tc.events)
			}
			if hint.View.Checks != tc.view {
				t.Errorf("view = %+v, want %+v", hint.View.Checks, tc.view)
			}
		})
	}
}
