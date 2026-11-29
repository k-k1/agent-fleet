package workitems

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const ciBase = "/repos/acme/web"

var ciGreenRuns = `{"check_runs":[
  {"name":"build","status":"completed","conclusion":"success","check_suite":{"id":1}},
  {"name":"test","status":"completed","conclusion":"success","check_suite":{"id":1}}]}`

func ciRoutes(extra map[string]string) map[string]string {
	r := map[string]string{
		ciBase + "/pulls/3":                             string(mergePR(``)),
		ciBase + "/commits/" + mergeSHA + "/check-runs": ciGreenRuns,
	}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func ciDetail(t *testing.T, routes map[string]string) workItemChecksOut {
	t.Helper()
	fakeGitHubScopes(t, nil, routes)
	out, err := githubPullRequestDetail("tok", "acme/web#3")
	if err != nil {
		t.Fatalf("an extra lookup must never fail the panel: %v", err)
	}
	return out.Checks
}

func TestGitHubPanelCIBaseline(t *testing.T) {
	// Every extra lookup 404s: the line is what the check runs alone said.
	if got := ciDetail(t, ciRoutes(nil)); got.State != "success" || got.Total != 2 {
		t.Errorf("degraded = %+v, want the check-run-only success", got)
	}
}

func TestGitHubPanelCIUnreportedRequiredRuleset(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/rules/branches/main": `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"},{"context":"e2e"}]}}]`,
	}))
	if got.State != "pending" || got.Pending != 1 || got.Total != 3 {
		t.Errorf("= %+v, want pending with the unreported e2e counted", got)
	}
}

func TestGitHubPanelCIUnreportedRequiredClassic(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/branches/main": `{"protection":{"required_status_checks":{"contexts":["test","lint"]}}}`,
	}))
	if got.State != "pending" || got.Pending != 1 {
		t.Errorf("= %+v, want pending for lint", got)
	}
}

func TestGitHubPanelCIQueuedWorkflowRun(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/actions/runs": `{"workflow_runs":[
		  {"status":"queued","check_suite_id":9},
		  {"status":"in_progress","check_suite_id":1},
		  {"status":"completed","check_suite_id":8}]}`,
	}))
	// suite 1 already has check runs (counted through them), suite 8 is done.
	if got.State != "pending" || got.Pending != 1 || got.Total != 3 {
		t.Errorf("= %+v, want only the queued run on a new suite counted", got)
	}
}

func TestGitHubPanelCICommitStatuses(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/commits/" + mergeSHA + "/status": `{"statuses":[{"context":"legacy","state":"failure"}]}`,
	}))
	if got.State != "failure" || got.Failed != 1 || got.Total != 3 {
		t.Errorf("= %+v, want the failing status to turn the line red", got)
	}
	got = ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/commits/" + mergeSHA + "/status": `{"statuses":[{"context":"legacy","state":"success"}]}`,
		ciBase + "/rules/branches/main":             `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"legacy"}]}}]`,
	}))
	if got.State != "success" || got.Total != 3 {
		t.Errorf("= %+v, want a required context satisfied by a status to be green", got)
	}
}

func TestGitHubPanelCIBrokenExtraBodies(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/commits/" + mergeSHA + "/status": `not json`,
		ciBase + "/actions/runs":                    `{"workflow_runs":"x"}`,
		ciBase + "/rules/branches/main":             `{}`,
		ciBase + "/branches/main":                   `[]`,
	}))
	if got.State != "success" || got.Total != 2 {
		t.Errorf("= %+v, want the check-run-only success", got)
	}
}

func TestGitHubPanelCIStartupFailureRunWithoutCheckRuns(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/actions/runs": `{"workflow_runs":[
		  {"status":"completed","conclusion":"startup_failure","check_suite_id":9},
		  {"status":"completed","conclusion":"success","check_suite_id":8}]}`,
	}))
	if got.State != "failure" || got.Failed != 1 || got.Total != 3 {
		t.Errorf("= %+v, want the run that never created jobs to turn the line red", got)
	}
}

func TestGitHubPanelCIIncompleteCheckRunPageSkipsJudgement(t *testing.T) {
	page := `{"total_count":150,"check_runs":[
	  {"name":"build","status":"completed","conclusion":"success","check_suite":{"id":1}}]}`
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/commits/" + mergeSHA + "/check-runs": page,
		ciBase + "/rules/branches/main":                 `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"on-page-two"}]}}]`,
		ciBase + "/actions/runs":                        `{"workflow_runs":[{"status":"queued","check_suite_id":5}]}`,
	}))
	if got.State != "success" || got.Total != 1 {
		t.Errorf("= %+v, want no pending guessed from a partial page", got)
	}
}

// #5501: ChecksRead tells a whole CI answer, even an empty one, from a read that failed, because
// the CP writes the CI columns of its cache only for the former.
func TestGitHubPanelChecksRead(t *testing.T) {
	status := ciBase + "/commits/" + mergeSHA + "/status"
	for name, tc := range map[string]struct {
		routes map[string]string
		want   bool
	}{
		"runs and statuses read": {ciRoutes(map[string]string{status: `{"statuses":[]}`}), true},
		"no CI at all": {map[string]string{
			ciBase + "/pulls/3":                             string(mergePR(``)),
			ciBase + "/commits/" + mergeSHA + "/check-runs": `{"total_count":0,"check_runs":[]}`,
			status: `{"statuses":[]}`,
		}, true},
		"statuses not read": {ciRoutes(nil), false},
		"check runs not read": {map[string]string{
			ciBase + "/pulls/3": string(mergePR(``)),
			status:              `{"statuses":[]}`,
		}, false},
		"check runs on more than one page": {ciRoutes(map[string]string{
			ciBase + "/commits/" + mergeSHA + "/check-runs": `{"total_count":300,"check_runs":[{"name":"build","status":"completed","conclusion":"success","check_suite":{"id":1}}]}`,
			status: `{"statuses":[]}`,
		}), false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHubScopes(t, nil, tc.routes)
			out, err := githubPullRequestDetail("tok", "acme/web#3")
			if err != nil {
				t.Fatal(err)
			}
			if out.ChecksRead != tc.want || !out.MergeableRead {
				t.Errorf("checksRead=%v mergeableRead=%v, want %v / true", out.ChecksRead, out.MergeableRead, tc.want)
			}
		})
	}
}

// #5502: ChecksRead on Bitbucket is a whole, well-formed answer about the head. A first page of
// green with more behind it, or a 200 that is not a status list, must not overwrite the full CI the
// session list holds; the panel's own Checks output is unchanged by this.
func TestBitbucketPanelChecksReadNeedsAWholeAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		read       bool
	}{
		{"whole and green", `{"values":[{"state":"SUCCESSFUL"}]}`, true},
		{"no statuses", `{"values":[]}`, true},
		{"green with a next page", `{"values":[{"state":"SUCCESSFUL"}],"next":"https://x/p2"}`, false},
		{"failure with a next page", `{"values":[{"state":"FAILED"}],"next":"https://x/p2"}`, true},
		{"not a status list", `{"error":"boom"}`, false},
		{"unknown state", `{"values":[{"state":"WEIRD"}]}`, false},
	} {
		var sawNext bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/statuses"):
				sawNext = slices.Contains(strings.Split(r.URL.Query().Get("fields"), ","), "next")
				_, _ = w.Write([]byte(tc.body))
			case strings.HasSuffix(r.URL.Path, "/diffstat"):
				_, _ = w.Write([]byte(`{"values":[]}`))
			case strings.HasSuffix(r.URL.Path, "/mergeability/checks"):
				_, _ = w.Write([]byte(`{"values":[]}`))
			default:
				_, _ = w.Write([]byte(`{"id":7,"title":"t","state":"MERGED","draft":false,"updated_on":"2026-09-10T07:10:55+00:00",
				  "author":{"display_name":"Taro"},"source":{"branch":{"name":"feat"},"commit":{"hash":"ab37a6993eb1"}},
				  "destination":{"branch":{"name":"main"},"repository":{"full_name":"acme/web"}},
				  "links":{"html":{"href":"https://example.test/pr/7"}},"participants":[]}`))
			}
		}))
		prev := BitbucketAPIBase
		BitbucketAPIBase = srv.URL
		out, err := bitbucketFetchPRDetail("Bearer x", "acme/web", 7, "acme/web#7")
		BitbucketAPIBase = prev
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if out.ChecksRead != tc.read || !sawNext {
			t.Errorf("%s: checksRead=%v (want %v), next requested=%v", tc.name, out.ChecksRead, tc.read, sawNext)
		}
	}
}
