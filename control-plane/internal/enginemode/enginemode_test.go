package enginemode

import "testing"

func TestTTSEngineMode(t *testing.T) {
	cases := []struct {
		stored  string
		managed bool
		want    string
	}{
		{"off", true, Off},
		{"on", true, On},
		{"ondemand", true, OnDemand},
		{"", true, OnDemand},  // a managed engine defaults to on-demand
		{"", false, On},       // an engine somebody else runs is simply on
		{"garbage", true, On}, // a typo must not silence speech
		// On-demand is a promise to stop the box when nobody wants it, and an engine somebody
		// else runs has no box here to stop (ADR 0076 decision 5). The value is reachable on
		// such a row from a stack default and from any client written before that distinction.
		{"ondemand", false, On},
	}
	for _, c := range cases {
		if got := Read(c.stored, c.managed); got != c.want {
			t.Errorf("Read(%q, managed=%v) = %q, want %q", c.stored, c.managed, got, c.want)
		}
	}
}
