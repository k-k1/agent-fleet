package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

func editNotes(t *testing.T, body string, want int) string {
	t.Helper()
	w := doJSON(t, "POST", "/user-notes/edit", body)
	if w.Code != want {
		t.Fatalf("%s: status %d, want %d: %s", body, w.Code, want, w.Body.String())
	}
	return w.Body.String()
}

func TestEditKeepsWhatAnotherTabChangedElsewhere(t *testing.T) {
	instrEnv(t)
	editNotes(t, `{"text":{"was":"","now":"from tab A\n"}}`, http.StatusOK)
	// Tab B read before tab A saved and changes only a switch.
	got := editNotes(t, `{"targets":{"codex":{"was":true,"now":false}}}`, http.StatusOK)
	if !strings.Contains(got, "from tab A") {
		t.Fatalf("the answer should carry the other tab's text: %s", got)
	}
	st := userinstr.Load()
	if st.Text != "from tab A\n" || st.TargetOn("codex") {
		t.Fatalf("both changes must survive: %+v", st)
	}
}

func TestEditWritesNothingWhenOneValueDiffers(t *testing.T) {
	instrEnv(t)
	editNotes(t, `{"text":{"was":"","now":"current\n"}}`, http.StatusOK)
	got := editNotes(t, `{"text":{"was":"stale\n","now":"mine\n"},"enabled":{"was":true,"now":false},`+
		`"targets":{"codex":{"was":true,"now":false}}}`, http.StatusConflict)
	if !strings.Contains(got, "instructions_conflict") {
		t.Fatalf("want instructions_conflict: %s", got)
	}
	st := userinstr.Load()
	if st.Text != "current\n" || !st.Enabled() || !st.TargetOn("codex") {
		t.Fatalf("a conflict must write nothing: %+v", st)
	}
}

// A file a session writes between the member's read and their save is a value they did not see.
func TestEditRefusesToOverwriteAFileWrittenSinceTheRead(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("written by someone else\n"); err != nil {
		t.Fatal(err)
	}
	editNotes(t, `{"text":{"was":"","now":"mine\n"}}`, http.StatusConflict)
	if got := userinstr.Load().Text; got != "written by someone else\n" {
		t.Fatalf("text = %q", got)
	}
}

func TestEditSentAgainIsNotAConflict(t *testing.T) {
	instrEnv(t)
	body := `{"text":{"was":"","now":"once\r\n"},"enabled":{"was":true,"now":false},"targets":{"codex":{"was":true,"now":false}}}`
	editNotes(t, body, http.StatusOK)
	editNotes(t, body, http.StatusOK)
	if st := userinstr.Load(); st.Text != "once\n" || st.Enabled() || st.TargetOn("codex") {
		t.Fatalf("state after a retry: %+v", st)
	}
}

func TestEditNeedsBothValues(t *testing.T) {
	instrEnv(t)
	for _, body := range []string{
		`{}`, `{"text":{"now":"x"}}`, `{"enabled":{"was":true}}`, `{"targets":{"codex":{"now":false}}}`,
		`{"targets":{"":{"was":true,"now":false}}}`,
	} {
		editNotes(t, body, http.StatusBadRequest)
	}
}

// The save of an older page compares nothing, so it is refused and writes nothing.
func TestPutIsRefusedAndAsksForAReload(t *testing.T) {
	instrEnv(t)
	editNotes(t, `{"text":{"was":"","now":"newer\n"}}`, http.StatusOK)
	w := doJSON(t, "PUT", "/user-notes", `{"text":"older","enabled":false}`)
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "reload_required") {
		t.Fatalf("want 410 reload_required, got %d %s", w.Code, w.Body.String())
	}
	if st := userinstr.Load(); st.Text != "newer\n" || !st.Enabled() {
		t.Fatalf("the refused save wrote: %+v", st)
	}
}

// The edit route is the member's: a session holds AGENT_TOKEN but not the Control Plane's mark.
func TestEditRouteRefusesAnUnsignedRequest(t *testing.T) {
	instrEnv(t)
	// A workspace with keys: without them the route answers 503, as on a machine with none set.
	memberorigintest.Install(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/user-notes/edit", strings.NewReader(`{"text":{"was":"","now":"from a session"}}`))
	r.Header.Set("Content-Type", "application/json")
	buildMux().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if userinstr.Load().Text != "" {
		t.Fatal("an unsigned edit wrote")
	}
}

// A startup finishes a save that stopped after its commit, and delivers it.
func TestReconcileFinishesAnInterruptedSave(t *testing.T) {
	instrEnv(t)
	interruptSave(t, "KEPTSTATE\n")
	reconcileAgentInstructions()
	if !strings.Contains(read(t, codex.AgentsPath()), "KEPTSTATE") {
		t.Fatal("the committed save was not delivered")
	}
	if got := read(t, userinstr.NotesPath()); got != "KEPTSTATE\n" {
		t.Fatalf("user-notes.md = %q", got)
	}
	// The switch is the file the interrupted save never reached.
	if !fileExists(filepath.Join(paths.AgentConfigDir(), "user-notes.json")) {
		t.Fatal("user-notes.json was not written")
	}
	if fileExists(filepath.Join(paths.AgentConfigDir(), "user-notes.pending.json")) {
		t.Fatal("the finished save is still pending")
	}
}

// interruptSave leaves a committed save that has not reached the two files, as a crash would.
func interruptSave(t *testing.T, text string) {
	t.Helper()
	// A directory where user-notes.json goes makes the copy into the files fail after the commit.
	blocker := filepath.Join(paths.AgentConfigDir(), "user-notes.json.af-tmp")
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	was := ""
	if err := userinstr.Edit(userinstr.Changes{
		Text:    &userinstr.TextChange{Was: &was, Now: &text},
		Enabled: &userinstr.SwitchChange{Was: boolp(true), Now: boolp(true)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
}

func boolp(b bool) *bool { return &b }

// The Control Plane's mark is what the real route takes: the member's edit goes through it.
func TestEditRouteTakesASignedRequest(t *testing.T) {
	instrEnv(t)
	signer := memberorigintest.Install(t)
	body := `{"text":{"was":"","now":"from the member"}}`
	r := httptest.NewRequest("POST", "/user-notes/edit", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	signer.Sign(r, []byte(body))
	w := httptest.NewRecorder()
	buildMux().ServeHTTP(w, r)
	if w.Code != http.StatusOK || userinstr.Load().Text != "from the member\n" {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

// Switches that cannot be understood are not "all on": nothing is saved over them or delivered.
func TestUnreadableSwitchesRefuseTheSaveAndTheDelivery(t *testing.T) {
	instrEnv(t)
	editNotes(t, `{"text":{"was":"","now":"KEEPME\n"},"targets":{"claude":{"was":true,"now":false}}}`, http.StatusOK)
	prefs := filepath.Join(paths.AgentConfigDir(), "user-notes.json")
	if err := os.WriteFile(prefs, []byte(`{"targets":{"claude":fal`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := read(t, codex.AgentsPath())
	got := editNotes(t, `{"targets":{"codex":{"was":true,"now":false}}}`, http.StatusInternalServerError)
	if !strings.Contains(got, "instructions_unreadable") {
		t.Fatalf("want instructions_unreadable: %s", got)
	}
	if read(t, prefs) != `{"targets":{"claude":fal` {
		t.Fatal("the broken file was written over")
	}
	reconcileAgentInstructions()
	if read(t, codex.AgentsPath()) != before || strings.Contains(read(t, claude.UserInstructionsPath()), "KEEPME") {
		t.Fatal("delivery changed a CLI's file from an unknown state")
	}
	w := doJSON(t, "GET", "/user-notes", "")
	if !strings.Contains(w.Body.String(), "read_failed") {
		t.Fatalf("the screen should say so: %s", w.Body.String())
	}
	if !instrState().Unreadable {
		t.Fatal("the state does not say it could not be read")
	}
}
