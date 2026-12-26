package main

import (
	"encoding/json"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
)

// The Agent states "no space" as "space":"" and omits the field when it did not judge the row.
// The relay has to keep the two apart: the Console trusts a stored space place over a missing
// `space` but not over an empty one.
func TestSessionWireKeepsEmptySpaceApartFromAbsent(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		present  bool
		want     string
	}{
		{"stated none", `{"name":"a","space":""}`, true, ""},
		{"stated space", `{"name":"a","space":"notes"}`, true, "notes"},
		{"not judged", `{"name":"a"}`, false, ""},
		{"null", `{"name":"a","space":null}`, false, ""},
	} {
		var w agentsession.Session
		if err := json.Unmarshal([]byte(tc.in), &w); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		out, err := json.Marshal(w)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var back map[string]any
		if err := json.Unmarshal(out, &back); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		v, ok := back["space"]
		if ok != tc.present || (ok && v != tc.want) {
			t.Errorf("%s: relayed space = %v (present %v), want %q (present %v)", tc.name, v, ok, tc.want, tc.present)
		}
	}
}

// The Agent's statement that a row's space was judged on its process's own root has to survive the
// relay, or the Console keeps a running row in the space its stored place names.
func TestSessionWireRelaysSpaceFromRoot(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		present  bool
	}{
		{"stated", `{"name":"a","space":"notes","spaceFromRoot":true}`, true},
		{"stated with no space", `{"name":"a","space":"","spaceFromRoot":true}`, true},
		{"absent", `{"name":"a","space":"notes"}`, false},
	} {
		var w agentsession.Session
		if err := json.Unmarshal([]byte(tc.in), &w); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		out, err := json.Marshal(w)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var back map[string]any
		if err := json.Unmarshal(out, &back); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		v, ok := back["spaceFromRoot"]
		if ok != tc.present || (ok && v != true) {
			t.Errorf("%s: relayed spaceFromRoot = %v (present %v), want present %v", tc.name, v, ok, tc.present)
		}
	}
}
