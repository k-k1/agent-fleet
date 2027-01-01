package mcpx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// Session steering (ADR 0073): the ten tools opened by `--self-report --fleet-spawn`.
var fleetSpawnToolNames = []string{
	"create_session", "list_child_sessions", "list_repos", "list_models", "get_agent_usage",
	"get_session_output", "stop_session", "stop_session_after_turn", "resume_session",
	"rename_child_session",
	"archive_child_session",
}

func withFleetSpawn(t *testing.T, on bool) {
	t.Helper()
	oldSpawn, oldSelfReport, oldPeer := mcpFleetSpawnEnabled, selfReportOnly(), mcpPeerMessagingEnabled
	oldSource := mcpSourceSession
	t.Cleanup(func() {
		mcpFleetSpawnEnabled = oldSpawn
		setSelfReportOnly(oldSelfReport)
		mcpPeerMessagingEnabled = oldPeer
		mcpSourceSession = oldSource
	})
	setSelfReportOnly(true)
	mcpFleetSpawnEnabled = on
	mcpSourceSession = "parent1"
}

// The conjunction is the scope boundary between the two surfaces: an accidental or guessed
// --fleet-spawn on an assistant invocation must not widen that assistant.
func TestFleetSpawnRequiresSelfReport(t *testing.T) {
	oldWrite, oldSelfReport, oldSpawn := writeEnabled(), selfReportOnly(), mcpFleetSpawnEnabled
	t.Cleanup(func() {
		setWriteEnabled(oldWrite)
		setSelfReportOnly(oldSelfReport)
		mcpFleetSpawnEnabled = oldSpawn
	})
	for _, args := range [][]string{
		{"--fleet-spawn"},
		{"--write", "--fleet-spawn"},
	} {
		mcpFleetSpawnEnabled = false
		parseStdioFlags(args)
		if mcpFleetSpawnEnabled {
			t.Errorf("%v enabled session steering without --self-report", args)
		}
	}
	parseStdioFlags([]string{"--self-report", "--fleet-spawn"})
	if !mcpFleetSpawnEnabled {
		t.Error("--self-report --fleet-spawn did not enable session steering")
	}
}

// The advertised set IS the authorization boundary, so the ten appear only with the opt-in —
// and the opt-in adds those ten and NOTHING else. The second half is the half that catches a
// future edit reaching for a neighbouring operator tool while it is in the area.
func TestFleetSpawnAddsExactlyItsTenTools(t *testing.T) {
	withFleetSpawn(t, false)
	before := advertisedNames(t)
	for _, name := range fleetSpawnToolNames {
		if before[name] {
			t.Errorf("%s is advertised to a session without the opt-in", name)
		}
	}

	withFleetSpawn(t, true)
	after := advertisedNames(t)
	for _, name := range fleetSpawnToolNames {
		if !after[name] {
			t.Errorf("%s is missing although session steering is on", name)
		}
	}
	for name := range after {
		if !before[name] && !contains(fleetSpawnToolNames, name) {
			t.Errorf("%s appeared with --fleet-spawn but is not one of its ten tools", name)
		}
	}
}

// withSpawnChildLimit forces the configured child limit for one test.
//
// It sets the hook directly rather than writing a prefs file: this package does not link
// uiprefs (mcpx reads prefs through deps.ReadUIPrefs), so there is nothing here to run the init
// that wires it. That the wiring exists at all is fixed one package over —
// uiprefs.TestSpawnChildLimitReachesTheSessionPackage — and the two together are the route.
func withSpawnChildLimit(t *testing.T, n int) {
	t.Helper()
	old := session.SpawnChildLimitPref
	t.Cleanup(func() { session.SpawnChildLimitPref = old })
	session.SpawnChildLimitPref = func() int { return n }
}

// The child limit is a user setting, and this is the surface that SAYS it: create_session's
// description states the ceiling so a caller learns it before planning around one it does not
// have (ADR 0073 decision 6).
//
// A baked-in "3" passes every test of the advertised SET — the tool is there, its name is right,
// its schema is right — while telling every session a number that is not in force. So the
// assertion is on the sentence, at two configured values, and the second is what rules out a
// coincidence with the default.
func TestCreateSessionDescriptionStatesTheConfiguredLimit(t *testing.T) {
	withFleetSpawn(t, true)
	for _, limit := range []int{1, session.SpawnChildLimitMax} {
		withSpawnChildLimit(t, limit)
		desc := ""
		for _, tool := range mcpStdioToolList() {
			if name, _ := tool["name"].(string); name == "create_session" {
				desc, _ = tool["description"].(string)
			}
		}
		if desc == "" {
			t.Fatal("create_session is not advertised")
		}
		want := fmt.Sprintf("at most %d children at a time", limit)
		if !strings.Contains(desc, want) {
			t.Errorf("description does not state the limit in force (%q): %s", want, desc)
		}
	}
}

// create_session's limits sentence promises that a stopped child frees its slot on its own. That
// is only true while auto-archive is on; with the user's archive setting at Off the promise
// would have a caller wait for a slot that never comes back. Asserted both ways, so a clause
// that is always (or never) there fails one of them.
func TestCreateSessionDescriptionFollowsTheArchiveSetting(t *testing.T) {
	withFleetSpawn(t, true)
	old := session.StoppedArchiveDaysPref
	t.Cleanup(func() { session.StoppedArchiveDaysPref = old })
	const clause = "when one you left stopped expires"
	for _, tc := range []struct {
		days int
		want bool
	}{
		{session.StoppedArchiveNever, false},
		{7, true},
		{0, true}, // Default: the deployment's period, which is always on
	} {
		session.StoppedArchiveDaysPref = func() int { return tc.days }
		desc := ""
		for _, tool := range mcpStdioToolList() {
			if name, _ := tool["name"].(string); name == "create_session" {
				desc, _ = tool["description"].(string)
			}
		}
		if desc == "" {
			t.Fatal("create_session is not advertised")
		}
		if got := strings.Contains(desc, clause); got != tc.want {
			t.Errorf("archive days %d: description has the expiry clause = %v, want %v: %s", tc.days, got, tc.want, desc)
		}
	}
}

// create_session tells a caller that the shared-copy opt-in reaches a child's working copy too,
// and on what terms, in both the tool text and the flag's own description (#5453): a caller that
// reads only "your own copy" never tries the reviewer-in-the-implementer's-worktree flow.
func TestCreateSessionDescriptionNamesTheChildCopyShare(t *testing.T) {
	withFleetSpawn(t, true)
	var tool map[string]any
	for _, tl := range mcpStdioToolList() {
		if name, _ := tl["name"].(string); name == "create_session" {
			tool = tl
		}
	}
	if tool == nil {
		t.Fatal("create_session is not advertised")
	}
	desc, _ := tool["description"].(string)
	for _, want := range []string{"working copy of a child YOU started", "live or stopped", "no other session (a child of yours started through an alias included) runs there or below"} {
		if !strings.Contains(desc, want) {
			t.Errorf("tool description lacks %q: %s", want, desc)
		}
	}
	props, _ := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
	flag, _ := props["allow_shared_working_copy"].(map[string]any)["description"].(string)
	for _, want := range []string{"working copy of a child you started yourself", "not archived (live or stopped)", "no other session running in it or below"} {
		if !strings.Contains(flag, want) {
			t.Errorf("flag description lacks %q: %s", want, flag)
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// The steering tools name a target, so the advertised set alone is not enough: a session may
// drive only what it started. Two conditions, both load-bearing — a fork of a child keeps the
// lineage but is origin=handoff, and a person made it.
func TestSessionDriveAllowedOnlyForOwnChildren(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	for _, m := range []session.Meta{
		{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser},
		{Name: "mine", Kind: session.KindClaude, Origin: session.OriginSession, OriginSession: "parent1"},
		{Name: "theirs", Kind: session.KindClaude, Origin: session.OriginSession, OriginSession: "parent2"},
		{Name: "peer", Kind: session.KindClaude, Origin: session.OriginUser},
		{Name: "forked", Kind: session.KindClaude, Origin: session.OriginHandoff, OriginSession: "parent1"},
	} {
		session.WriteMeta(m)
	}
	for _, tc := range []struct {
		name  string
		allow bool
	}{
		{"mine", true},
		{"theirs", false},
		{"peer", false},
		{"forked", false},
		{"parent1", false}, // not even itself: a session drives its children, not its own slot
		{"ghost", false},
	} {
		err := sessionDriveAllowed(tc.name)
		if tc.allow && err != nil {
			t.Errorf("%s: refused (%v), want allowed", tc.name, err)
		}
		if !tc.allow && err == nil {
			t.Errorf("%s: allowed, want refused", tc.name)
		}
	}

	// The operator surface is unrestricted — including read-only, which also advertises
	// get_session_output.
	setSelfReportOnly(false)
	if err := sessionDriveAllowed("theirs"); err != nil {
		t.Errorf("the operator surface was put through the child check: %v", err)
	}
}

// A route test: the pieces above are only worth anything if tools/call actually reaches them.
// This one goes through mcpStdioCall with a stubbed Agent and reads what was POSTed.
func TestCreateSessionFromSessionStampsLineageAndDefaults(t *testing.T) {
	withFleetSpawn(t, true)
	mcpPeerMessagingEnabled = true
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})

	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"name":"slot09"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	call := func(args map[string]any) {
		t.Helper()
		a, _ := json.Marshal(args)
		params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(a)})
		if resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}); strings.Contains(string(resp), `"isError":true`) {
			t.Fatalf("create_session failed: %s", resp)
		}
	}

	call(map[string]any{"dir": "/repos/app", "initial_prompt": "rebase onto develop"})
	if body["origin"] != session.OriginSession || body["origin_session"] != "parent1" {
		t.Fatalf("origin = %v / %v, want session / parent1", body["origin"], body["origin_session"])
	}
	if body["origin_conv"] != "" || body["report_to"] != "" {
		t.Fatalf("a session create carried a conversation: conv=%v report_to=%v", body["origin_conv"], body["report_to"])
	}
	// Decision 7: a session's default is a NEW worktree, so parent and child never share one
	// working copy.
	if body["worktree"] != true {
		t.Fatalf("worktree = %v, want true by default from a session", body["worktree"])
	}
	// Decision 9: the report-back line is written by the server, not left to the caller.
	prompt, _ := body["initial_prompt"].(string)
	if !strings.Contains(prompt, "send_to_peer_session") || !strings.Contains(prompt, "parent1") {
		t.Fatalf("no report-back instruction in the launch task: %q", prompt)
	}
	firstKey, _ := body["idempotency_key"].(string)

	// An explicit worktree=false is honoured (the Agent decides whether that directory is free).
	call(map[string]any{"dir": "/repos/app", "initial_prompt": "rebase onto develop", "worktree": false})
	if body["worktree"] != false {
		t.Fatalf("explicit worktree=false was overridden: %v", body["worktree"])
	}

	// The shared-working-copy opt-in is forwarded only when set, and only with worktree=false.
	if _, present := body["allow_shared_working_copy"]; present {
		t.Fatalf("flag sent although not requested: %v", body["allow_shared_working_copy"])
	}
	plainKey, _ := body["idempotency_key"].(string)
	call(map[string]any{"dir": "/repos/app", "initial_prompt": "rebase onto develop", "worktree": false,
		"allow_shared_working_copy": true})
	if body["allow_shared_working_copy"] != true || body["worktree"] != false {
		t.Fatalf("opt-in not forwarded: shared=%v worktree=%v", body["allow_shared_working_copy"], body["worktree"])
	}
	if key, _ := body["idempotency_key"].(string); key == plainKey {
		t.Fatalf("the opt-in does not change the idempotency key (%s)", key)
	}
	body = nil // Decode merges into an existing map; start clean
	call(map[string]any{"dir": "/repos/app", "initial_prompt": "rebase onto develop", "worktree": false,
		"allow_shared_working_copy": false})
	if _, present := body["allow_shared_working_copy"]; present {
		t.Fatalf("explicit false was forwarded as %v", body["allow_shared_working_copy"])
	}
	// With the default worktree the flag is a mistake, and says so instead of being ignored.
	hits := 0
	recording := srv.Config.Handler
	defer func() { srv.Config.Handler = recording }()
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ })
	a, _ := json.Marshal(map[string]any{"dir": "/repos/app", "initial_prompt": "x", "allow_shared_working_copy": true})
	params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(a)})
	if resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}); !strings.Contains(string(resp), `"isError":true`) ||
		!strings.Contains(string(resp), "worktree=false") || hits != 0 {
		t.Fatalf("flag with the default worktree: hits=%d resp=%s", hits, resp)
	}
	srv.Config.Handler = recording

	// report_back=false drops the line but keeps the task.
	call(map[string]any{"dir": "/repos/app", "initial_prompt": "rebase onto develop", "report_back": false})
	if prompt, _ := body["initial_prompt"].(string); strings.Contains(prompt, "send_to_peer_session") {
		t.Fatalf("report_back=false still asked for a report: %q", prompt)
	}

	// Decision 2: the idempotency key is namespaced by the CALLER. Two sessions launching the
	// same thing must not collapse onto one child.
	mcpSourceSession = "parent2"
	session.WriteMeta(session.Meta{Name: "parent2", Kind: session.KindClaude, Origin: session.OriginUser})
	call(map[string]any{"dir": "/repos/app", "initial_prompt": "rebase onto develop"})
	if key, _ := body["idempotency_key"].(string); key == firstKey {
		t.Fatalf("two sessions produced the same idempotency key (%s): their launches would collapse into one", key)
	}
}

// Decision 10: a parent folding up a child does not withdraw the operator's instruction, so a
// session-issued stop leaves the arm alone. The operator's own stop still disarms.
func TestStopSessionDisarmsOnlyForTheOperator(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})
	session.WriteMeta(session.Meta{Name: "mine", Kind: session.KindClaude,
		Origin: session.OriginSession, OriginSession: "parent1"})

	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	stop := func() {
		t.Helper()
		a, _ := json.Marshal(map[string]any{"name": "mine"})
		params, _ := json.Marshal(map[string]any{"name": "stop_session", "arguments": json.RawMessage(a)})
		if resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}); strings.Contains(string(resp), `"isError":true`) {
			t.Fatalf("stop_session failed: %s", resp)
		}
	}

	// The gate has to be WIRED, not merely written: a stop aimed at a session this one did not
	// start must not reach the Agent at all. (A unit test of sessionDriveAllowed cannot see a
	// handler that forgot to call it.)
	body = nil
	a, _ := json.Marshal(map[string]any{"name": "somebody-else"})
	params, _ := json.Marshal(map[string]any{"name": "stop_session", "arguments": json.RawMessage(a)})
	if resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`9`), Params: params}); !strings.Contains(string(resp), `"isError":true`) {
		t.Fatalf("stopping a session that is not this one's child was allowed: %s", resp)
	}
	if body != nil {
		t.Fatal("the refused stop still reached the Agent")
	}

	stop()
	if body["disarm_report"] != false {
		t.Fatalf("a session's stop sent disarm_report=%v; it must leave the instruction ledger alone", body["disarm_report"])
	}

	setSelfReportOnly(false)
	setWriteEnabled(true)
	t.Cleanup(func() { setWriteEnabled(false) })
	stop()
	if body["disarm_report"] != true {
		t.Fatalf("the operator's stop no longer disarms its own report: %v", body["disarm_report"])
	}
}

// Advertising a tool and being able to CALL it are different things, and the gap between them
// is invisible to a tools/list test: list_models shipped advertised but refusing, and
// create_session's own description sends the caller there first.
//
// So: call all ten on the session surface and refuse to accept a permission error from any of
// them. The Agent is stubbed, so what is under test is the gate, not the backend.
func TestFleetSpawnToolsAreCallableNotJustAdvertised(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})
	session.WriteMeta(session.Meta{Name: "mine", Kind: session.KindClaude,
		Origin: session.OriginSession, OriginSession: "parent1"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"models":[],"repos":[],"output":"x","cursor":1}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	// Arguments good enough to get past validation; the target is always this session's child.
	args := map[string]map[string]any{
		"create_session":          {"dir": "/repos/app", "initial_prompt": "task"},
		"list_child_sessions":     {},
		"list_repos":              {},
		"list_models":             {"kind": "claude"},
		"get_agent_usage":         {},
		"get_session_output":      {"name": "mine"},
		"stop_session":            {"name": "mine"},
		"stop_session_after_turn": {"name": "mine"},
		"resume_session":          {"name": "mine"},
		"rename_child_session":    {"name": "mine", "title": "the renamed task"},
		"archive_child_session":   {"name": "mine"},
	}
	for _, name := range fleetSpawnToolNames {
		a, _ := json.Marshal(args[name])
		params, _ := json.Marshal(map[string]any{"name": name, "arguments": json.RawMessage(a)})
		resp := string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
		// The refusals this catches all read "許可されていません" — a tool advertised to this
		// surface answering "you are not allowed" is the contradiction.
		if strings.Contains(resp, "許可されていません") {
			t.Errorf("%s is advertised to a session but refuses the call: %s", name, resp)
		}
		// The other way the same hole opens, and the one the first check misses entirely: the
		// tool is advertised and gated correctly but has no case at all, so the dispatch falls
		// through to "unknown tool". Found by breaking it (docs/log/89) — renaming the new
		// tool's case left this test green.
		if strings.Contains(resp, "unknown tool") {
			t.Errorf("%s is advertised to a session but has no handler: %s", name, resp)
		}
	}
}

// TestListModelsAcceptsLcpp pins the kind allowlist inside the "list_models" case (mcp_stdio.go)
// to admit lcpp: driver.go/store.go (ADR 0093 stage 2) landed on develop, but this allowlist was
// a hand-written literal that a peer review caught still missing it — this exact call
// (list_models(kind="lcpp")) was refused from a live session before this fix, which is how the
// gap surfaced. Without it the kind can never be created through create_session/the fleet-spawn
// surface at all: create_session's own tool description sends every caller through list_models
// first to pick a real model id, so a session can reach the Console's launch grid but never its
// own create_session tool for this kind.
func TestListModelsAcceptsLcpp(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agents/lcpp/models" {
			t.Errorf("list_models(lcpp) hit %s, want /agents/lcpp/models", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"models":[]}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	a, _ := json.Marshal(map[string]any{"kind": "lcpp"})
	params, _ := json.Marshal(map[string]any{"name": "list_models", "arguments": json.RawMessage(a)})
	resp := string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
	if strings.Contains(resp, "kind には") {
		t.Fatalf("list_models(kind=lcpp) was refused by the allowlist: %s", resp)
	}
}

func TestListModelsChecksTheReturnedScope(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	const route, binding = "chatgpt-subscription", "pi-chatgpt@fixture"
	for _, tc := range []struct {
		name, answer, requested string
		wantError               bool
	}{
		{"scoped", `{"route":"chatgpt-subscription","connection":"pi-chatgpt@fixture","models":[]}`, binding, false},
		{"old agent", `{"models":[]}`, binding, true},
		{"different registration", `{"route":"chatgpt-subscription","connection":"pi-chatgpt@other","models":[]}`, binding, true},
		{"missing registration", `{"route":"chatgpt-subscription","models":[{"id":"openai/fixture"}]}`, "", true},
		{"empty with reason", `{"route":"chatgpt-subscription","models":[],"reason":"route_policy"}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("route") != route || r.URL.Query().Get("connection") != tc.requested {
					t.Errorf("model scope was not forwarded: %s", r.URL)
				}
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			u, _ := url.Parse(srv.URL)
			t.Setenv("AGENT_ADDR", u.Host)
			params, _ := json.Marshal(map[string]any{"name": "list_models", "arguments": map[string]string{
				"kind": "pi", "route": route, "route_connection": tc.requested,
			}})
			resp := string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
			if gotError := strings.Contains(resp, `"isError":true`); gotError != tc.wantError {
				t.Fatalf("unexpected model list result: %s", resp)
			}
		})
	}
}

// A child the user archived is out of the parent's hands. Reviving one would put a live agent on
// the host with no row in the active list — and would make archiving a way around ADR 0073
// decision 13, which keeps archive and delete closed even for one's own children.
func TestSessionDriveRefusesArchivedChild(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})
	session.WriteMeta(session.Meta{Name: "live", Kind: session.KindClaude,
		Origin: session.OriginSession, OriginSession: "parent1"})
	session.WriteMeta(session.Meta{Name: "shelved", Kind: session.KindClaude, Archived: true,
		Origin: session.OriginSession, OriginSession: "parent1"})

	if err := sessionDriveAllowed("live"); err != nil {
		t.Fatalf("a live child was refused: %v", err)
	}
	if err := sessionDriveAllowed("shelved"); err == nil {
		t.Fatal("an archived child could still be driven (resume would revive it unseen)")
	}
}

// The output cursor has to have a scope on the session surface, or "omit since to continue from
// where you last read" is false exactly where it is advertised — and every poll re-reads the
// whole tail into the caller's context.
func TestOutputCursorScopedToTheSessionWithoutAConversation(t *testing.T) {
	withFleetSpawn(t, true)
	setConvID("")
	if got := outputCursorScope(); got != "parent1" {
		t.Fatalf("session-side cursor scope = %q, want the session's own name", got)
	}
	// The operator keeps its conversation as the scope.
	setSelfReportOnly(false)
	setConvID("conv-1")
	t.Cleanup(func() { setConvID("") })
	if got := outputCursorScope(); got != "conv-1" {
		t.Fatalf("operator cursor scope = %q, want conv-1", got)
	}
}

// list_child_sessions (docs/log/89) is the answer to "a parent cannot enumerate its own
// children": every steering tool takes a name, and the only place a name was ever handed out
// was one create_session result, which a compaction throws away.
//
// Driven through tools/call against a stub Agent, so the routing, the lineage filter and the
// row shape are all exercised on the path a model actually takes.
func TestListChildSessionsReturnsOnlyOwnChildrenAndTheSlotCount(t *testing.T) {
	withFleetSpawn(t, true) // caller is parent1
	// Deliberately NOT the default: slotLimit is the other place the budget is stated out loud,
	// and against a limit of three a hardcoded three would look identical to a read one.
	withSpawnChildLimit(t, 5)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions" {
			t.Errorf("list_child_sessions asked for %q, want the sessions listing", r.URL.Path)
		}
		// The listing itself already drops archived rows and prunes expired stopped ones, so
		// what arrives here is what still holds a slot.
		_, _ = w.Write([]byte(`{"sessions":[
			{"name":"mine","kind":"claude","dir":"/repos/app","title":"the split-out task",
			 "createdAt":"2026-09-09T10:00:00+09:00","state":"idle","alive":true,
			 "lastTurnEndAt":"2026-09-09T11:30:00+09:00",
			 "origin":"session","originSession":"parent1"},
			{"name":"folded","kind":"codex","dir":"/repos/app","createdAt":"2026-09-09T09:00:00+09:00",
			 "state":"","alive":false,"origin":"session","originSession":"parent1"},
			{"name":"theirs","kind":"claude","dir":"/repos/b","createdAt":"2026-09-09T08:00:00+09:00",
			 "state":"working","alive":true,"origin":"session","originSession":"parent2"},
			{"name":"forked","kind":"claude","dir":"/repos/c","createdAt":"2026-09-09T07:00:00+09:00",
			 "state":"idle","alive":true,"origin":"handoff","originSession":"parent1"},
			{"name":"theusers","kind":"claude","dir":"/repos/d","createdAt":"2026-09-09T06:00:00+09:00",
			 "state":"idle","alive":true,"origin":"user"}
		]}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	params, _ := json.Marshal(map[string]any{"name": "list_child_sessions", "arguments": json.RawMessage(`{}`)})
	raw := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params})

	var resp struct {
		Result struct {
			StructuredContent struct {
				Sessions  []map[string]any `json:"sessions"`
				SlotsLeft int              `json:"slotsLeft"`
				SlotLimit int              `json:"slotLimit"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	got := resp.Result.StructuredContent
	names := []string{}
	for _, row := range got.Sessions {
		names = append(names, row["name"].(string))
	}
	// theirs = another parent's child; forked = a fork of a child, which keeps the lineage but
	// was made by a person in the Console (the same two conditions sessionDriveAllowed uses);
	// theusers = not a spawned session at all.
	if strings.Join(names, ",") != "mine,folded" {
		t.Fatalf("rows = %v, want only this session's own children", names)
	}
	limit := session.SpawnChildLimit()
	if got.SlotLimit != limit || got.SlotsLeft != limit-2 {
		t.Fatalf("slots = %d/%d, want %d left of %d", got.SlotsLeft, got.SlotLimit, limit-2, limit)
	}

	mine, folded := got.Sessions[0], got.Sessions[1]
	if mine["title"] != "the split-out task" || mine["dir"] != "/repos/app" ||
		mine["kind"] != "claude" || mine["createdAt"] != "2026-09-09T10:00:00+09:00" {
		t.Errorf("row lost a field a parent decides on: %v", mine)
	}
	// The one field the whole design turns on: without it "idle" cannot tell a child that
	// finished from one that never started (ADR 0073 decision 9).
	if mine["lastTurnEndAt"] != "2026-09-09T11:30:00+09:00" {
		t.Errorf("lastTurnEndAt did not reach the row: %v", mine)
	}
	// The listing carries "stopped" as alive=false with an empty state; a blank state next to
	// a name reads as "unknown", which is the one thing this row must not say.
	if folded["state"] != "stopped" {
		t.Errorf("stopped child's state = %v, want stopped", folded["state"])
	}
	if _, present := folded["lastTurnEndAt"]; present {
		t.Errorf("an absent turn end was filled in anyway: %v", folded)
	}
}

// The one tool of the nine that is NOT also an operator tool, so it is the one whose gate
// cannot be inherited from the write set. Both surfaces have to refuse it, and they refuse it
// at different layers: a session by the advertised-set check that fronts every call, an
// assistant by the case's own flag test (that check does not run on the operator surface, so
// without the flag test a --write assistant would reach the listing and get an empty answer
// keyed on a session name it does not have).
func TestListChildSessionsRefusedWithoutTheOptIn(t *testing.T) {
	params, _ := json.Marshal(map[string]any{"name": "list_child_sessions", "arguments": json.RawMessage(`{}`)})
	// A reachable Agent and a resolvable caller, so that a missing gate FAILS here instead of
	// falling over on something incidental: without them the write-assistant case would refuse
	// itself for having no session name and the control would look like it passed.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sessions":[]}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	for _, tc := range []struct {
		surface     string
		write, self bool
	}{
		{"session without --fleet-spawn", false, true},
		{"write assistant", true, false},
	} {
		oldWrite, oldSelf, oldSpawn := writeEnabled(), selfReportOnly(), mcpFleetSpawnEnabled
		oldSource := mcpSourceSession
		setWriteEnabled(tc.write)
		setSelfReportOnly(tc.self)
		mcpFleetSpawnEnabled = false
		mcpSourceSession = "parent1"
		resp := string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
		setWriteEnabled(oldWrite)
		setSelfReportOnly(oldSelf)
		mcpFleetSpawnEnabled = oldSpawn
		mcpSourceSession = oldSource
		if !strings.Contains(resp, `"isError":true`) {
			t.Errorf("%s: list_child_sessions answered without the opt-in: %s", tc.surface, resp)
		}
	}
}

// Renaming is the tenth steering tool (ADR 0073 decision 4, amendment 2026-09-11) and it takes a
// name like the rest, so it gets the same second boundary. Driven through tools/call rather than
// by unit-testing sessionDriveAllowed, because what has actually shipped broken here is a handler
// that forgot to call the gate — which no unit test of the gate can see.
func TestRenameChildSessionOnlyTouchesOwnChildren(t *testing.T) {
	withFleetSpawn(t, true) // caller is parent1
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	for _, m := range []session.Meta{
		{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser},
		{Name: "mine", Kind: session.KindClaude, Origin: session.OriginSession, OriginSession: "parent1"},
		{Name: "theirs", Kind: session.KindClaude, Origin: session.OriginSession, OriginSession: "parent2"},
		{Name: "peer", Kind: session.KindClaude, Origin: session.OriginUser},
	} {
		session.WriteMeta(m)
	}

	type hit struct {
		path string
		body map[string]string
	}
	var got *hit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := hit{path: r.Method + " " + r.URL.Path, body: map[string]string{}}
		_ = json.NewDecoder(r.Body).Decode(&h.body)
		got = &h
		_, _ = w.Write([]byte(`{"name":"mine","title":"the renamed task"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	rename := func(args map[string]any) string {
		t.Helper()
		got = nil
		a, _ := json.Marshal(args)
		params, _ := json.Marshal(map[string]any{"name": "rename_child_session", "arguments": json.RawMessage(a)})
		return string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
	}

	// The positive control the refusals below are measured against: with the gate satisfied the
	// call reaches the Agent, on the Console's own rename endpoint, carrying the one field that
	// separates a parent's write from a person's.
	if resp := rename(map[string]any{"name": "mine", "title": "the renamed task"}); strings.Contains(resp, `"isError":true`) {
		t.Fatalf("a parent could not rename its own child: %s", resp)
	}
	if got == nil {
		t.Fatal("the rename never reached the Agent")
	}
	if got.path != "POST /sessions/mine/title/set" {
		t.Fatalf("rename hit %q, want POST /sessions/mine/title/set", got.path)
	}
	if got.body["title"] != "the renamed task" || got.body["title_set_by"] != session.TitleSetByParent {
		t.Fatalf("rename body = %#v, want the new title stamped title_set_by=parent", got.body)
	}

	// Everything else is refused, and refused BEFORE the Agent: a rename that gets there has
	// already renamed someone else's session by the time the error comes back.
	for _, tc := range []struct{ target, why string }{
		{"theirs", "another parent's child"},
		{"peer", "a session the user opened"},
		{"parent1", "itself"},
		{"ghost", "a session that does not exist"},
	} {
		resp := rename(map[string]any{"name": tc.target, "title": "hijacked"})
		if !strings.Contains(resp, `"isError":true`) {
			t.Errorf("renaming %s was allowed: %s", tc.why, resp)
		}
		if got != nil {
			t.Errorf("the refused rename of %s still reached the Agent: %#v", tc.why, got)
		}
	}

	// An empty title is the Console's "revert to the auto label", not a rename. Refused here too,
	// so the caller is told what to send rather than reading it back as an API error.
	if resp := rename(map[string]any{"name": "mine", "title": "  "}); !strings.Contains(resp, `"isError":true`) {
		t.Errorf("an empty title was accepted as a rename: %s", resp)
	}
	if got != nil {
		t.Errorf("the empty-title rename still reached the Agent: %#v", got)
	}
}

// The second tool with no operator counterpart, so — like list_child_sessions — its call-side
// gate is the flag alone. Both surfaces have to refuse it, at different layers: a session by the
// advertised-set check, an assistant by the case's own flag test. Without that flag test a
// --write assistant reaches the rename endpoint and, because sessionDriveAllowed waves the
// operator through by design, renames any session in the workspace off a guessed name.
func TestRenameChildSessionRefusedWithoutTheOptIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})
	session.WriteMeta(session.Meta{Name: "mine", Kind: session.KindClaude,
		Origin: session.OriginSession, OriginSession: "parent1"})

	// A reachable Agent and a resolvable caller, so a missing gate fails HERE rather than on
	// something incidental — the control that was not a control in docs/log/89.
	var reached bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	params, _ := json.Marshal(map[string]any{"name": "rename_child_session",
		"arguments": json.RawMessage(`{"name":"mine","title":"hijacked"}`)})
	for _, tc := range []struct {
		surface     string
		write, self bool
	}{
		{"session without --fleet-spawn", false, true},
		{"write assistant", true, false},
	} {
		oldWrite, oldSelf, oldSpawn := writeEnabled(), selfReportOnly(), mcpFleetSpawnEnabled
		oldSource := mcpSourceSession
		setWriteEnabled(tc.write)
		setSelfReportOnly(tc.self)
		mcpFleetSpawnEnabled = false
		mcpSourceSession = "parent1"
		reached = false
		resp := string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
		setWriteEnabled(oldWrite)
		setSelfReportOnly(oldSelf)
		mcpFleetSpawnEnabled = oldSpawn
		mcpSourceSession = oldSource
		if !strings.Contains(resp, `"isError":true`) {
			t.Errorf("%s: rename_child_session answered without the opt-in: %s", tc.surface, resp)
		}
		if reached {
			t.Errorf("%s: the refused rename still reached the Agent", tc.surface)
		}
	}
}

// An effort is checked against the row the launch will start (short names resolved the same
// way), refused with that row's list, and forwarded when accepted. Kinds whose catalog cannot
// say, and a catalog that cannot be read, let it through rather than block the create.
func TestCreateSessionEffort(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})

	// A kind missing here answers 500: a catalog that cannot be read.
	catalogs := map[string]string{
		"codex": `{"id":"gpt-sol","efforts":["low","medium","high","xhigh"],"defaultEffort":"low"},` +
			`{"id":"gpt-mini","efforts":["minimal","low"]},` +
			`{"id":"gpt-plain"}`,
		"claude": `{"id":"opus","efforts":["low","high"]},{"id":"haiku"}`,
		"muse":   `{"id":"m-a","efforts":["low","high"]},{"id":"m-b","efforts":["low","medium"]}`,
	}
	var body map[string]any
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/agents/") && strings.HasSuffix(r.URL.Path, "/models"):
			cat, ok := catalogs[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/agents/"), "/models")]
			if !ok {
				http.Error(w, "catalog down", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"models":[` + cat + `]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/sessions":
			posts++
			body = nil
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = w.Write([]byte(`{"name":"slot09"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	call := func(args map[string]any) string {
		t.Helper()
		a, _ := json.Marshal(args)
		params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(a)})
		return string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
	}
	with := func(kv ...any) map[string]any {
		m := map[string]any{"dir": "/repos/app", "kind": "codex", "model": "gpt-sol", "initial_prompt": "review"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}

	if resp := call(with("effort", "xhigh")); strings.Contains(resp, `"isError":true`) {
		t.Fatalf("valid effort refused: %s", resp)
	}
	if body["effort"] != "xhigh" {
		t.Fatalf("effort not forwarded: %v", body["effort"])
	}
	xhighKey := body["idempotency_key"]
	if resp := call(with()); strings.Contains(resp, `"isError":true`) {
		t.Fatalf("create without effort failed: %s", resp)
	}
	if body["effort"] != "" {
		t.Fatalf("omitted effort forwarded as %v", body["effort"])
	}
	if body["idempotency_key"] == xhighKey {
		t.Fatal("creates differing only by effort share an idempotency key")
	}

	before := posts
	for _, tc := range []struct {
		args map[string]any
		want []string
	}{
		// Refused for the model, with that model's list, not the kind's union.
		{with("effort", "minimal"), []string{"gpt-sol", "low, medium, high, xhigh"}},
		// A short name is checked against the model it resolves to.
		{with("model", "sol", "effort", "minimal"), []string{"gpt-sol", "low, medium, high, xhigh"}},
		{with("model", "gpt-plain", "effort", "low"), []string{"gpt-plain", "省略"}},
		{with("kind", "claude", "model", "haiku", "effort", "high"), []string{"haiku", "省略"}},
		// No model: the default is the CLI's choice, so no value is known to hold for it -
		// not even one every listed model shares.
		{with("model", "", "effort", "low"), []string{"model も"}},
		{with("model", "  ", "effort", "low"), []string{"model も"}},
		{with("kind", "claude", "model", "", "effort", "high"), []string{"model も"}},
		{with("kind", "muse", "model", "", "effort", "low"), []string{"model も"}},
		{with("kind", "copilot", "model", "", "effort", "high"), []string{"auto"}},
		{with("kind", "copilot", "model", "auto", "effort", "high"), []string{"auto"}},
		{with("kind", "cursor", "effort", "high"), []string{"モデル id"}},
		{with("kind", "agy", "effort", "high"), []string{"モデル id"}},
		{with("kind", "lcpp", "effort", "high"), []string{"lcpp"}},
		{with("kind", "shell", "effort", "high"), []string{"shell"}},
		{with("kind", "ssm", "effort", "high"), []string{"ssm"}},
	} {
		resp := call(tc.args)
		if !strings.Contains(resp, `"isError":true`) {
			t.Fatalf("%v accepted: %s", tc.args, resp)
		}
		for _, w := range tc.want {
			if !strings.Contains(resp, w) {
				t.Errorf("%v: refusal %s does not mention %q", tc.args, resp, w)
			}
		}
	}
	if posts != before {
		t.Fatalf("a refused effort still reached POST /sessions (%d posts)", posts-before)
	}

	// A padded id is checked as the model it names, and forwarded as that same string.
	if resp := call(with("model", " gpt-sol ", "effort", " high ")); strings.Contains(resp, `"isError":true`) {
		t.Fatalf("padded model/effort refused: %s", resp)
	}
	if body["model"] != "gpt-sol" || body["effort"] != "high" {
		t.Fatalf("forwarded model=%q effort=%q, want the trimmed values", body["model"], body["effort"])
	}
	if resp := call(with("model", " gpt-sol ", "effort", "minimal")); !strings.Contains(resp, `"isError":true`) {
		t.Fatalf("padded model escaped the check: %s", resp)
	}

	for _, args := range []map[string]any{
		with("model", "mini", "effort", "minimal"),
		with("kind", "claude", "model", "opus", "effort", "high"),
		// opencode's variant and kiro's --effort are judged by the CLI; their catalogs list none.
		with("kind", "opencode", "model", "opencode-go/glm", "effort", "max"),
		with("kind", "kiro", "model", "", "effort", "high"),
		// The Agent refuses an unknown model itself, with the better message.
		with("model", "gpt-unknown", "effort", "ultra"),
		// A catalog that cannot be read must not block the create (or its idempotent retry).
		with("kind", "gone", "model", "g-1", "effort", "max"),
	} {
		if resp := call(args); strings.Contains(resp, `"isError":true`) {
			t.Errorf("%v refused: %s", args, resp)
		} else if body["effort"] != args["effort"] {
			t.Errorf("%v: effort forwarded as %v", args, body["effort"])
		}
	}
}

func TestCreateSessionSchemasOfferEffort(t *testing.T) {
	for name, tools := range map[string][]map[string]any{"session": mcpStdioFleetSpawnTools(), "operator": operatorWriteTools()} {
		found := false
		for _, tool := range tools {
			if tool["name"] != "create_session" {
				continue
			}
			found = true
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if _, ok := props["effort"]; !ok {
				t.Errorf("%s create_session has no effort", name)
			}
			if _, ok := props["skip_permissions"]; ok {
				t.Errorf("%s create_session offers skip_permissions", name)
			}
		}
		if !found {
			t.Errorf("%s surface has no create_session", name)
		}
	}
}

// create_session asks for the managed driver when the wired registry predicate says so, and
// only for the exact kind string the caller sent: the predicate is handed the raw value, never a
// normalised one, so "Codex" or "kiro-cli" cannot ride as a managed request. (The predicate
// itself is held against the registry by sessionx's TestManagedDefaultKindFollowsTheRegistry
// and by package main's TestMCPWiringIsLive.)
func TestCreateSessionDriverComesFromTheWiredPredicate(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())

	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"name":"slot09"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	var seen []string
	d := testDeps()
	d.ManagedDefaultKind = func(k string) bool { seen = append(seen, k); return k == "codex" || k == "lcpp" }
	old := Wired()
	Configure(d)
	defer Configure(old)

	for kind, want := range map[string]string{
		"codex": "managed", "lcpp": "managed",
		"claude": "", "Codex": "", " codex": "", "kiro-cli": "", "": "",
	} {
		seen = nil
		a, _ := json.Marshal(map[string]any{"dir": "/repos/app", "initial_prompt": "x", "kind": kind})
		params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(a)})
		if resp := mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}); strings.Contains(string(resp), `"isError":true`) {
			t.Fatalf("create_session(kind=%q) failed: %s", kind, resp)
		}
		if got, _ := body["driver"].(string); got != want {
			t.Errorf("create_session(kind=%q): driver %q, want %q", kind, got, want)
		}
		if len(seen) != 1 || seen[0] != kind {
			t.Errorf("create_session(kind=%q): predicate saw %q, want the raw kind", kind, seen)
		}
	}
}

// create_session refuses a kind the wired validator rejects before anything else happens: no
// request reaches the Agent, so no session of a different agent (claude) is started. The
// validator is handed the raw value, so "Codex", " codex", "kiro-cli" and "llamacpp" are all
// refused; a registered kind and the empty kind (claude) still go through. (The rule itself is
// sessionx.ValidateCreateKind, held against the registry there; package main's
// TestMCPWiringIsLive holds the wiring.)
func TestCreateSessionRefusesUnregisteredKind(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"name":"slot09"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	d := testDeps()
	d.ValidateCreateKind = func(k string) error {
		if k == "" || k == "claude" || k == "codex" {
			return nil
		}
		return fmt.Errorf("unknown kind %q; accepted kinds: claude, codex (empty means claude)", k)
	}
	old := Wired()
	Configure(d)
	defer Configure(old)

	call := func(kind string) string {
		a, _ := json.Marshal(map[string]any{"dir": "/repos/app", "initial_prompt": "x", "kind": kind})
		params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(a)})
		return string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
	}
	for _, kind := range []string{"Codex", " codex", "kiro-cli", "llamacpp"} {
		hits = 0
		resp := call(kind)
		if !strings.Contains(resp, `"isError":true`) || !strings.Contains(resp, "accepted kinds") {
			t.Errorf("create_session(kind=%q) = %s, want a refusal naming the accepted kinds", kind, resp)
		}
		if hits != 0 {
			t.Errorf("create_session(kind=%q) reached the Agent %d time(s); a refused kind must start nothing", kind, hits)
		}
	}
	for _, kind := range []string{"codex", "claude", ""} {
		hits = 0
		if resp := call(kind); strings.Contains(resp, `"isError":true`) {
			t.Errorf("create_session(kind=%q) refused: %s", kind, resp)
		}
		if hits != 1 {
			t.Errorf("create_session(kind=%q) reached the Agent %d time(s), want 1", kind, hits)
		}
	}
}

// A session that runs in a space (ADR 0142) cannot take the worktree default: a space is no git
// working copy, so `git worktree add` fails there and the create answered 502 worktree_failed. Its
// default is a NEW space instead, an existing one is named by `space`, and the refusals say so
// before anything is created.
func TestCreateSessionFromASpace(t *testing.T) {
	withFleetSpawn(t, true)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	own, err := spacex.Create("notes")
	if err != nil {
		t.Fatal(err)
	}
	other, err := spacex.Create("scratch")
	if err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "inspace", Kind: session.KindClaude, Origin: session.OriginUser, Dir: own.Dir})
	session.WriteMeta(session.Meta{Name: "inrepo", Kind: session.KindClaude, Origin: session.OriginUser, Dir: "/repos/app"})

	var body map[string]any
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"name":"slot09"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)

	call := func(parent string, args map[string]any) string {
		t.Helper()
		mcpSourceSession = parent
		t.Cleanup(func() { mcpSourceSession = "" })
		a, _ := json.Marshal(args)
		params, _ := json.Marshal(map[string]any{"name": "create_session", "arguments": json.RawMessage(a)})
		return string(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}))
	}
	refused := func(parent string, args map[string]any, want string) {
		t.Helper()
		before := hits
		resp := call(parent, args)
		if !strings.Contains(resp, `"isError":true`) || !strings.Contains(resp, want) || hits != before {
			t.Fatalf("args %v: want a refusal naming %q before any create (hits %d -> %d), got %s", args, want, before, hits, resp)
		}
	}
	ok := func(parent string, args map[string]any) map[string]any {
		t.Helper()
		if resp := call(parent, args); strings.Contains(resp, `"isError":true`) {
			t.Fatalf("args %v failed: %s", args, resp)
		}
		return body
	}

	// The default from a space: a new space, named after the title, and no worktree.
	got := ok("inspace", map[string]any{"initial_prompt": "x", "title": "Review notes"})
	if sp, _ := got["space"].(map[string]any); sp["name"] != "Review notes" || sp["folder"] != nil || got["worktree"] != false || got["dir"] != "" {
		t.Fatalf("default from a space = space %v worktree %v dir %q, want a new space named by the title", got["space"], got["worktree"], got["dir"])
	}
	// A title that is no valid space name only costs the name; the space is still new.
	got = ok("inspace", map[string]any{"initial_prompt": "x", "title": strings.Repeat("あ", 500)})
	if sp, ok := got["space"].(map[string]any); !ok || sp["name"] != nil {
		t.Fatalf("an over-long title: space = %v, want a nameless new space", got["space"])
	}
	// The same launch twice is one child (a retry collapses); another title is another one.
	first := ok("inspace", map[string]any{"initial_prompt": "x", "title": "a"})["idempotency_key"]
	if again := ok("inspace", map[string]any{"initial_prompt": "x", "title": "a"})["idempotency_key"]; again != first {
		t.Fatalf("a retry of the new-space create changed the key: %v vs %v", first, again)
	}
	if other := ok("inspace", map[string]any{"initial_prompt": "x", "title": "b"})["idempotency_key"]; other == first {
		t.Fatalf("a launch into another new space reused the key %v", first)
	}

	// An existing space by folder: forwarded as such, never a worktree.
	got = ok("inspace", map[string]any{"initial_prompt": "x", "space": other.Folder})
	if sp, _ := got["space"].(map[string]any); sp["folder"] != other.Folder || sp["name"] != nil || got["worktree"] != false {
		t.Fatalf("space=%s = space %v worktree %v", other.Folder, got["space"], got["worktree"])
	}
	// ... and from a session that is not in a space, too.
	if got = ok("inrepo", map[string]any{"initial_prompt": "x", "space": other.Folder}); got["worktree"] != false {
		t.Fatalf("space from a repository session: worktree = %v", got["worktree"])
	}
	// The key follows the space, and the shared opt-in for the parent's own space still goes through.
	k1 := ok("inspace", map[string]any{"initial_prompt": "x", "space": other.Folder})["idempotency_key"]
	k2 := ok("inspace", map[string]any{"initial_prompt": "x", "space": own.Folder})["idempotency_key"]
	if k1 == k2 {
		t.Fatalf("two spaces share the key %v", k1)
	}
	got = ok("inspace", map[string]any{"initial_prompt": "x", "space": own.Folder, "allow_shared_working_copy": true})
	if got["allow_shared_working_copy"] != true || got["worktree"] != false {
		t.Fatalf("shared opt-in with space: shared=%v worktree=%v", got["allow_shared_working_copy"], got["worktree"])
	}
	// worktree=false with dir = the parent's own space keeps working as before: no space object.
	got = ok("inspace", map[string]any{"initial_prompt": "x", "dir": own.Dir, "worktree": false, "allow_shared_working_copy": true})
	if _, has := got["space"]; has || got["dir"] != own.Dir || got["allow_shared_working_copy"] != true {
		t.Fatalf("dir + worktree=false + shared = %v", got)
	}
	// An explicit worktree=false with no dir is the caller's own choice, not the new-space default.
	got = ok("inspace", map[string]any{"initial_prompt": "x", "worktree": false})
	if _, has := got["space"]; has {
		t.Fatalf("worktree=false was turned into a new space: %v", got["space"])
	}

	// The shared-copy opt-in with no dir means the parent's own working copy: its space, named,
	// rather than home.
	got = ok("inspace", map[string]any{"initial_prompt": "x", "worktree": false, "allow_shared_working_copy": true})
	if sp, _ := got["space"].(map[string]any); sp["folder"] != own.Folder || got["allow_shared_working_copy"] != true || got["worktree"] != false {
		t.Fatalf("shared opt-in without dir = space %v shared %v worktree %v, want the parent's own space", got["space"], got["allow_shared_working_copy"], got["worktree"])
	}
	// A parent outside a space keeps the old meaning (no dir = home, decided by the Agent).
	got = ok("inrepo", map[string]any{"initial_prompt": "x", "worktree": false, "allow_shared_working_copy": true})
	if _, has := got["space"]; has {
		t.Fatalf("a repository parent got a space: %v", got["space"])
	}

	// Refusals, each before anything is created, and each pointing at `space`.
	refused("inspace", map[string]any{"initial_prompt": "x", "worktree": true}, "pass space=")
	refused("inspace", map[string]any{"initial_prompt": "x", "dir": own.Dir}, "pass space=")
	refused("inrepo", map[string]any{"initial_prompt": "x", "dir": other.Dir, "worktree": true}, "pass space=")
	refused("inspace", map[string]any{"initial_prompt": "x", "dir": "spaces/" + other.Folder}, "pass space=")
	// A symlink to a space is still a space: git would follow it, so the guard has to as well.
	link := filepath.Join(os.Getenv("HOME"), "scratch-link")
	if err := os.Symlink(other.Dir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	refused("inrepo", map[string]any{"initial_prompt": "x", "dir": link, "worktree": true}, "pass space=")
	refused("inrepo", map[string]any{"initial_prompt": "x", "dir": "scratch-link"}, "pass space=")
	refused("inspace", map[string]any{"initial_prompt": "x", "space": other.Folder, "dir": own.Dir}, "space cannot be combined with dir")
	refused("inspace", map[string]any{"initial_prompt": "x", "space": other.Folder, "worktree": true}, "space cannot be combined with worktree=true")
	// The shared opt-in with the default worktree is still the caller's mistake, in a space too.
	refused("inspace", map[string]any{"initial_prompt": "x", "allow_shared_working_copy": true}, "pass space=")

	// A new folder inside the caller's own space, only when asked for: the key follows its name.
	got = ok("inspace", map[string]any{"initial_prompt": "x", "space_subdir": " research "})
	if sp, _ := got["space"].(map[string]any); sp["folder"] != own.Folder || sp["new_subdir"] != "research" || got["worktree"] != false || got["dir"] != "" {
		t.Fatalf("space_subdir = space %v worktree %v dir %q", got["space"], got["worktree"], got["dir"])
	}
	for _, plain := range []map[string]any{{"initial_prompt": "x"}, {"initial_prompt": "x", "space": own.Folder}} {
		if other := ok("inspace", plain); other["idempotency_key"] == got["idempotency_key"] {
			t.Fatalf("a sub-folder shares its key with %v", plain)
		}
	}
	if again := ok("inspace", map[string]any{"initial_prompt": "x", "space_subdir": "writing"}); again["idempotency_key"] == got["idempotency_key"] {
		t.Fatal("two sub-folders share one key")
	}
	for _, extra := range []map[string]any{{"dir": own.Dir}, {"space": own.Folder}, {"subdir": "x"}, {"worktree": true}, {"allow_shared_working_copy": true}} {
		args := map[string]any{"initial_prompt": "x", "space_subdir": "research"}
		for k, v := range extra {
			args[k] = v
		}
		refused("inspace", args, "space_subdir makes a new folder")
	}
	refused("inrepo", map[string]any{"initial_prompt": "x", "space_subdir": "research"}, "needs a session that runs in a space")

	// Outside a space nothing changes: the default is a worktree, with no space object.
	got = ok("inrepo", map[string]any{"initial_prompt": "x", "dir": "/repos/app"})
	if _, has := got["space"]; has || got["worktree"] != true {
		t.Fatalf("repository session: space=%v worktree=%v, want no space and worktree=true", got["space"], got["worktree"])
	}
}

// A repository session is told whether it may merge, false included; nobody else is told anything.
func TestListChildSessionsAnswersTheMergePermission(t *testing.T) {
	withFleetSpawn(t, true) // caller is parent1
	var row string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"sessions":[{"name":"parent1","kind":"claude"` + row + `}]}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", u.Host)
	params, _ := json.Marshal(map[string]any{"name": "list_child_sessions", "arguments": json.RawMessage(`{}`)})
	for fields, want := range map[string]any{
		``:                          nil,
		`,"mayMerge":true`:          nil,
		`,"repositorySession":true`: false,
		`,"repositorySession":true,"mayMerge":true`: true,
	} {
		row = fields
		var resp struct {
			Result struct {
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal(mcpStdioCall(mcpReq{ID: json.RawMessage(`1`), Params: params}), &resp); err != nil {
			t.Fatal(err)
		}
		if got := resp.Result.StructuredContent["mayMerge"]; got != want {
			t.Errorf("%s: mayMerge %v, want %v", fields, got, want)
		}
	}
}
