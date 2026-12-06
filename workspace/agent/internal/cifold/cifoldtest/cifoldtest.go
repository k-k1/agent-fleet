// Package cifoldtest holds the shared CI fixtures that the panel, the watch source and the rail
// each run through their own code path, so a table in one place decides what "the same CI"
// counts to. Test support only: nothing outside *_test.go files imports it.
package cifoldtest

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed cases.json
var casesJSON []byte

// Run is one REST check run of a fixture.
type Run struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// Status is one REST commit status of a fixture.
type Status struct {
	Context string `json:"context"`
	State   string `json:"state"`
}

// Case is one logical CI: the REST items every path reads and the counts they must all report.
type Case struct {
	Name      string   `json:"name"`
	CheckRuns []Run    `json:"check_runs"`
	Statuses  []Status `json:"statuses"`
	Want      struct {
		Total, Pending, Failed int
		State                  string // the settled state, in the panel's vocabulary
	} `json:"want"`
}

// Cases decodes the shared fixtures; it panics on a malformed file, which is a build-time bug.
func Cases() []Case {
	var cs []Case
	if err := json.Unmarshal(casesJSON, &cs); err != nil {
		panic(err)
	}
	return cs
}

// CheckRunsBody is the case as GET /commits/{sha}/check-runs answers it.
func (c Case) CheckRunsBody() []byte {
	b, _ := json.Marshal(map[string]any{"total_count": len(c.CheckRuns), "check_runs": c.CheckRuns})
	return b
}

// StatusBody is the case as GET /commits/{sha}/status answers it.
func (c Case) StatusBody() []byte {
	b, _ := json.Marshal(map[string]any{"total_count": len(c.Statuses), "statuses": c.Statuses})
	return b
}

// RollupBody is the same logical data as the rail's GraphQL answer for node id: the run counts
// keyed by CheckRunState (a finished run by its conclusion, an unfinished one by its status) and
// the status counts keyed by StatusState, each state upper-cased the way GraphQL spells them.
func (c Case) RollupBody(id string) []byte {
	type count struct {
		State string `json:"state"`
		Count int    `json:"count"`
	}
	tally := func(keys []string) []count {
		order, n := []string{}, map[string]int{}
		for _, k := range keys {
			if n[k] == 0 {
				order = append(order, k)
			}
			n[k]++
		}
		out := []count{}
		for _, k := range order {
			out = append(out, count{k, n[k]})
		}
		return out
	}
	var runs, sts []string
	for _, r := range c.CheckRuns {
		if strings.EqualFold(r.Status, "completed") {
			runs = append(runs, strings.ToUpper(r.Conclusion))
		} else {
			runs = append(runs, strings.ToUpper(r.Status))
		}
	}
	for _, s := range c.Statuses {
		sts = append(sts, strings.ToUpper(s.State))
	}
	rollup := any(nil)
	if len(runs)+len(sts) > 0 {
		rollup = map[string]any{"contexts": map[string]any{
			"checkRunCountsByState":      tally(runs),
			"statusContextCountsByState": tally(sts),
		}}
	}
	b, err := json.Marshal(map[string]any{"data": map[string]any{"nodes": []any{map[string]any{
		"id": id, "mergeable": "MERGEABLE",
		"commits": map[string]any{"nodes": []any{map[string]any{
			"commit": map[string]any{"statusCheckRollup": rollup}}}},
	}}}})
	if err != nil {
		panic(fmt.Sprint(err))
	}
	return b
}
