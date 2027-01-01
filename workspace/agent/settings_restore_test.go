package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/settingsbackup"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

const restoreStored = `{"termSize":12,"agentLaunchDefaults":{"claude":{"model":"a","effort":"high","skipPermissions":false}},"launchHistory":["x"]}`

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

const restoreBoth = `{"prefs":[{"path":["termSize"],"was":12,"now":15},{"path":["agentLaunchDefaults","claude","model"],"was":"a","now":"b"},
{"path":["agentLaunchDefaults","claude","effort"],"was":"high","now":""}],
"instructions":{"text":{"was":"","now":"rule\n"}},"confirmed":["instructions.text"]}`

func TestARestoreCopiesAndWritesBoth(t *testing.T) {
	restoreEnv(t)
	if code := serveSigned(t, "/settings-restore", restoreBoth); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	prefs := uiprefs.Read()
	claude := prefs["agentLaunchDefaults"].(map[string]any)["claude"].(map[string]any)
	if prefs["termSize"] != 15.0 || claude["model"] != "b" || claude["effort"] != "" || claude["skipPermissions"] != false {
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
		{"a model without its effort", `{"prefs":[{"path":["agentLaunchDefaults","claude","model"],"was":"a","now":"b"}]}`, 400, "not_restorable"},
		{"the effort changed since", `{"prefs":[{"path":["agentLaunchDefaults","claude","model"],"was":"a","now":"b"},{"path":["agentLaunchDefaults","claude","effort"],"was":"low","now":""}]}`, 409, "prefs_conflict"},
		{"hidden models", change(`["hiddenModels","claude"]`, `[]`), 400, "not_restorable"},
		{"learned data", change(`["quickReplies"]`, `["a"]`), 400, "not_restorable"},
		{"history", change(`["launchHistory"]`, `[]`), 400, "not_restorable"},
		{"a model list of numbers", change(`["claudeCustomModels"]`, `[1]`), 400, "not_restorable"},
		{"another agent's route", change(`["agentLaunchDefaults","claude","route"]`, `{"route":"openai-api"}`), 400, "not_restorable"},
		{"an effort the model does not take", `{"prefs":[{"path":["agentLaunchDefaults","claude","model"],"was":"a","now":"claude-haiku-4-5"},{"path":["agentLaunchDefaults","claude","effort"],"was":"high","now":"low"}]}`, 400, "not_restorable"},
		{"an effort alone that no model takes", `{"prefs":[{"path":["agentLaunchDefaults","claude","effort"],"was":"high","now":"extreme"}]}`, 400, "not_restorable"},
		{"off the step", change(`["assistantAutoTurnDelay"]`, `16`), 400, "not_restorable"},
		{"a speed that is not offered", change(`["ttsVoicePool"]`, `{"x":{"speed":-1}}`), 400, "not_restorable"},
		{"an unknown image provider", change(`["imageProviderOrder"]`, `["nobody"]`), 400, "not_restorable"},
		{"a route that needs a connection", change(`["agentLaunchDefaults","claude","route"]`, `{"route":"bedrock"}`), 400, "needs an AWS profile"},
		{"a route that needs a connection, with blanks", change(`["agentLaunchDefaults","claude","route"]`, `{"route":" bedrock "}`), 400, "needs an AWS profile"},
		{"an unknown route", change(`["agentLaunchDefaults","claude","route"]`, `{"route":"nowhere"}`), 400, "not_restorable"},
		{"a fraction", change(`["assistantAutoTurnLimit"]`, `2.5`), 400, "not_restorable"},
		{"a target nothing is delivered to", `{"instructions":{"targets":{"nobody":{"was":true,"now":false}}},"confirmed":["instructions.targets"]}`, 400, "not_restorable"},
		{"a marker in the text", `{"instructions":{"text":{"was":"","now":"a\n<!-- /agent-fleet:user -->\n"}},"confirmed":["instructions.text"]}`, 400, "not_restorable"},
		{"instructions that are already the file's", `{"prefs":[{"path":["termSize"],"was":12,"now":15}],"instructions":{"text":{"was":"before","now":""}},"confirmed":["instructions.text"]}`, 409, "instructions_conflict"},
		{"a removal", `{"prefs":[{"path":["termSize"],"was":12}]}`, 400, "not_restorable"},
		{"more in a route", change(`["agentLaunchDefaults","claude","route"]`, `{"route":"x","skipPermissions":true}`), 400, "not_restorable"},
		{"a member-only item unconfirmed", change(`["agentEnabled","claude"]`, `false`), 400, "needs_confirmation"},
		{"instructions unconfirmed", `{"instructions":{"text":{"was":"","now":"rule"}}}`, 400, "needs_confirmation"},
		{"one preference changed since", `{"prefs":[{"path":["termSize"],"was":12,"now":15},{"path":["agentLaunchDefaults","claude","model"],"was":"z","now":"b"},{"path":["agentLaunchDefaults","claude","effort"],"was":"high","now":""}],"instructions":{"text":{"was":"","now":"rule"}},"confirmed":["instructions.text"]}`, 409, "prefs_conflict"},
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
	if !strings.Contains(body, `"made":"settings-`) || uiprefs.Read()["termSize"] != 12.0 {
		t.Fatalf("%s", body)
	}
	if got := backups(t); len(got) != 1 || got[0].Prefs["termSize"] != 12.0 || *got[0].Instructions.Text != "" {
		t.Fatalf("copies: %+v", got)
	}
	// The same request no longer matches; what the screen reads anew does.
	if code, body := postSigned(t, "/settings-restore", restoreBoth); code != http.StatusConflict {
		t.Fatalf("%d %s", code, body)
	}
	rest := restoreBoth[:strings.Index(restoreBoth, `,
"instructions"`)] + "}"
	code, body = postSigned(t, "/settings-restore", rest)
	if code != http.StatusOK || !strings.Contains(body, `"restored":["preferences"]`) || uiprefs.Read()["termSize"] != 15.0 {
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

// A value the secret scan keeps out of the copy is not replaced: nothing else would hold it.
func TestARestoreDoesNotReplaceWhatTheCopyLeavesOut(t *testing.T) {
	instrEnv(t)
	secret := "ghp_" + strings.Repeat("a1B2c3D4", 5)
	writeUIPrefsFile(t, `{"ttsUserDict":"`+secret+`"}`)
	code, body := postSigned(t, "/settings-restore", `{"prefs":[{"path":["ttsUserDict"],"was":"`+secret+`","now":"x"}]}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "not_preserved") || uiprefs.Read()["ttsUserDict"] != secret {
		t.Fatalf("%d %s", code, body)
	}
}

// opencode's one preference is two member-only items: on or off, and used with what.
func TestARestoreOfTheOpencodeChoice(t *testing.T) {
	const on, use = `"credentials.opencode.enabled"`, `"credentials.opencode.usage"`
	for _, tc := range []struct {
		name, was, now, ids string
		code                int
	}{
		{"turned off", "go", "off", on, http.StatusOK},
		{"turned off unconfirmed", "go", "off", use, http.StatusBadRequest},
		{"turned on", "off", "go", on + "," + use, http.StatusOK},
		{"turned on with the usage only", "off", "go", use, http.StatusBadRequest},
		{"another use", "go", "zen", use, http.StatusOK},
		{"another use unconfirmed", "go", "zen", on, http.StatusBadRequest},
		{"an old spelling turned to another use", "hide-zen", "zen", use, http.StatusOK},
		{"an unknown value reads as off", "someday", "go", use, http.StatusBadRequest},
		{"an unknown value turned on", "someday", "go", on + "," + use, http.StatusOK},
		{"no such use", "go", "all", on + "," + use, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instrEnv(t)
			writeUIPrefsFile(t, `{"opencodeCatalog":"`+tc.was+`"}`)
			code, body := postSigned(t, "/settings-restore",
				`{"prefs":[{"path":["opencodeCatalog"],"was":"`+tc.was+`","now":"`+tc.now+`"}],"confirmed":[`+tc.ids+`]}`)
			if code != tc.code {
				t.Fatalf("%d %s", code, body)
			}
		})
	}
}

// The values the screens offer are restored.
func TestARestoreTakesWhatTheScreensOffer(t *testing.T) {
	instrEnv(t)
	writeUIPrefsFile(t, `{}`)
	code, body := postSigned(t, "/settings-restore", `{"prefs":[
{"path":["agentLaunchDefaults","claude","route"],"now":{"route":" anthropic-subscription "}},
{"path":["agentLaunchDefaults","claude","effort"],"now":"high"},
{"path":["assistantAutoTurnDelay"],"now":45},
{"path":["ttsBackgroundVolume"],"now":0.3},
{"path":["ttsVoicePool"],"now":{"x":{"use":true,"speed":1.25}}},
{"path":["imageProviderOrder"],"now":["codex","agy"]}
],"confirmed":[]}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	row := uiprefs.Read()["agentLaunchDefaults"].(map[string]any)["claude"].(map[string]any)
	if row["route"].(map[string]any)["route"] != "anthropic-subscription" || row["effort"] != "high" {
		t.Fatalf("%v", row)
	}
}

// A pair that no longer fits, left by an older model, does not hold back the rest of that agent's
// defaults.
func TestARestoreOfARouteLeavesTheEffortAlone(t *testing.T) {
	instrEnv(t)
	writeUIPrefsFile(t, `{"agentLaunchDefaults":{"claude":{"model":"claude-haiku-4-5","effort":"high"}}}`)
	code, body := postSigned(t, "/settings-restore",
		`{"prefs":[{"path":["agentLaunchDefaults","claude","route"],"now":{"route":"anthropic-subscription"}}]}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
}

// A comparison or a download made from a broken file must not read it as no preferences.
func TestAStrictReadSaysThePreferencesCannotBeRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(uiprefs.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uiprefs.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{"": http.StatusOK, "?strict=1": http.StatusInternalServerError} {
		w := httptest.NewRecorder()
		handleGetUIPrefs(w, httptest.NewRequest("GET", "/env/ui-prefs"+query, nil))
		if w.Code != want {
			t.Fatalf("%q: %d %s", query, w.Code, w.Body.String())
		}
	}
}
