package sessionx

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// stubPane supplies a captured pane without running tmux.
func stubPane(t *testing.T, pane string) {
	t.Helper()
	prev := capturePermissionPane
	capturePermissionPane = func(string) string { return pane }
	t.Cleanup(func() { capturePermissionPane = prev })
}

// composerPane is claude's input box as the recorded footers draw it.
const composerPane = "────────────────────\n❯ \n────────────────────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"

func permFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "agents", "claude", "testdata", "permmenu", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPermissionRespondGuards pins the preconditions that fail before any key is sent.
func TestPermissionRespondGuards(t *testing.T) {
	withTempHome(t)
	do := func(name, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/permission-respond", strings.NewReader(body))
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleSessionPermissionRespond(rec, req)
		return rec
	}
	if rec := do("slot71", `{"choice":"allow","expect":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session: %d %s", rec.Code, rec.Body.String())
	}
	session.WriteMeta(session.Meta{Name: "slot72", Dir: t.TempDir(), Kind: session.KindCodex})
	if rec := do("slot72", `{"choice":"allow","expect":"x"}`); rec.Code != http.StatusConflict {
		t.Fatalf("a kind without a pending permission payload: %d %s", rec.Code, rec.Body.String())
	}
	meta73 := session.Meta{Name: "slot73", Dir: t.TempDir(), Kind: session.KindClaude}
	session.WriteMeta(meta73)
	if rec := do("slot73", `{"choice":"maybe","expect":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad choice: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("slot73", `{"choice":"allow"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_expect") {
		t.Fatalf("missing expect: %d %s", rec.Code, rec.Body.String())
	}
	// The permission state alone, without the hook's payload, is not a dialog to answer.
	status.Persist(session.UUID(meta73.Dir, "slot73"), "permission")
	if rec := do("slot73", `{"choice":"allow","expect":"x"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_permission") {
		t.Fatalf("no pending permission: %d %s", rec.Code, rec.Body.String())
	}
	// A plan approval raises "permission" too, but its dialog is not a tool-permission menu:
	// a digit there would answer the plan.
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: "slot74", Dir: dir, Kind: session.KindClaude})
	sid := session.UUID(dir, "slot74")
	status.Persist(sid, "permission")
	status.WritePendingPermission(sid, "ExitPlanMode")
	status.WritePendingPlan(sid, "# plan")
	if rec := do("slot74", `{"choice":"deny","expect":"x"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no_permission") {
		t.Fatalf("plan under permission: %d %s", rec.Code, rec.Body.String())
	}
}

func permissionSession(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	sid := session.UUID(dir, name)
	status.Persist(sid, "permission")
	status.WritePendingPermissionCommand(sid, "Bash · echo live-check-3357", "echo live-check-3357")
	return sid
}

func postPermission(name, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/permission-respond", strings.NewReader(body))
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	HandleSessionPermissionRespond(rec, req)
	return rec
}

func TestPermissionRequestReplacementAtDelivery(t *testing.T) {
	for _, route := range []string{"console", "bridge"} {
		for _, next := range []string{"replacement dialog", "composer"} {
			t.Run(route+"/"+next, func(t *testing.T) {
				log := fakeTmux(t)
				withTempHome(t)
				const name = "perm-boundary"
				sid := permissionSession(t, name)
				expect := permissionToken(sid)
				pane := permFixture(t, "bash_ask_rule_af_label.txt")
				stubPane(t, pane)
				// The capture and hook record still describe the displayed request.
				// The consumer changes just before it would receive a raw key.
				t.Setenv("PERM_NEXT_SCREEN", next)
				tmux := `#!/bin/sh
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%7\n' ;;
  send-keys) printf '%s received %s\n' "$PERM_NEXT_SCREEN" "$*" >> "$TMUX_TEST_LOG" ;;
esac
`
				if err := os.WriteFile(filepath.Join(filepath.Dir(log), "tmux"), []byte(tmux), 0o755); err != nil {
					t.Fatal(err)
				}

				if route == "console" {
					rec := postPermission(name, `{"choice":"allow","expect":"`+expect+`"}`)
					if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "permission_terminal_required") {
						t.Errorf("Console answer: %d %s", rec.Code, rec.Body.String())
					}
				} else {
					pi, ok := bridge.ParseCustomID("af|p|deny|" + name + "|" + expect)
					if !ok {
						t.Fatal("legacy bridge button did not parse")
					}
					out, err := answerInteraction(pi)
					if err != nil || !strings.Contains(out, "ターミナル") && !strings.Contains(out, "terminal") {
						t.Errorf("bridge answer: %q %v", out, err)
					}
				}
				if b, err := os.ReadFile(log); err == nil || !os.IsNotExist(err) {
					t.Fatalf("unbound input reached the terminal: %q (read error %v)", b, err)
				}
				st, _ := status.Read(sid)
				if st.State != "permission" || permissionToken(sid) != expect {
					t.Fatalf("answer changed the pending state: %q, %q", st.State, permissionToken(sid))
				}
			})
		}
	}
}

func TestLegacyPermissionResponseIdentity(t *testing.T) {
	withTempHome(t)
	const name = "perm-identity"
	sid := permissionSession(t, name)
	meta, _ := session.ReadMeta(name)
	first := permissionToken(sid)
	swapPermission(t, sid)
	second := permissionToken(sid)

	assertResponse := func(expect, code, message string) {
		t.Helper()
		rec := postPermission(name, `{"choice":"always","expect":"`+expect+`"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), code) {
			t.Errorf("Console answer: %d %s", rec.Code, rec.Body.String())
		}
		if out := answerClaudePermission(meta, expect, true); !strings.Contains(out, message) {
			t.Errorf("bridge answer: %q (want %q)", out, message)
		}
	}
	assertResponse(first, "permission_changed", "prompt changed")
	assertResponse(second, "permission_terminal_required", "Console terminal")
	if out := answerClaudePermission(meta, "", true); !strings.Contains(out, "prompt changed") {
		t.Errorf("legacy bridge answer without an id: %q", out)
	}

	status.RemovePendingPermission(sid)
	assertResponse(second, "no_permission", "no longer active")
}

func swapPermission(t *testing.T, sid string) {
	t.Helper()
	before := permissionToken(sid)
	status.WritePendingPermission(sid, "Bash · echo replacement")
	if after := permissionToken(sid); after == "" || after == before {
		t.Fatalf("replacement did not change the token: %q -> %q", before, after)
	}
}

func TestSurfacePermissionPromptIsOneSnapshot(t *testing.T) {
	withTempHome(t)
	sid := permissionSession(t, "perm-snapshot")
	before := permissionToken(sid)
	pending := map[string]any{"pendingPermission": "Bash · ls"}
	surfacePermissionPrompt(pending, sid, before)
	if pending["pendingPermissionId"] != before {
		t.Fatalf("steady prompt: %v", pending)
	}

	swapPermission(t, sid)
	pending = map[string]any{"pendingPermission": "Bash · ls"}
	surfacePermissionPrompt(pending, sid, before)
	if len(pending) != 0 {
		t.Fatalf("changed prompt must be dropped whole, got %v", pending)
	}
}

func TestPermissionPayloadCarriesTheCommand(t *testing.T) {
	withTempHome(t)
	sid := "sid-3521"
	status.WriteLastToolCommand(sid, "Bash · a", "a\nb")
	applyPendingPayloads(sid, "permission", hookInput{})
	d, c, _ := status.ReadPendingPermissionCommand(sid)
	if d != "Bash · a" || c != "a\nb" {
		t.Fatalf("not carried: %q %q", d, c)
	}
	if d, _ := status.ReadPendingPermission(sid); d != "Bash · a" {
		t.Fatalf("display payload carries the command: %q", d)
	}
	status.WriteLastToolCommand(sid, "Edit · /x", "")
	applyPendingPayloads(sid, "permission", hookInput{})
	if _, c, _ := status.ReadPendingPermissionCommand(sid); c != "" {
		t.Fatalf("stale command kept: %q", c)
	}
	if got := bashCommand("Edit", "x"); got != "" {
		t.Fatalf("bashCommand(Edit) = %q", got)
	}
}

func TestSweepAnsweredPermission(t *testing.T) {
	withTempHome(t)
	const id = "toolu_01SweepMe"
	use := []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"echo hi"}}]}}`)
	result := func(at time.Time) []byte {
		return []byte(`{"type":"user","timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"Permission for this command was denied"}]}}`)
	}
	answered := [][]byte{use, result(time.Now().Add(time.Minute))}
	// The id is an earlier call's that finished before this prompt was raised.
	stale := [][]byte{use, result(time.Now().Add(-time.Minute))}
	// The prompt's own end is unknown: the call finished, but nothing says it was the asking one.
	finished := [][]byte{use, bytes.Replace(result(time.Now().Add(time.Minute)), []byte("Permission for this command was denied"), []byte("exit status 1"), 1)}
	agentView, err := os.ReadFile(filepath.Join("..", "tmuxx", "testdata", "footers", "agents_rail_agent_selected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	noDialog := composerPane
	dialog := permFixture(t, "bash_ask_rule_af_label.txt")

	cases := []struct {
		name, toolUseID, pane string
		lines                 [][]byte
		question, plan        bool
		calls                 func(sid string)
		swept                 bool
	}{
		{name: "answered and closed", toolUseID: id, pane: noDialog, lines: answered, swept: true},
		// The id can be a parallel sibling's that finished while the real prompt is still up.
		{name: "a dialog is still up", toolUseID: id, pane: dialog, lines: answered},
		// A dialog the parser cannot read still replaces the input box.
		{name: "no input box", toolUseID: id, pane: "  Some new dialog\n ❯ 1. Yes\n   2. No\n", lines: answered},
		// The id is a parallel sibling's: the call the prompt is for has no result yet.
		{name: "another call is open", toolUseID: id, pane: noDialog, lines: finished,
			calls: func(sid string) { status.NoteCallStart(sid, "toolu_01Asking"); status.NoteCallStart(sid, id) }},
		{name: "a call without an id", toolUseID: id, pane: noDialog, lines: finished,
			calls: func(sid string) { status.NoteCallStart(sid, "") }},
		{name: "every call ended", toolUseID: id, pane: noDialog, lines: finished, swept: true,
			calls: func(sid string) { status.NoteCallStart(sid, id) }},
		// B was denied and its id is on the payload, but A, still open, is the one that asked.
		{name: "denied beside an open call", toolUseID: id, pane: noDialog, lines: answered,
			calls: func(sid string) { status.NoteCallStart(sid, "toolu_01Asking"); status.NoteCallStart(sid, id) }},
		// A record stamped long before the prompt can be written after the result.
		{name: "an old record after the result", toolUseID: id, pane: noDialog, swept: true,
			lines: append(slices.Clone(answered), []byte(`{"type":"system","timestamp":"2020-01-01T00:00:00Z"}`))},
		{name: "dialog words in the conversation", toolUseID: id, pane: "● Do you want to keep it?\n" + noDialog, lines: answered, swept: true},
		{name: "a background agent's input box", toolUseID: id, pane: string(agentView), lines: answered},
		// A denied call fires no end hook; its result is its end.
		{name: "the denied call is still logged", toolUseID: id, pane: noDialog, lines: answered, swept: true,
			calls: func(sid string) { status.NoteCallStart(sid, id) }},
		{name: "no result yet", toolUseID: id, pane: noDialog, lines: [][]byte{use}},
		{name: "result older than the payload", toolUseID: id, pane: noDialog, lines: stale},
		{name: "payload without an id", pane: noDialog, lines: answered},
		// A failed capture is not an absent dialog.
		{name: "pane not captured", toolUseID: id, pane: "", lines: answered},
		// AskUserQuestion / ExitPlanMode raise their own prompt with a stale id, and their menu
		// does not parse as a permission dialog.
		{name: "masked by a question", toolUseID: id, pane: noDialog, lines: answered, question: true},
		{name: "masked by a plan", toolUseID: id, pane: noDialog, lines: answered, plan: true},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubPane(t, c.pane)
			name := "slot9" + strconv.Itoa(i)
			sid := permissionSession(t, name)
			if c.question {
				status.WritePendingQuestion(sid, []byte(`[{"question":"Which?"}]`))
			}
			if c.plan {
				status.WritePendingPlan(sid, "the plan")
			}
			if c.calls != nil {
				c.calls(sid)
				time.Sleep(10 * time.Millisecond) // file times are coarser than the log's
			}
			status.WritePendingPermissionCall(sid, "Bash · echo hi", "echo hi", c.toolUseID)
			sweepAnsweredPermission(sid, name, func() [][]byte { return c.lines })
			_, kept := status.ReadPendingPermission(sid)
			st, _ := status.Read(sid)
			if c.swept && (kept || st.State != "working") {
				t.Fatalf("not swept: payload kept=%v state=%q", kept, st.State)
			}
			if !c.swept && (!kept || st.State != "permission") {
				t.Fatalf("swept a live prompt: payload kept=%v state=%q", kept, st.State)
			}
		})
	}
}

// The call after the denied one is running: that is the turn moving on, not an open prompt.
func TestSweepAnsweredPermissionIgnoresALaterCall(t *testing.T) {
	withTempHome(t)
	const id = "toolu_01Denied"
	stubPane(t, composerPane)
	sid := permissionSession(t, "perm-later")
	status.WritePendingPermissionCall(sid, "Bash · rm", "rm", id)
	time.Sleep(10 * time.Millisecond)
	status.NoteCallStart(sid, "toolu_01Next")
	line := []byte(`{"type":"user","timestamp":"` + time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano) +
		`","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true}]}}`)
	sweepAnsweredPermission(sid, "perm-later", func() [][]byte { return [][]byte{line} })
	if st, _ := status.Read(sid); st.State != "working" {
		t.Fatalf("state %q", st.State)
	}
}

// The real hooks pair the payload with the record they wrote, or no prompt could ever be retired.
func TestSweepRetiresAPromptTheHooksRecorded(t *testing.T) {
	withTempHome(t)
	const id = "toolu_01Hooked"
	stubPane(t, composerPane)
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: "perm-hooks", Dir: dir, Kind: session.KindClaude})
	sid := session.UUID(dir, "perm-hooks")
	feedStatusHook(t, "permtool", `{"session_id":"`+sid+`","tool_name":"Bash","tool_use_id":"`+id+`","tool_input":{"command":"rm x"}}`)
	feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"m"}`)
	if st, _ := status.Read(sid); st.State != "permission" {
		t.Fatalf("the hooks recorded %q", st.State)
	}
	line := []byte(`{"type":"user","timestamp":"` + time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano) +
		`","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"Permission for this command was denied"}]}}`)
	sweepAnsweredPermission(sid, "perm-hooks", func() [][]byte { return [][]byte{line} })
	if st, _ := status.Read(sid); st.State != "working" {
		t.Fatalf("state %q", st.State)
	}
}

// The next prompt's hooks run while the sweep looks at the pane: the prompt it judged is gone, and
// the new one stays whole.
func TestSweepLeavesAPromptRaisedMeanwhile(t *testing.T) {
	for _, late := range []bool{false, true} { // whether B's payload is still to come
		withTempHome(t)
		const id = "toolu_01First"
		sid := permissionSession(t, "perm-next")
		status.WritePendingPermissionCall(sid, "Bash · a", "a", id)
		line := []byte(`{"type":"user","timestamp":"` + time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano) +
			`","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true}]}}`)
		prev := capturePermissionPane
		capturePermissionPane = func(string) string {
			rev := status.PersistRev(sid, "permission")
			if !late {
				status.PublishPermissionPrompt(sid, "Bash · b", rev)
			}
			return composerPane
		}
		t.Cleanup(func() { capturePermissionPane = prev })
		sweepAnsweredPermission(sid, "perm-next", func() [][]byte { return [][]byte{line} })
		if st, _ := status.Read(sid); st.State != "permission" {
			t.Fatalf("late=%v: the next prompt's state became %q", late, st.State)
		}
		want := "Bash · b"
		if late {
			want = "Bash · a"
		}
		if d, _ := status.ReadPendingPermission(sid); d != want {
			t.Fatalf("late=%v: payload %q, want %q", late, d, want)
		}
	}
}

// Every recorded permission dialog replaces the input box, so none passes for a closed one.
func TestNoPermissionDialogShowsTheComposer(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "agents", "claude", "testdata", "permmenu", "*.txt"))
	if len(files) < 10 {
		t.Fatalf("only %d recorded dialogs", len(files))
	}
	for _, f := range files {
		if tmuxx.ClaudeMainComposer(permFixture(t, filepath.Base(f))) {
			t.Errorf("%s reads as an input box", filepath.Base(f))
		}
	}
	for _, f := range []string{"idle_bypass_hint.txt", "busy_tokens_early.txt"} {
		b, err := os.ReadFile(filepath.Join("..", "tmuxx", "testdata", "footers", f))
		if err != nil || !tmuxx.ClaudeMainComposer(string(b)) {
			t.Errorf("%s does not read as an input box (%v)", f, err)
		}
	}
}

// A run nobody opens is read only through the session list, so the list itself has to retire a
// prompt claude denied on its own. The turn goes on: its start and the queue's first turn stay.
func TestSessionListSweepsADeniedPermission(t *testing.T) {
	const id = "toolu_01ListSweep"
	for _, c := range []struct {
		name, pane string
		denied     bool
		want       string
		captures   int
	}{
		{"denied and closed", composerPane, true, "working", 1},
		// The log is quiet while the prompt is up: the poll must not get as far as the pane.
		{"still up", "", false, "permission", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeTmux(t)
			withTempHome(t)
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			captures := 0
			prev := capturePermissionPane
			capturePermissionPane = func(string) string { captures++; return c.pane }
			t.Cleanup(func() { capturePermissionPane = prev })

			const name = "perm-list"
			dir := t.TempDir()
			session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
			m, _ := session.ReadMeta(name)
			sid := session.UUID(dir, name)
			projects := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
			if err := os.MkdirAll(projects, 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(projects, sid+".jsonl")
			if err := os.WriteFile(log, []byte(`{"type":"user","message":{"content":"go"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			status.Persist(sid, "idle")
			status.Persist(sid, "working")
			start := status.LastTurnStart(sid)
			if start == "" {
				t.Fatal("no turn start recorded")
			}
			time.Sleep(20 * time.Millisecond)
			status.Persist(sid, "permission")
			status.WritePendingPermissionCall(sid, "Bash · rm", "rm", id)
			if c.denied {
				time.Sleep(20 * time.Millisecond)
				f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString(`{"type":"user","timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) +
					`","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"Permission for this command was denied by a built-in check"}]}}` + "\n")
				if cerr := f.Close(); err != nil || cerr != nil {
					t.Fatal(err, cerr)
				}
			}
			if got := wireSession(m, true).State; got != c.want {
				t.Fatalf("list state = %q, want %q", got, c.want)
			}
			if captures != c.captures {
				t.Errorf("%d pane captures, want %d", captures, c.captures)
			}
			if got := status.LastTurnStart(sid); got != start {
				t.Errorf("turn start moved: %q to %q", start, got)
			}
		})
	}
}

// The hook carries the PreToolUse call's id onto the pending payload, and the payload's
// command reads back without it.
func TestPendingPermissionKeepsTheToolUseID(t *testing.T) {
	withTempHome(t)
	sid := "sid-3725"
	status.WriteLastToolCall(sid, "Bash · echo hi", "echo hi", "toolu_01Keep")
	applyPendingPayloads(sid, "permission", hookInput{})
	if p, ok := status.ReadPermissionPrompt(sid); !ok || p.ToolUseID != "toolu_01Keep" {
		t.Fatalf("id = %q %v", p.ToolUseID, ok)
	}
	if d, cmd, ok := status.ReadPendingPermissionCommand(sid); !ok || d != "Bash · echo hi" || cmd != "echo hi" {
		t.Fatalf("detail=%q command=%q ok=%v", d, cmd, ok)
	}
}

func TestStatusHookKeepsTheCallsLog(t *testing.T) {
	withTempHome(t)
	sid := "11111111-2222-3333-4444-555555555555"
	pre := func(id string, agent string) {
		feedStatusHook(t, "permtool", `{"session_id":"`+sid+`","tool_name":"Bash","tool_use_id":"`+id+`","agent_id":"`+agent+`","tool_input":{"command":"ls"}}`)
	}
	post := func(id, agent string) {
		feedStatusHook(t, "working", `{"session_id":"`+sid+`","tool_name":"Bash","tool_use_id":"`+id+`","agent_id":"`+agent+`"}`)
	}
	pre("toolu_a", "")
	pre("toolu_b", "sub1")
	pre("toolu_c", "")
	post("toolu_a", "")
	post("toolu_b", "sub1")
	feedStatusHook(t, "working", `{"session_id":"`+sid+`","prompt_id":"p1"}`) // UserPromptSubmit ends nothing
	if got, err := status.ReadToolCallLog(sid); err != nil || len(got.InFlight) != 1 ||
		got.InFlight[0].ID != "toolu_c" || got.InFlight[0].StartedAt.IsZero() {
		t.Fatalf("in flight: %v %v", got, err)
	}
	feedStatusHook(t, "idle", `{"session_id":"`+sid+`","agent_id":"sub1"}`) // a subagent's stop
	if got, _ := status.ReadToolCallLog(sid); len(got.InFlight) != 1 {
		t.Fatalf("a subagent's stop reset the turn's calls: %v", got)
	}
	feedStatusHook(t, "idle", `{"session_id":"`+sid+`"}`)
	if got, err := status.ReadToolCallLog(sid); got.InFlight != nil || err != nil {
		t.Fatalf("after Stop: %v %v", got, err)
	}
}
