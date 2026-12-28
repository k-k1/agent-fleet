package main

import (
	"net/http"
	"strings"
	"testing"
)

// The spellings a caller actually gets wrong (#2297). The Agent registers a kind under one
// spelling and used to fold anything else to claude.
var unregisteredCreateKinds = []string{"Codex", " codex", "kiro-cli", "llamacpp"}

// POST /api/sessions (the Console's launch) refuses an unregistered kind before the Agent is
// asked — and before a cold Workspace would be started for it — and names the accepted kinds.
// A registered kind and the empty kind (claude) are forwarded untouched.
func TestSessionCreateRefusesUnregisteredKind(t *testing.T) {
	f := newHandoffLife(t)
	rc := f.recipientWorkspace()
	for _, kind := range unregisteredCreateKinds {
		rec := rc.create(t, map[string]any{"kind": kind, "dir": "/repos/app"})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"bad_kind"`) ||
			!strings.Contains(rec.Body.String(), "accepted kinds") {
			t.Errorf("kind %q: %d %s, want 400 bad_kind naming the accepted kinds", kind, rec.Code, rec.Body.String())
		}
	}
	if len(rc.bodies) != 0 {
		t.Fatalf("a refused kind reached the Agent: %v", rc.bodies)
	}
	for _, kind := range []string{"codex", "claude", ""} {
		rec := rc.create(t, map[string]any{"kind": kind, "dir": "/repos/app"})
		if rec.Code != http.StatusCreated {
			t.Errorf("kind %q: %d %s, want the create forwarded", kind, rec.Code, rec.Body.String())
		}
	}
	if len(rc.bodies) != 3 {
		t.Errorf("Agent saw %d creates, want 3", len(rc.bodies))
	}
}
