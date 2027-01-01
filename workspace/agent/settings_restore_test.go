package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/settingsbackup"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

const restoreStored = `{"termSize":12,"agentLaunchDefaults":{"claude":{"model":"a","skipPermissions":false}},"launchHistory":["x"]}`

func restoreEnv(t *testing.T) {
	t.Helper()
	instrEnv(t)
	writeUIPrefsFile(t, restoreStored)
}

// untouched fails when a refused restore wrote or copied anything.
func untouched(t *testing.T) {
	t.Helper()
	b, err := os.ReadFile(uiprefs.Path())
	if err != nil || string(b) != restoreStored {
		t.Fatalf("preferences written: %s (%v)", b, err)
	}
	if in, err := userinstr.Read(); err != nil || in.Text != "" {
		t.Fatalf("instructions written: %q (%v)", in.Text, err)
	}
	if got := backups(t); len(got) != 0 {
		t.Fatalf("copies: %+v", got)
	}
}

const restoreBoth = `{"prefs":[{"path":["termSize"],"was":12,"now":15},{"path":["agentLaunchDefaults","claude","model"],"was":"a","now":"b"}],
"instructions":{"text":{"was":"","now":"rule\n"}},"confirmed":["instructions.text"]}`

func TestARestoreCopiesAndWritesBoth(t *testing.T) {
	restoreEnv(t)
	if code := serveSigned(t, "/settings-restore", restoreBoth); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	prefs := uiprefs.Read()
	claude := prefs["agentLaunchDefaults"].(map[string]any)["claude"].(map[string]any)
	if prefs["termSize"] != 15.0 || claude["model"] != "b" || claude["skipPermissions"] != false {
		t.Fatalf("preferences: %v", prefs)
	}
	if in, err := userinstr.Read(); err != nil || in.Text != "rule\n" {
		t.Fatalf("instructions: %q (%v)", in.Text, err)
	}
	// One copy, of the state before, and no second one for being the first change in an hour.
	got := backups(t)
	if len(got) != 1 || got[0].Reason != settingsbackup.ReasonRestore || got[0].Prefs["termSize"] != 12.0 || *got[0].Instructions.Text != "" {
		t.Fatalf("copies: %+v", got)
	}
	// The restore is a change: a save right after it copies nothing.
	if code := serveSigned(t, "/env/ui-prefs/edit", `{"changes":[{"path":["termSize"],"was":15,"now":16}]}`); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if got := backups(t); len(got) != 1 {
		t.Fatalf("copies: %+v", got)
	}
}

func TestARestoreWritesNothingItRefuses(t *testing.T) {
	change := func(path, now string) string {
		return `{"prefs":[{"path":["termSize"],"was":12,"now":15},{"path":` + path + `,"now":` + now + `}]}`
	}
	// The same, confirming every item the change could be.
	confirmed := func(path, now, ids string) string {
		return strings.TrimSuffix(change(path, now), "}") + `,"confirmed":[` + ids + `]}`
	}
	for _, tc := range []struct {
		name, body string
		code       int
		want       string
	}{
		{"permission prompts", confirmed(`["agentLaunchDefaults","codex","skipPermissions"]`, `true`, `"agents.codex.permission-prompts"`), 400, "not_restorable"},
		{"the assistant's approvals", confirmed(`["assistantAutoPilot"]`, `true`, `"assistant.auto-pilot"`), 400, "not_restorable"},
		{"a whole row, permissions inside", change(`["agentLaunchDefaults","codex"]`, `{"skipPermissions":true}`), 400, "not_restorable"},
		{"a whole key", change(`["agentLaunchDefaults"]`, `{}`), 400, "not_restorable"},
		{"a key that is not listed", change(`["somethingElse"]`, `1`), 400, "not_restorable"},
		{"below a listed key", change(`["termSize","x"]`, `1`), 400, "not_restorable"},
		{"a value of another kind", change(`["wordWrap"]`, `"yes"`), 400, "not_restorable"},
		{"a value out of range", change(`["assistantAutoTurnLimit"]`, `9000`), 400, "not_restorable"},
		{"a removal", `{"prefs":[{"path":["termSize"],"was":12}]}`, 400, "not_restorable"},
		{"more in a route", change(`["agentLaunchDefaults","claude","route"]`, `{"route":"x","skipPermissions":true}`), 400, "not_restorable"},
		{"a member-only item unconfirmed", change(`["agentEnabled","claude"]`, `false`), 400, "needs_confirmation"},
		{"instructions unconfirmed", `{"instructions":{"text":{"was":"","now":"rule"}}}`, 400, "needs_confirmation"},
		{"one preference changed since", `{"prefs":[{"path":["termSize"],"was":12,"now":15},{"path":["agentLaunchDefaults","claude","model"],"was":"z","now":"b"}],"instructions":{"text":{"was":"","now":"rule"}},"confirmed":["instructions.text"]}`, 409, "prefs_conflict"},
		{"the instructions changed since", `{"prefs":[{"path":["termSize"],"was":12,"now":15}],"instructions":{"text":{"was":"other","now":"rule"}},"confirmed":["instructions.text"]}`, 409, "instructions_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restoreEnv(t)
			code, body := postSigned(t, "/settings-restore", tc.body)
			if code != tc.code || !strings.Contains(body, tc.want) {
				t.Fatalf("%d %s", code, body)
			}
			untouched(t)
		})
	}
}

func TestARestoreWithNoCopyWritesNothing(t *testing.T) {
	restoreEnv(t)
	// A file where the folder belongs: no copy can be made.
	if err := os.WriteFile(settingsbackup.Dir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, body := postSigned(t, "/settings-restore", restoreBoth)
	if code != http.StatusInternalServerError || !strings.Contains(body, "backup_failed") {
		t.Fatalf("%d %s", code, body)
	}
	if err := os.Remove(settingsbackup.Dir()); err != nil {
		t.Fatal(err)
	}
	untouched(t)
}

// The disk fails between the two writes: the answer says what stands, and the same request finishes.
func TestARestoreHalfDoneSaysSoAndCanBeFinished(t *testing.T) {
	restoreEnv(t)
	t.Cleanup(func() { storeRestored = storePrefs })
	storeRestored = func(map[string]any, map[string]any, []byte) error { return errors.New("disk full") }
	code, body := postSigned(t, "/settings-restore", restoreBoth)
	if code != http.StatusInternalServerError || !strings.Contains(body, "restore_incomplete") ||
		!strings.Contains(body, `"restored":["instructions"]`) || !strings.Contains(body, `"not_restored":["preferences"]`) {
		t.Fatalf("%d %s", code, body)
	}
	if in, err := userinstr.Read(); err != nil || in.Text != "rule\n" {
		t.Fatalf("instructions: %q (%v)", in.Text, err)
	}
	storeRestored = storePrefs
	code, body = postSigned(t, "/settings-restore", restoreBoth)
	if code != http.StatusOK || !strings.Contains(body, `"restored":["instructions","preferences"]`) || uiprefs.Read()["termSize"] != 15.0 {
		t.Fatalf("%d %s", code, body)
	}
}

func TestTheRestoreRouteRefusesAnUnsignedRequest(t *testing.T) {
	restoreEnv(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/settings-restore", strings.NewReader(restoreBoth))
	buildMux().ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatalf("status %d", w.Code)
	}
	untouched(t)
}
