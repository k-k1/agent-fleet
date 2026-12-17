package memomodel

import (
	"errors"
	"slices"
	"testing"
)

func TestPath(t *testing.T) {
	for _, tc := range []struct {
		run  Run
		want string
	}{
		{Run{Kind: "codex", Model: "opus"}, "/agents/codex/models/check?model=opus"},
		{Run{Kind: "opencode", Model: "a/b c&d", Route: "bedrock"}, "/agents/opencode/models/check?model=a%2Fb+c%26d&route=bedrock"},
	} {
		if got := tc.run.Path(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.run, got, tc.want)
		}
	}
}

func TestRefusal(t *testing.T) {
	for body, want := range map[string]string{
		`{"refused":true,"code":"bad_model","message":"no such model"}`: "no such model",
		`{"refused":true,"code":"bad_model"}`:                           "bad_model",
		`{"refused":false,"message":"x"}`:                               "",
		`{"models":[]}`:                                                 "",
		`<html>`:                                                        "",
		``:                                                              "",
	} {
		if got := Refusal(body); got != want {
			t.Errorf("%q: %q, want %q", body, got, want)
		}
	}
}

func TestCheckAsksOutsideTheTransaction(t *testing.T) {
	inTx := false
	var asked []Run
	ask := func(r Run) string {
		if inTx {
			t.Error("asked while the transaction was open")
		}
		asked = append(asked, r)
		if r.Model == "bad" {
			return "why"
		}
		return ""
	}
	// do runs one write whose n-th attempt reads runs[n] (the last one from then on).
	do := func(c *Check, runs ...Run) (reason string, attempts int, err error) {
		err = c.Do(func() error {
			inTx = true
			defer func() { inTx = false }()
			r := runs[min(attempts, len(runs)-1)]
			attempts++
			var err error
			reason, err = c.Refusal(r)
			return err
		})
		return reason, attempts, err
	}
	a, b, bad := Run{"codex", "a", ""}, Run{"codex", "b", ""}, Run{"codex", "bad", ""}
	for _, tc := range []struct {
		name     string
		ask      Ask
		runs     []Run
		reason   string
		attempts int
		asked    []Run
	}{
		{"fits", ask, []Run{a}, "", 2, []Run{a}},
		{"refused", ask, []Run{bad}, "why", 2, []Run{bad}},
		{"no model is never asked about", ask, []Run{{Kind: "codex"}}, "", 1, nil},
		{"nobody to ask", nil, []Run{bad}, "", 1, nil},
		{"the settings changed between the attempts", ask, []Run{a, bad}, "why", 3, []Run{a, bad}},
		{"settings that keep changing pass", ask, []Run{a, b, bad}, "", 3, []Run{a, b}},
	} {
		asked = nil
		reason, attempts, err := do(New(tc.ask), tc.runs...)
		if err != nil || reason != tc.reason || attempts != tc.attempts || !slices.Equal(asked, tc.asked) {
			t.Errorf("%s: reason %q after %d attempts, asked %v, err %v", tc.name, reason, attempts, asked, err)
		}
	}
	// The transaction's own error ends it.
	own := errors.New("own")
	if err := New(ask).Do(func() error { return own }); err != own {
		t.Errorf("got %v", err)
	}
}
