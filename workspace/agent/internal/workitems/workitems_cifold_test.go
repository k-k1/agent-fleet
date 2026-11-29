package workitems

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold/cifoldtest"
)

// The panel and the rail count the shared fixtures (cifoldtest) as the table says; the watch
// source runs the same table in watch/github_cifold_test.go, so one fixture gives the same
// total/pending/failed on all three.

// panelChecks is the panel's own path: the check-runs body, then the status lookup of
// githubFoldExtraChecks (a closed pull request, so no workflow-run or required-context lookups).
func panelChecks(t *testing.T, tc cifoldtest.Case) workItemChecksOut {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/status") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(tc.StatusBody())
	}))
	defer srv.Close()
	body := tc.CheckRunsBody()
	out := &workItemDetailOut{State: "closed", Checks: parseGitHubCheckRuns(body)}
	githubFoldExtraChecks("tok", srv.URL, "o/r#1", "abc", out, body)
	return out.Checks
}

func TestPanelAndRailCountSharedCasesAlike(t *testing.T) {
	for _, tc := range cifoldtest.Cases() {
		t.Run(tc.Name, func(t *testing.T) {
			want := workItemChecksOut{
				State: tc.Want.State, Total: tc.Want.Total, Pending: tc.Want.Pending, Failed: tc.Want.Failed,
			}
			if got := panelChecks(t, tc); got != want {
				t.Errorf("panel = %+v, want %+v", got, want)
			}
			rail := parseGitHubPRStatuses(tc.RollupBody("N1"))["N1"]
			if rail.checks != want {
				t.Errorf("rail = %+v, want %+v", rail.checks, want)
			}
		})
	}
}
