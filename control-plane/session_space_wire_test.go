package main

import (
	"encoding/json"
	"testing"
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
		var w sessionWire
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
