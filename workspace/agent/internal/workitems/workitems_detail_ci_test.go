package workitems

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const ciBase = "/repos/acme/web"

var ciGreenRuns = `{"total_count":2,"check_runs":[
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

// #5501, #5514: ChecksRead tells a whole CI answer, even an empty one, from a read that failed or
// came back short, because the CP writes the CI columns of its cache only for the former. Every
// source must be read in full: check runs, commit statuses and, for an open pull request, the
// workflow runs. A body that merely parses (`{}`, `null`, a missing array) is not a read: only a
// present, empty array is a real empty.
func TestGitHubPanelChecksRead(t *testing.T) {
	status := ciBase + "/commits/" + mergeSHA + "/status"
	runs := ciBase + "/actions/runs"
	checkRuns := ciBase + "/commits/" + mergeSHA + "/check-runs"
	whole := map[string]string{status: `{"total_count":0,"statuses":[]}`, runs: `{"total_count":0,"workflow_runs":[]}`}
	with := func(over map[string]string) map[string]string {
		r := map[string]string{}
		for k, v := range whole {
			r[k] = v
		}
		for k, v := range over {
			r[k] = v
		}
		return ciRoutes(r)
	}
	for name, tc := range map[string]struct {
		routes map[string]string
		want   bool
	}{
		"every source read in full": {with(nil), true},
		"workflows awaiting approval": {with(map[string]string{
			runs: `{"total_count":1,"workflow_runs":[{"status":"completed","conclusion":"action_required","check_suite_id":9}]}`,
		}), true},
		"no CI at all, as empty arrays":                 {with(map[string]string{checkRuns: `{"total_count":0,"check_runs":[]}`}), true},
		"workflow runs not read (Actions-only failure)": {ciRoutes(map[string]string{status: whole[status]}), false},
		"statuses not read":                             {ciRoutes(map[string]string{runs: whole[runs]}), false},
		"check runs not read": {map[string]string{
			ciBase + "/pulls/3": string(mergePR(``)), status: whole[status], runs: whole[runs],
		}, false},
		"check runs on more than one page": {with(map[string]string{
			checkRuns: `{"total_count":300,"check_runs":[{"name":"build","status":"completed","conclusion":"success","check_suite":{"id":1}}]}`,
		}), false},
		"check runs 200 with no array":        {with(map[string]string{checkRuns: `{}`}), false},
		"check runs 200 null":                 {with(map[string]string{checkRuns: `null`}), false},
		"check runs truncated":                {with(map[string]string{checkRuns: `{"total_count":2,"check_runs":[{"name":"b`}), false},
		"statuses 200 with no array":          {with(map[string]string{status: `{}`}), false},
		"statuses broken JSON":                {with(map[string]string{status: `{"statuses":[`}), false},
		"statuses beyond the page":            {with(map[string]string{status: `{"total_count":120,"statuses":[{"context":"a","state":"success"}]}`}), false},
		"statuses without a total_count":      {with(map[string]string{status: `{"statuses":[]}`}), false},
		"statuses with a null total_count":    {with(map[string]string{status: `{"total_count":null,"statuses":[]}`}), false},
		"statuses with a negative count":      {with(map[string]string{status: `{"total_count":-1,"statuses":[]}`}), false},
		"check runs without a total_count":    {with(map[string]string{checkRuns: `{"check_runs":[]}`}), false},
		"workflow runs without a total_count": {with(map[string]string{runs: `{"workflow_runs":[]}`}), false},
		"workflow runs 200 with no array":     {with(map[string]string{runs: `{}`}), false},
		"workflow runs broken JSON":           {with(map[string]string{runs: `{"workflow_runs":[{"sta`}), false},
		"workflow runs beyond the page":       {with(map[string]string{runs: `{"total_count":130,"workflow_runs":[{"status":"completed","conclusion":"success","check_suite_id":1}]}`}), false},
		// A red is certain whatever else is missing: the read is written with counts that are a
		// lower bound rather than dropped for a stale green.
		"a red in a partial statuses page": {with(map[string]string{
			status: `{"total_count":120,"statuses":[{"context":"a","state":"failure"}]}`}), true},
		"a red with the workflow runs unread": {ciRoutes(map[string]string{
			status: `{"statuses":[{"context":"a","state":"error"}]}`}), true},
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

// #6460: a red counts as read however little else answered, so the panel is told separately that a
// source is missing: held workflows may be behind it.
func TestGitHubPanelChecksPartialWithARed(t *testing.T) {
	status := ciBase + "/commits/" + mergeSHA + "/status"
	red := `{"total_count":1,"statuses":[{"context":"dco","state":"failure"}]}`
	for name, tc := range map[string]struct {
		routes  map[string]string
		partial bool
	}{
		"workflow runs unread": {ciRoutes(map[string]string{status: red}), true},
		"every source read": {ciRoutes(map[string]string{
			status: red, ciBase + "/actions/runs": `{"total_count":0,"workflow_runs":[]}`,
		}), false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHubScopes(t, nil, tc.routes)
			out, err := githubPullRequestDetail("tok", "acme/web#3")
			if err != nil {
				t.Fatal(err)
			}
			if !out.ChecksRead || out.ChecksPartial != tc.partial {
				t.Errorf("checksRead=%v checksPartial=%v, want true / %v", out.ChecksRead, out.ChecksPartial, tc.partial)
			}
		})
	}
}

// A draft is "in_progress" and is judged against its workflow runs like an open one: a workflow that
// never started leaves no check run, so empty check runs and statuses are not "no CI" for it.
func TestGitHubPanelChecksReadDraftNeedsRuns(t *testing.T) {
	draft := strings.Replace(string(mergePR(``)), `"mergeable":true,`, `"mergeable":true,"draft":true,`, 1)
	routes := func(runs string) map[string]string {
		r := map[string]string{
			ciBase + "/pulls/3":                             draft,
			ciBase + "/commits/" + mergeSHA + "/check-runs": `{"total_count":0,"check_runs":[]}`,
			ciBase + "/commits/" + mergeSHA + "/status":     `{"total_count":0,"statuses":[]}`,
		}
		if runs != "" {
			r[ciBase+"/actions/runs"] = runs
		}
		return r
	}
	for name, tc := range map[string]struct {
		runs      string
		read      bool
		wantState string
	}{
		"runs unread":         {"", false, ""},
		"runs read, none":     {`{"total_count":0,"workflow_runs":[]}`, true, ""},
		"startup failure run": {`{"total_count":1,"workflow_runs":[{"status":"completed","conclusion":"startup_failure","check_suite_id":9}]}`, true, "failure"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHubScopes(t, nil, routes(tc.runs))
			out, err := githubPullRequestDetail("tok", "acme/web#3")
			if err != nil {
				t.Fatal(err)
			}
			if out.State != "in_progress" || out.ChecksRead != tc.read || out.Checks.State != tc.wantState {
				t.Errorf("state=%q checksRead=%v checks=%+v, want in_progress / %v / %q", out.State, out.ChecksRead, out.Checks, tc.read, tc.wantState)
			}
		})
	}
}

// A closed pull request has no workflow runs to judge, so its statuses and check runs alone make
// a whole read.
func TestGitHubPanelChecksReadClosedNeedsNoRuns(t *testing.T) {
	closed := strings.Replace(string(mergePR(``)), `"state":"open"`, `"state":"closed"`, 1)
	fakeGitHubScopes(t, nil, map[string]string{
		ciBase + "/pulls/3": closed, ciBase + "/commits/" + mergeSHA + "/check-runs": ciGreenRuns,
		ciBase + "/commits/" + mergeSHA + "/status": `{"total_count":0,"statuses":[]}`,
	})
	out, err := githubPullRequestDetail("tok", "acme/web#3")
	if err != nil || !out.ChecksRead {
		t.Fatalf("err=%v checksRead=%v, want a whole read", err, out != nil && out.ChecksRead)
	}
}

// #5514: a pull request body without the `mergeable` key is not an answer; null is GitHub's own
// "still computing" and is.
func TestGitHubPanelMergeableRead(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		read bool
		want string
	}{
		"true":    {`"mergeable":true,`, true, "clean"},
		"false":   {`"mergeable":false,`, true, "conflict"},
		"null":    {`"mergeable":null,`, true, "unknown"},
		"absent":  {``, false, "unknown"},
		"garbage": {`"mergeable":"x",`, false, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"number":3,"state":"open","title":"t",` + tc.body + `"base":{"ref":"main","repo":{"full_name":"acme/web"}},"head":{"ref":"f","sha":"` + mergeSHA + `"}}`
			out, _, err := parseGitHubPullRequest([]byte(body), "acme/web#3")
			if err != nil {
				t.Fatal(err)
			}
			if out.MergeableRead != tc.read || out.Mergeable != tc.want {
				t.Errorf("mergeableRead=%v mergeable=%q, want %v / %q", out.MergeableRead, out.Mergeable, tc.read, tc.want)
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

// #5514: the panel follows the build statuses' next link, and only a read of every page makes a
// whole answer. A page that fails, is not a status list, leaves the host or runs past the page
// budget leaves the stored CI alone, unless the pages read already hold a red.
func TestBitbucketPanelChecksReadFollowsPages(t *testing.T) {
	const ok, bad = `{"values":[{"state":"SUCCESSFUL"},{"state":"SUCCESSFUL"}]%s}`, `{"values":[{"state":"FAILED"}]%s}`
	next := func(body, to string) string { return strings.Replace(body, "%s", `,"next":"`+to+`"`, 1) }
	last := func(body string) string { return strings.Replace(body, "%s", "", 1) }
	for _, tc := range []struct {
		name         string
		first        func(base string) string
		p2           string // body of /p2, "" = 500
		p2Next       bool   // p2 links to /p3, which is a green last page
		read         bool
		total, fails int
	}{
		{"two whole pages", func(b string) string { return next(ok, b+"/p2") }, last(ok), false, true, 4, 0},
		{"three whole pages", func(b string) string { return next(ok, b+"/p2") }, next(ok, "BASE/p3"), true, true, 6, 0},
		{"page two fails, green so far", func(b string) string { return next(ok, b+"/p2") }, "", false, false, 2, 0},
		{"page two fails, red on page one", func(b string) string { return next(bad, b+"/p2") }, "", false, true, 1, 1},
		{"page two is not a status list", func(b string) string { return next(ok, b+"/p2") }, `{}`, false, false, 2, 0},
		{"page two has an unknown state", func(b string) string { return next(ok, b+"/p2") }, `{"values":[{"state":"WEIRD"}]}`, false, false, 2, 0},
		{"next leaves the API host", func(string) string { return next(ok, "https://elsewhere.example/p2") }, last(ok), false, false, 2, 0},
		{"red on page two after a failure of page three", func(b string) string { return next(ok, b+"/p2") }, next(bad, "BASE/missing"), true, true, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var base string
			var hits []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits = append(hits, r.URL.Path)
				switch {
				case r.URL.Path == "/p2":
					if tc.p2 == "" {
						http.Error(w, "boom", http.StatusInternalServerError)
						return
					}
					_, _ = w.Write([]byte(strings.ReplaceAll(tc.p2, "BASE", base)))
				case r.URL.Path == "/p3":
					_, _ = w.Write([]byte(last(ok)))
				case strings.HasSuffix(r.URL.Path, "/statuses"):
					_, _ = w.Write([]byte(tc.first(base)))
				case strings.HasSuffix(r.URL.Path, "/diffstat"):
					_, _ = w.Write([]byte(`{"values":[]}`))
				case strings.HasSuffix(r.URL.Path, "/mergeability/checks"):
					_, _ = w.Write([]byte(`{"values":[]}`))
				default:
					_, _ = w.Write([]byte(`{"id":7,"title":"t","state":"MERGED","source":{"branch":{"name":"feat"},"commit":{"hash":"ab37a6993eb1"}},
					  "destination":{"branch":{"name":"main"},"repository":{"full_name":"acme/web"}},"participants":[]}`))
				}
			}))
			defer srv.Close()
			base = srv.URL
			prev := BitbucketAPIBase
			BitbucketAPIBase = srv.URL
			defer func() { BitbucketAPIBase = prev }()
			out, err := bitbucketFetchPRDetail("Bearer x", "acme/web", 7, "acme/web#7")
			if err != nil {
				t.Fatal(err)
			}
			if out.ChecksRead != tc.read || out.Checks.Total != tc.total || out.Checks.Failed != tc.fails {
				t.Errorf("checksRead=%v checks=%+v (hits %v), want read=%v total=%d failed=%d",
					out.ChecksRead, out.Checks, hits, tc.read, tc.total, tc.fails)
			}
		})
	}
}

// A chain longer than the page budget is not read in full.
func TestBitbucketPanelChecksReadPageBudget(t *testing.T) {
	var base string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"values":[{"state":"SUCCESSFUL"}],"next":"` + base + `/more"}`))
	}))
	defer srv.Close()
	base = srv.URL
	prev := BitbucketAPIBase
	BitbucketAPIBase = srv.URL
	defer func() { BitbucketAPIBase = prev }()
	first := []byte(`{"values":[{"state":"SUCCESSFUL"}],"next":"` + base + `/more"}`)
	if c, read := bitbucketReadStatuses("Bearer x", first); read || c.Total != bitbucketDetailStatusPages {
		t.Errorf("an endless chain read=%v counts=%+v, want %d pages and not read", read, c, bitbucketDetailStatusPages)
	}
}

// #5514: a 200 from the mergeability endpoint that is not a list of checks parses to "unknown",
// which is no answer about the pull request.
func TestBitbucketPanelMergeableReadNeedsAList(t *testing.T) {
	for body, want := range map[string]bool{
		`{"values":[{"type":"git_mergeability_check","status":"PASSED","reason":"clean"}]}`: true,
		`{"values":[]}`:             true,
		`{}`:                        false,
		`{"values":[{"type":"x"}]}`: false,
		`[`:                         false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/mergeability/checks"):
				_, _ = w.Write([]byte(body))
			case strings.HasSuffix(r.URL.Path, "/statuses"), strings.HasSuffix(r.URL.Path, "/diffstat"):
				_, _ = w.Write([]byte(`{"values":[]}`))
			case strings.Contains(r.URL.Path, "/commit/"):
				_, _ = w.Write([]byte(`{"hash":"ab37a6993eb1ab37a6993eb1ab37a6993eb1ab37"}`))
			default:
				_, _ = w.Write([]byte(`{"id":7,"title":"t","state":"OPEN","source":{"branch":{"name":"feat"},"commit":{"hash":"ab37a6993eb1"}},
				  "destination":{"branch":{"name":"main"},"repository":{"full_name":"acme/web"}},"participants":[]}`))
			}
		}))
		prev := BitbucketAPIBase
		BitbucketAPIBase = srv.URL
		out, err := bitbucketFetchPRDetail("Bearer x", "acme/web", 7, "acme/web#7")
		BitbucketAPIBase = prev
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if out.MergeableRead != want {
			t.Errorf("mergeability body %q: mergeableRead=%v, want %v", body, out.MergeableRead, want)
		}
	}
}

// #5514 review: a failure next to an entry the fold cannot trust is still a failure. The page is
// not whole, so nothing but the red is written, with the valid entries as a lower bound.
func TestBitbucketStatusPageKeepsAValidRedBesideAnUnknownEntry(t *testing.T) {
	for name, tc := range map[string]struct {
		body        string
		read        bool
		total, fail int
	}{
		"red and unknown":   {`{"values":[{"state":"FAILED"},{"state":"WEIRD"}]}`, true, 1, 1},
		"red and no state":  {`{"values":[{"state":"FAILED"},{}]}`, true, 1, 1},
		"green and unknown": {`{"values":[{"state":"SUCCESSFUL"},{"state":"WEIRD"}]}`, false, 1, 0},
		"stopped is a red":  {`{"values":[{"state":"STOPPED"},{"state":"WEIRD"}]}`, true, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			c, read := bitbucketReadStatuses("Bearer x", []byte(tc.body))
			if read != tc.read || c.Total != tc.total || c.Failed != tc.fail {
				t.Errorf("read=%v counts=%+v, want read=%v total=%d failed=%d", read, c, tc.read, tc.total, tc.fail)
			}
		})
	}
}

// #5514 review round 2: an element the fold cannot trust (a completed run with no conclusion, a
// status with no state, a run with no status) must not become a confirmed green. It is left out
// of the counts and the answer is not whole, but a valid red beside it is kept.
func TestGitHubPanelChecksReadNeedsWholeElements(t *testing.T) {
	status := ciBase + "/commits/" + mergeSHA + "/status"
	runs := ciBase + "/actions/runs"
	checkRuns := ciBase + "/commits/" + mergeSHA + "/check-runs"
	whole := map[string]string{status: `{"total_count":0,"statuses":[]}`, runs: `{"total_count":0,"workflow_runs":[]}`}
	with := func(over map[string]string) map[string]string {
		r := map[string]string{}
		for k, v := range whole {
			r[k] = v
		}
		for k, v := range over {
			r[k] = v
		}
		return ciRoutes(r)
	}
	for name, tc := range map[string]struct {
		routes map[string]string
		read   bool
		state  string
	}{
		"completed check run without a conclusion": {with(map[string]string{
			checkRuns: `{"total_count":1,"check_runs":[{"name":"build","status":"completed"}]}`}), false, ""},
		"check run without a status": {with(map[string]string{
			checkRuns: `{"total_count":1,"check_runs":[{"name":"build","conclusion":"success"}]}`}), false, ""},
		"a red beside a damaged check run": {with(map[string]string{
			checkRuns: `{"total_count":2,"check_runs":[{"name":"build","status":"completed"},{"name":"t","status":"completed","conclusion":"failure"}]}`}), true, "failure"},
		"status without a state": {with(map[string]string{
			status: `{"total_count":1,"statuses":[{"context":"x"}]}`}), false, "success"},
		"completed workflow run without a conclusion": {with(map[string]string{
			runs: `{"total_count":1,"workflow_runs":[{"status":"completed","check_suite_id":9}]}`}), false, "success"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHubScopes(t, nil, tc.routes)
			out, err := githubPullRequestDetail("tok", "acme/web#3")
			if err != nil {
				t.Fatal(err)
			}
			if out.ChecksRead != tc.read || (tc.state != "" && out.Checks.State != tc.state) {
				t.Errorf("checksRead=%v checks=%+v, want read=%v state=%q", out.ChecksRead, out.Checks, tc.read, tc.state)
			}
		})
	}
}

// #5514 review round 2: the pages after the first share one short budget and are not retried, so a
// slow Bitbucket cannot cost the whole panel. What was read by then comes back.
func TestBitbucketExtraStatusPagesAreTimeBounded(t *testing.T) {
	var base string
	var slowHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p2" {
			slowHits.Add(1)
			time.Sleep(500 * time.Millisecond)
			return
		}
		_, _ = w.Write([]byte(`{"values":[{"state":"FAILED"}],"next":"` + base + `/p2"}`))
	}))
	defer srv.Close()
	base = srv.URL
	prev, prevBudget := BitbucketAPIBase, bitbucketExtraPagesBudget
	BitbucketAPIBase, bitbucketExtraPagesBudget = srv.URL, 50*time.Millisecond
	defer func() { BitbucketAPIBase, bitbucketExtraPagesBudget = prev, prevBudget }()
	start := time.Now()
	first := []byte(`{"values":[{"state":"FAILED"}],"next":"` + base + `/p2"}`)
	c, read := bitbucketReadStatuses("Bearer x", first)
	if time.Since(start) > 400*time.Millisecond || slowHits.Load() != 1 {
		t.Errorf("took %v with %d requests of the slow page, want it cut at the budget and not retried", time.Since(start), slowHits.Load())
	}
	if !read || c.Failed != 1 || c.State != "failure" {
		t.Errorf("read=%v counts=%+v, want the red of page one kept", read, c)
	}
}

// #6460: a fork's workflows held for a maintainer's approval are runs completed as action_required
// with no job. They wait; a real red beside them, or a workflow that could not start, stays red.
func TestGitHubPanelCIWorkflowRunsAwaitingApproval(t *testing.T) {
	held := `{"status":"completed","conclusion":"action_required","check_suite_id":7},
	  {"status":"completed","conclusion":"action_required","check_suite_id":8},
	  {"status":"completed","conclusion":"action_required","check_suite_id":9}`
	noChecks := `{"total_count":0,"check_runs":[]}`
	for name, tc := range map[string]struct {
		checkRuns, runs string
		want            workItemChecksOut
	}{
		"three held, no check run": {noChecks, `{"total_count":3,"workflow_runs":[` + held + `]}`,
			workItemChecksOut{State: "pending", Total: 3, Pending: 3, AwaitingApproval: 3}},
		"held beside a failed check": {
			`{"total_count":1,"check_runs":[{"name":"dco","status":"completed","conclusion":"failure","check_suite":{"id":1}}]}`,
			`{"total_count":3,"workflow_runs":[` + held + `]}`,
			workItemChecksOut{State: "failure", Total: 4, Failed: 1, Pending: 3, AwaitingApproval: 3}},
		"held beside a startup failure": {noChecks,
			`{"total_count":4,"workflow_runs":[` + held + `,{"status":"completed","conclusion":"startup_failure","check_suite_id":10}]}`,
			workItemChecksOut{State: "failure", Total: 4, Failed: 1, Pending: 3, AwaitingApproval: 3}},
		"an action_required check run is still a failure": {
			`{"total_count":1,"check_runs":[{"name":"cla","status":"completed","conclusion":"action_required","check_suite":{"id":1}}]}`,
			`{"total_count":1,"workflow_runs":[{"status":"completed","conclusion":"action_required","check_suite_id":1}]}`,
			workItemChecksOut{State: "failure", Total: 1, Failed: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			got := ciDetail(t, ciRoutes(map[string]string{
				ciBase + "/commits/" + mergeSHA + "/check-runs": tc.checkRuns,
				ciBase + "/actions/runs":                        tc.runs,
			}))
			if got != tc.want {
				t.Errorf("= %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The held runs are part of pending beside a queued run and a required context nobody reported,
// and, not being red, no longer hide that context.
func TestGitHubPanelCIAwaitingApprovalBesidePending(t *testing.T) {
	got := ciDetail(t, ciRoutes(map[string]string{
		ciBase + "/actions/runs": `{"workflow_runs":[
		  {"status":"completed","conclusion":"action_required","check_suite_id":7},
		  {"status":"queued","check_suite_id":8}]}`,
		ciBase + "/rules/branches/main": `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"e2e"}]}}]`,
	}))
	want := workItemChecksOut{State: "pending", Total: 5, Pending: 3, AwaitingApproval: 1}
	if got != want {
		t.Errorf("= %+v, want %+v", got, want)
	}
}

// The hook's read says the pending checks are held only when nothing else is pending: a row
// words "waiting for approval" for that, and a queued run beside held ones still runs.
func TestGitHubPanelReadHandsOverWhetherEveryPendingCheckIsHeld(t *testing.T) {
	seedGitHubToken(t)
	held := `{"status":"completed","conclusion":"action_required","check_suite_id":7}`
	for name, tc := range map[string]struct {
		runs string
		want bool
	}{
		"only held":           {`{"total_count":1,"workflow_runs":[` + held + `]}`, true},
		"a queued run beside": {`{"total_count":2,"workflow_runs":[` + held + `,{"status":"queued","check_suite_id":8}]}`, false},
		"none held":           {`{"total_count":1,"workflow_runs":[{"status":"queued","check_suite_id":8}]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			fakeGitHubScopes(t, nil, ciRoutes(map[string]string{
				ciBase + "/commits/" + mergeSHA + "/check-runs": `{"total_count":0,"check_runs":[]}`,
				ciBase + "/actions/runs":                        tc.runs,
			}))
			code, reads := detailWithRead(t, `{"provider":"github","key":"acme/web#3","kind":"pr"}`)
			if code != http.StatusOK || len(reads) != 1 {
				t.Fatalf("status %d, reads %v", code, reads)
			}
			if r := reads[0]; r.ChecksHeld != tc.want || !r.ChecksPending || r.Checks != "pending" {
				t.Errorf("read = %+v, want pending with ChecksHeld %v", r, tc.want)
			}
		})
	}
}
