package workitems

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cifold"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// CI and merge-conflict status for the pull request rows of a GitHub list (#1113).
//
// /search/issues carries neither, and the detail panel's way of reading them (three REST calls
// per PR) cannot run for every row on every unattended refresh: a page is up to 100 rows. One
// GraphQL `nodes(ids:)` call reads both for the whole page instead — measured at a cost of 2
// points and about 3 s for 100 pull requests.
//
// Best effort, like the detail panel's checks: a failed call (a token GraphQL refuses, a
// timeout, the secondary rate limit) leaves the rows as they were — the rail then draws no CI
// and no conflict marker, and the list itself is never lost to this.

const githubGraphQLURL = "https://api.github.com/graphql"

// githubPRStatusQuery asks for counts rather than the check runs themselves, so the answer stays
// the same size whether a commit has two checks or two hundred. `contexts` spans both check runs
// (Actions and other apps) and commit statuses (older CI services). The detail panel folds both and
// also adds what has not reported yet (workitems_detail_ci.go).
const githubPRStatusQuery = `query($ids:[ID!]!){nodes(ids:$ids){... on PullRequest{id mergeable ` +
	`commits(last:1){nodes{commit{oid statusCheckRollup{contexts(first:0){` +
	`checkRunCountsByState{state count} statusContextCountsByState{state count}}}}}}}}}`

// githubEnrichPullRequests fills Checks and Mergeable on the open pull requests among rows.
//
// Closed and merged ones are skipped: GitHub no longer computes their mergeability (measured:
// every one answers UNKNOWN), and a red CI on a PR that is already merged is not something to
// act on.
func githubEnrichPullRequests(token string, rows []workItemOut) {
	byID := map[string][]int{}
	ids := []string{}
	for i, r := range rows {
		if r.Kind != "pr" || r.nodeID == "" || (r.State != "open" && r.State != "in_progress") {
			continue
		}
		if _, seen := byID[r.nodeID]; !seen {
			ids = append(ids, r.nodeID)
		}
		byID[r.nodeID] = append(byID[r.nodeID], i)
	}
	if len(ids) == 0 {
		return
	}
	payload, err := json.Marshal(map[string]any{"query": githubPRStatusQuery, "variables": map[string]any{"ids": ids}})
	if err != nil {
		return
	}
	req, err := http.NewRequest("POST", githubGraphQLURL, bytes.NewReader(payload))
	if err != nil {
		return
	}
	gitx.GithubHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := workItemHTTPClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return
	}
	for id, st := range parseGitHubPRStatuses(body) {
		for _, i := range byID[id] {
			rows[i].Checks = st.checks
			rows[i].Mergeable = st.mergeable
			rows[i].CIHead = st.head
		}
	}
}

type githubPRStatus struct {
	checks    workItemChecksOut
	mergeable string
	// head is the commit the counts were read for: GraphQL's head commit oid, "" when the counts
	// could not be read (the row then carries no head and the stored CI is not claimed for one).
	head string
}

// parseGitHubPRStatuses maps a nodes(ids:) answer by node ID.
//
// GraphQL answers 200 with partial data: a field that failed is null and its error names the path
// to it. One bad node (a deleted PR, a repository the token lost) does not spoil the others, so
// errors are applied per node — a node any error points into is left out entirely (not read),
// because summing the counts that did arrive can turn a PR with a failing check green. A null
// count array without a matching error is treated the same way for the checks.
func parseGitHubPRStatuses(body []byte) map[string]githubPRStatus {
	type counts []struct {
		State string `json:"state"`
		Count int    `json:"count"`
	}
	var gr struct {
		Data struct {
			Nodes []*struct {
				ID        string `json:"id"`
				Mergeable string `json:"mergeable"`
				Commits   struct {
					Nodes []struct {
						Commit struct {
							OID    string `json:"oid"`
							Rollup *struct {
								Contexts struct {
									CheckRuns counts `json:"checkRunCountsByState"`
									Statuses  counts `json:"statusContextCountsByState"`
								} `json:"contexts"`
							} `json:"statusCheckRollup"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"commits"`
			} `json:"nodes"`
		} `json:"data"`
		Errors []struct {
			Path []any `json:"path"`
		} `json:"errors"`
	}
	out := map[string]githubPRStatus{}
	if err := json.Unmarshal(body, &gr); err != nil {
		return out
	}
	broken := map[int]bool{}
	for _, e := range gr.Errors {
		if len(e.Path) >= 2 && e.Path[0] == "nodes" {
			if i, ok := e.Path[1].(float64); ok {
				broken[int(i)] = true
			}
		}
	}
	for i, n := range gr.Data.Nodes {
		if n == nil || n.ID == "" || broken[i] {
			continue
		}
		st := githubPRStatus{mergeable: githubMergeableState(n.Mergeable)}
		// A null rollup is a head commit nothing ran against: no checks, which stays "" rather
		// than green.
		if len(n.Commits.Nodes) > 0 && n.Commits.Nodes[0].Commit.Rollup == nil {
			st.head = n.Commits.Nodes[0].Commit.OID
		}
		if len(n.Commits.Nodes) > 0 && n.Commits.Nodes[0].Commit.Rollup != nil {
			c := n.Commits.Nodes[0].Commit.Rollup.Contexts
			// Both arrays are nullable in the schema. GitHub lists every state, zeros included, so
			// a missing one is a failed read, not "none of that kind".
			if c.CheckRuns == nil || c.Statuses == nil {
				out[n.ID] = st
				continue
			}
			// The same classification the panel and the watch source use (internal/cifold), so
			// the row, the panel and the watch agree on what red and pending mean.
			var counts cifold.Counts
			for _, x := range c.CheckRuns {
				counts.Add(cifold.ClassifyRollupRun(x.State), x.Count)
			}
			for _, x := range c.Statuses {
				counts.Add(cifold.ClassifyRollupStatus(x.State), x.Count)
			}
			st.checks = workItemChecksFrom(counts)
			st.head = n.Commits.Nodes[0].Commit.OID
		}
		out[n.ID] = st
	}
	return out
}

// githubMergeableState maps GraphQL's MergeableState onto the detail panel's vocabulary.
// UNKNOWN is what GitHub answers while it is still computing — usually the first read after a
// push — and must not read as clean.
func githubMergeableState(s string) string {
	switch strings.ToUpper(s) {
	case "MERGEABLE":
		return "clean"
	case "CONFLICTING":
		return "conflict"
	}
	return "unknown"
}
