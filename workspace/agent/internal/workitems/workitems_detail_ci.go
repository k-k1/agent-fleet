package workitems

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold"
)

// The check-runs list alone under-reports CI in two windows: a workflow run that is queued has
// no check run yet, and a required context that nothing has reported has neither a run nor a
// status. Both read as "every check that exists passed". githubFoldExtraChecks closes them, and
// also counts commit statuses (older CI services), which the inbox row's statusCheckRollup
// already does.
//
// Why REST lookups rather than the row's GraphQL rollup: the rollup holds only contexts that
// already reported, so it has the same blind spot for queued runs and absent required contexts,
// and its isRequired flag is computed per pull request only for contexts that exist.
//
// Every lookup here is best effort and can only move the line toward pending/failure with
// evidence: a 403 (branch protection for a non-admin), a rate limit or a malformed body leaves
// that part out, so the line degrades to what the check runs alone said — never to success
// that was not there before and never to an error for the panel.

// The base fold — check runs and commit statuses, what is pending, what is failed — is
// internal/cifold, shared with the watch source and the rail, so all three count the same CI
// the same way. Everything below that is queued workflow runs and unreported required contexts
// is panel-only: it needs extra REST lookups the watch source must not make (ADR 0133 rule 6.2,
// a 10% rate budget served by ETag 304s), so the watch and the rail can read lower than the
// panel exactly when such a run or context exists, and never otherwise.

// githubFoldExtraChecks adds commit statuses, workflow runs without check runs and unreported required
// contexts to out.Checks, which already holds the folded check runs (checkRunsBody).
func githubFoldExtraChecks(
	token, base, key, head string, out *workItemDetailOut, checkRunsBody []byte,
) {
	reported, suites, complete := githubCheckRunNames(checkRunsBody)
	c := cifold.Counts{Total: out.Checks.Total, Pending: out.Checks.Pending, Failed: out.Checks.Failed}
	sha := url.PathEscape(head)
	// A draft is "in_progress" here and has the same unfinished runs and required contexts.
	open := out.State == "open" || out.State == "in_progress"
	// Runs and required contexts are only judged against a complete check-run list: with the
	// first page alone, a context or suite on page two would read as unreported.
	judge := open && complete

	// The lookups are independent, so they go out together: serial, a slow GitHub would cost
	// the panel one client timeout per lookup.
	var statusBody, runsBody, rulesBody, branchBody []byte
	var wg sync.WaitGroup
	get := func(dst *[]byte, u string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b, err := githubGetJSON(token, u, key); err == nil {
				*dst = b
			}
		}()
	}
	get(&statusBody, fmt.Sprintf("%s/commits/%s/status?per_page=%d", base, sha, workItemDetailChecks))
	if judge {
		runsURL := fmt.Sprintf("%s/actions/runs?head_sha=%s&per_page=%d", base, sha, workItemDetailChecks)
		get(&runsBody, runsURL)
		if out.BaseBranch != "" {
			esc := strings.ReplaceAll(url.PathEscape(out.BaseBranch), "%2F", "/")
			get(&rulesBody, fmt.Sprintf("%s/rules/branches/%s", base, esc))
			get(&branchBody, fmt.Sprintf("%s/branches/%s", base, esc))
		}
	}
	wg.Wait()

	// The line is a whole answer only when every source was read in full: the check runs and the
	// commit statuses always, and for an open pull request the workflow runs too (a failed read of
	// them drops queued and never-started runs, which would read as "all passed"). Any one source
	// short of that leaves the row's stored CI alone (ChecksRead false) — except a red, below.
	statusesFull := false
	if statusBody != nil {
		_, statusesFull = githubFoldStatuses(statusBody, reported, &c)
	}
	runsFull := !judge
	awaiting := 0
	if runsBody != nil {
		var runs struct {
			TotalCount   *int `json:"total_count"`
			WorkflowRuns *[]struct {
				Status       string `json:"status"`
				Conclusion   string `json:"conclusion"`
				CheckSuiteID int64  `json:"check_suite_id"`
			} `json:"workflow_runs"`
		}
		if json.Unmarshal(runsBody, &runs) == nil && runs.WorkflowRuns != nil {
			runsFull = countCovers(runs.TotalCount, len(*runs.WorkflowRuns))
			for _, r := range *runs.WorkflowRuns {
				if !ciRunWhole(r.Status, r.Conclusion) {
					runsFull = false
					continue
				}
				// A run whose suite already has check runs is counted through them.
				if suites[r.CheckSuiteID] {
					continue
				}
				// A workflow held for a maintainer's approval (a fork's, a first-time
				// contributor's) is a run completed as action_required with no job. Nothing ran,
				// so it waits; cifold's red for that conclusion is meant for check runs.
				if strings.EqualFold(r.Status, "completed") && strings.EqualFold(r.Conclusion, "action_required") {
					c.Add(cifold.Pending, 1)
					awaiting++
					continue
				}
				// A workflow that could not start (broken YAML) creates no jobs, so no check run
				// ever records its failure.
				if k := cifold.ClassifyRun(r.Status, r.Conclusion); k != cifold.Settled {
					c.Add(k, 1)
				}
			}
		}
	}

	if c.Failed == 0 {
		for _, name := range githubRequiredContexts(rulesBody, branchBody) {
			if reported[name] {
				continue
			}
			reported[name] = true
			c.Add(cifold.Pending, 1)
		}
	}
	out.Checks = workItemChecksFrom(c)
	out.Checks.AwaitingApproval = awaiting
	// A red found in a source read in part is still a certain red (another page cannot make a
	// failed job pass), so it is written, with counts that are a lower bound. Failed is only ever
	// counted from a body that parsed. Nothing else is certain from a partial read: pending can
	// finish, green can have a red behind it.
	out.ChecksPartial = !(complete && statusesFull && runsFull)
	out.ChecksRead = !out.ChecksPartial || c.Failed > 0
}

// githubFoldStatuses counts the commit statuses of a combined-status body into c and records
// their contexts as reported. read says the body was a combined status with its `statuses` array,
// full that the array holds every status (total_count says no more exist). A malformed body, one
// without the array (`{}`, `null`) or a truncated one contributes nothing and is not a read: only
// a present, empty array is a real "no statuses".
func githubFoldStatuses(body []byte, reported map[string]bool, c *cifold.Counts) (read, full bool) {
	var st struct {
		TotalCount *int `json:"total_count"`
		Statuses   *[]struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"statuses"`
	}
	if json.Unmarshal(body, &st) != nil || st.Statuses == nil {
		return false, false
	}
	full = countCovers(st.TotalCount, len(*st.Statuses))
	for _, s := range *st.Statuses {
		// A status with no state would classify as pending (never green), but it is not an entry
		// that was read: it leaves the answer not whole.
		if s.State == "" {
			full = false
			continue
		}
		reported[s.Context] = true
		c.Add(cifold.ClassifyStatus(s.State), 1)
	}
	return true, full
}

// githubCheckRunNames returns the names of the listed check runs and the check suites they
// belong to.
//
// complete is false when the body is not a check-run list (malformed, or without its `check_runs`
// array) or the page read is not the whole list (total_count says more exist). Only a present,
// empty array is a real "no check runs".
func githubCheckRunNames(
	body []byte,
) (names map[string]bool, suites map[int64]bool, complete bool) {
	names, suites = map[string]bool{}, map[int64]bool{}
	var cr struct {
		TotalCount *int `json:"total_count"`
		CheckRuns  *[]struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			CheckSuite struct {
				ID int64 `json:"id"`
			} `json:"check_suite"`
		} `json:"check_runs"`
	}
	if json.Unmarshal(body, &cr) != nil || cr.CheckRuns == nil {
		return
	}
	complete = countCovers(cr.TotalCount, len(*cr.CheckRuns))
	for _, r := range *cr.CheckRuns {
		if !ciRunWhole(r.Status, r.Conclusion) {
			complete = false
		}
		names[r.Name] = true
		if r.CheckSuite.ID != 0 {
			suites[r.CheckSuite.ID] = true
		}
	}
	return
}

// githubRequiredContexts lists the status contexts the base branch requires, from the rulesets
// body (readable with read access) and the branch object (carrying classic protection for
// readers who can see it). A body that is absent or malformed contributes nothing.
//
// Names only: a ruleset also pins an integration_id, and a same-named check from another app does
// not satisfy it on GitHub but does here. That edge is accepted; the cost is a green line GitHub
// itself would hold back, and only for a name collision between apps.
func githubRequiredContexts(rulesBody, branchBody []byte) []string {
	var names []string
	seen := map[string]bool{}
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	if rulesBody != nil && json.Unmarshal(rulesBody, &rules) == nil {
		for _, r := range rules {
			if r.Type == "required_status_checks" {
				for _, c := range r.Parameters.Checks {
					add(c.Context)
				}
			}
		}
	}
	var br struct {
		Protection struct {
			Required struct {
				Contexts []string `json:"contexts"`
				Checks   []struct {
					Context string `json:"context"`
				} `json:"checks"`
			} `json:"required_status_checks"`
		} `json:"protection"`
	}
	if branchBody != nil && json.Unmarshal(branchBody, &br) == nil {
		for _, c := range br.Protection.Required.Contexts {
			add(c)
		}
		for _, c := range br.Protection.Required.Checks {
			add(c.Context)
		}
	}
	return names
}

// countCovers reports whether a page of n items is the whole list its total_count describes. The
// REST list endpoints always send the count, so an absent, null or negative one means the body is
// not the answer it looks like and nothing can be said about what lies beyond the page.
func countCovers(total *int, n int) bool { return total != nil && *total >= 0 && *total <= n }

// ciRunWhole reports whether a check run or workflow run carries what the fold needs: a status,
// and a conclusion once it has completed. The shared fold takes a completed run with no conclusion
// for a settled one, which would build a confirmed green out of a damaged element. The entry stays
// out of the counts (parseGitHubCheckRuns) and the answer is not whole, but a valid red beside it
// is kept.
func ciRunWhole(status, conclusion string) bool {
	return status != "" && (!strings.EqualFold(status, "completed") || conclusion != "")
}
