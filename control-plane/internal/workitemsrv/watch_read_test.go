package workitemsrv

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/watchingress"
)

func TestLiveOfWatchRead(t *testing.T) {
	read := func(mod func(*watchingress.PRRead)) watchingress.PRRead {
		r := watchingress.PRRead{}
		r.Title, r.State, r.Merge, r.Head = "t", "open", "mergeable", "abc"
		r.Checks.State, r.Checks.Total = "passed", 3
		mod(&r)
		return r
	}
	const passed = `{"state":"success","total":3,"failed":0,"pending":0}`
	for name, tc := range map[string]struct {
		r                                    watchingress.PRRead
		state, checks, mergeable             string
		keepChecks, keepMergeable, keepLabel bool
	}{
		"whole":   {read(func(*watchingress.PRRead) {}), "open", passed, "clean", false, false, true},
		"draft":   {read(func(r *watchingress.PRRead) { r.State = "draft" }), "in_progress", passed, "clean", false, false, true},
		"running": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Pending = "running", 2 }), "open", `{"state":"pending","total":3,"failed":0,"pending":2}`, "clean", false, false, true},
		"no CI":   {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Total = "", 0 }), "open", "", "clean", false, false, true},
		"partial": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Partial = "partial", true }), "open", "", "clean", true, false, true},
		"partial but red": {read(func(r *watchingress.PRRead) {
			r.Checks.State, r.Checks.Partial, r.Checks.Failed, r.Checks.Observed = "failed", true, 1, 2
		}),
			"open", `{"state":"failure","total":2,"failed":1,"pending":0}`, "clean", false, false, true},
		"stale": {read(func(r *watchingress.PRRead) { r.Stale = true }), "open", "", "", true, true, true},
		// The watch bar says "running" while a check has already failed; the rail says failure.
		"failed and running": {read(func(r *watchingress.PRRead) {
			r.Checks.State, r.Checks.Pending, r.Checks.Failed = "running", 1, 1
		}), "open", `{"state":"failure","total":3,"failed":1,"pending":1}`, "clean", false, false, true},
		"partial red with pending, observed counts": {read(func(r *watchingress.PRRead) {
			r.Checks.State, r.Checks.Partial, r.Checks.Pending, r.Checks.Failed, r.Checks.Total, r.Checks.Observed = "running", true, 1, 1, 150, 2
		}), "open", `{"state":"failure","total":2,"failed":1,"pending":1}`, "clean", false, false, true},
		"unverified": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Total, r.Checks.Unverified = "", 0, true }), "open", "", "clean", true, false, true},
		"unverified but red": {read(func(r *watchingress.PRRead) { r.Checks.State, r.Checks.Failed, r.Checks.Unverified = "failed", 1, true }),
			"open", `{"state":"failure","total":1,"failed":1,"pending":0}`, "clean", false, false, true},
		"mergeability not read": {read(func(r *watchingress.PRRead) { r.Merge, r.MergeUnread = "unknown", true }), "open", passed, "", false, true, true},
		"computing":             {read(func(r *watchingress.PRRead) { r.Merge = "unknown" }), "open", passed, "unknown", false, false, true},
		"conflict":              {read(func(r *watchingress.PRRead) { r.Merge = "conflict" }), "open", passed, "conflict", false, false, true},
		"merged":                {read(func(r *watchingress.PRRead) { r.State, r.Merge, r.Head = "merged", "", "" }), "done", "", "", false, false, true},
		"closed":                {read(func(r *watchingress.PRRead) { r.State = "closed" }), "done", "", "", false, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := liveOfWatchRead(tc.r)
			if l.State != tc.state || l.Checks != tc.checks || l.Mergeable != tc.mergeable ||
				l.KeepChecks != tc.keepChecks || l.KeepMergeable != tc.keepMergeable || l.KeepLabels != tc.keepLabel {
				t.Errorf("live = %+v", l)
			}
			if tc.state == "done" && l.Head != "" {
				t.Errorf("a finished PR carries a head: %+v", l)
			}
		})
	}
}
