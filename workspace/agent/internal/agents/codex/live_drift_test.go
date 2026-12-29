//go:build contract_live

// codex CLI drift detection (Tier 2, and it SPENDS REAL TURNS). The `contract_live` build
// tag keeps this out of a plain `go test ./...` and out of Tier 1 (tag `contract`); in CI it
// runs only when workflow_dispatch's live input is set (live-drift in codex-contract.yml).
//
// Tier 1 (drift_test.go) covers what can be settled before reaching the API — free and
// unauthenticated. This file owns only the four things that cannot be observed without
// actually running a turn:
//  1. Stop hook -> status="idle" (the completion signal of the TUI/CLI route)
//  2. rollout task_started / task_complete (what self-healing uses when a Stop hook is lost)
//  3. the request_user_input function_call (the "question pending" state) — best-effort
//  4. managed turn/started and turn/completed (they drive status working -> idle)
//
// Measured cost of one turn ("reply with exactly: pong"): roughly 5k-15k tokens, and it
// varies (5,288 in a scratch dir, 15,196 in this test's isolated HOME). The difference comes
// from the context codex itself accumulates (AGENTS.md, environment info) and is outside our
// control. Budget around 30-60k tokens for all the cases. With auth_mode="chatgpt" this
// spends the subscription allowance rather than API billing. Each turn's real cost is written
// to the job log as a `MEASURED COST:` line.
//
// Same design rule as Tier 1: never transcribe an expected value by hand. Hook nesting, -c
// flags and feature names come from buildProgram()'s output, and state is read through
// production's own status store, latestRolloutLifecycle, PendingQuestionID and managed
// driver. Otherwise the tests merely agree with each other and detect no drift at all.
package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// ---- Credentials (above all: when they expire, what happened must be obvious) ----------
//
// CI: secrets.E2E_CODEX_AUTH_JSON (the contents of ~/.codex/auth.json after `codex login`)
// is written into the isolated HOME. A chatgpt-mode token depends on its refresh_token, so
// the copy parked in CI eventually goes stale — server-side rotation invalidates the old
// refresh_token. So that expiry never surfaces as a mystery 401, (a) a token-free
// `codex login status` check runs before the turn and (b) a 401 during the turn is
// classified from its text, failing with a message that spells out the fix (log in again,
// then update the secret).
//
// Locally: E2E_CODEX_LOCAL_AUTH=1 symlinks the isolated HOME's .codex to the real ~/.codex.
// Not copying the real auth.json is deliberate: a refresh inside the copy rotates the
// refresh_token and can invalidate the real fleet's login as collateral damage (measured:
// last_refresh was days old, i.e. the next use would have refreshed). A symlink is updated
// in place through the same path an ordinary session uses, so the two never diverge.
//
// The symlink has one side effect: ensureFolderTrusted appends the test temp dir's
// `[projects."/tmp/TestLiveDrift…"]` entry to the real ~/.codex/config.toml, and rollouts
// stay in the real ~/.codex/sessions. Harmless, but it piles up, so clean it out after a
// local run if you like. The CI path (E2E_CODEX_AUTH_JSON) isolates the whole HOME and has
// no such side effect.
const (
	authJSONEnv  = "E2E_CODEX_AUTH_JSON"
	localAuthEnv = "E2E_CODEX_LOCAL_AUTH"
)

// authFailureRe spots an auth problem in codex's own output so the test can explain it
// instead of surfacing a bare non-zero exit.
var authFailureRe = regexp.MustCompile(`(?i)401|unauthorized|invalid_grant|invalid_request|refresh|token.*expired|not logged in`)

// tokensUsedRe reads codex exec's own accounting line ("tokens used  5,288"), so the
// job log records what the run actually cost.
var tokensUsedRe = regexp.MustCompile(`tokens used\s+([0-9,]+)`)

func liveCodexBin(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("codex")
	if err != nil {
		t.Fatalf("codex not on PATH: %v", err)
	}
	return p
}

// liveHome provisions an isolated HOME (so the AF state stores under
// $HOME/.config/agent-fleet never touch the live fleet's) wired to real credentials,
// and refuses to continue unless codex reports itself logged in.
func liveHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")

	switch {
	case os.Getenv(authJSONEnv) != "":
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"),
			[]byte(os.Getenv(authJSONEnv)), 0o600); err != nil {
			t.Fatal(err)
		}
	case os.Getenv(localAuthEnv) == "1":
		real := filepath.Join(realHome(t), ".codex")
		if _, err := os.Stat(filepath.Join(real, "auth.json")); err != nil {
			t.Fatalf("%s=1 but %s/auth.json is unreadable: %v (run `codex login`)", localAuthEnv, real, err)
		}
		// Symlink, never copy: a copy that refreshes would rotate the refresh token and
		// could invalidate this machine's real login.
		if err := os.Symlink(real, codexHome); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("no codex credentials.\n"+
			"  CI   : set secrets.%s to the contents of ~/.codex/auth.json (after `codex login`)\n"+
			"  local: run with %s=1 to borrow this machine's ~/.codex (symlinked, not copied)",
			authJSONEnv, localAuthEnv)
	}

	t.Setenv("HOME", home)

	// Token-free preflight. `codex login status` reads the stored credential and reports
	// "Logged in using ChatGPT" / "Not logged in" / a parse error — enough to tell a
	// missing secret from a malformed/expired one before spending a single token.
	out, err := exec.Command(liveCodexBin(t), "login", "status").CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		t.Fatalf("codex login status failed: %v\n%s\n\n"+
			"=> The stored codex credential is missing, malformed, or expired.\n"+
			"   Fix: run `codex login` on a trusted machine, then copy the FULL contents of\n"+
			"   ~/.codex/auth.json into secrets.%s (chatgpt tokens rotate, so a secret that\n"+
			"   worked before can go stale — re-copy it).", err, s, authJSONEnv)
	}
	t.Logf("auth preflight: %s", s)
	return home
}

func realHome(t *testing.T) string {
	t.Helper()
	// t.Setenv may already have moved HOME; ask the OS-independent way first.
	if h := os.Getenv("REAL_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("cannot resolve real home: %v", err)
	}
	return h
}

// failAuthAware turns codex's raw output into an actionable message when the failure is
// an auth failure (the expected way this job rots), and reports it verbatim otherwise.
func failAuthAware(t *testing.T, what string, err error, out string) {
	t.Helper()
	if authFailureRe.MatchString(out) {
		t.Fatalf("%s failed and codex's output looks like an AUTH failure: %v\n%s\n\n"+
			"=> The chatgpt subscription token stored for CI has most likely expired or been\n"+
			"   rotated. Fix: `codex login` locally, then re-copy ~/.codex/auth.json into\n"+
			"   secrets.%s. (This is expected to recur — chatgpt auth refreshes in place, and\n"+
			"   a CI copy cannot persist the rotated token.)", what, err, out, authJSONEnv)
	}
	t.Fatalf("%s failed: %v\n%s", what, err, out)
}

// ---- shared helpers -------------------------------------------------------------

// hookExeRe matches the leaf command's exe path in a production hook override so the
// live tests can point it at a freshly built agent binary while keeping the argv shape
// (`session-status <state> <sid> codex`) and the nesting exactly as production emits.
var hookExeRe = regexp.MustCompile(`command="[^"]*?session-status `)

// buildAgentBin builds the real workspace-agent so the injected hooks run production's
// own `session-status` subcommand (hook JSON stdin -> status store + RememberSid).
// Without this the hook would invoke the go test binary, which has no such subcommand.
//
// Call this BEFORE liveHome: with HOME already redirected, `go build` would treat the
// temp dir as GOPATH, re-download the module cache into it, and then fail the test in
// TempDir cleanup (the cache is written read-only).
func buildAgentBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "workspace-agent")
	cmd := exec.Command("go", "build", "-o", bin, "github.com/k-k1/agent-fleet/workspace/agent")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build workspace-agent: %v\n%s", err, out)
	}
	return bin
}

// prodArgs renders production's launch (buildProgram) into argv for a direct exec,
// swapping only the hook exe. Everything under test — bypass flags, -c overrides, hook
// nesting, the feature opt-in — comes from production.
func prodArgs(t *testing.T, slot, agentBin string) []string {
	t.Helper()
	t.Setenv("AF_CODEX_APP_SERVER_ADDR", "") // CLI route
	prog := buildProgram("", "", slot, "", "")
	var args []string
	args = append(args, bypassFlagsLive(prog)...)
	for _, v := range configOverridesLive(prog) {
		args = append(args, "-c", hookExeRe.ReplaceAllLiteralString(v, `command="`+agentBin+` session-status `))
	}
	return args
}

// configOverridesLive / bypassFlagsLive mirror the Tier 1 helpers; duplicated because
// the two files sit behind different build tags.
func configOverridesLive(prog string) []string {
	var out []string
	for i := 0; ; {
		j := strings.Index(prog[i:], "-c '")
		if j < 0 {
			return out
		}
		k := i + j + len("-c '")
		var sb strings.Builder
		for k < len(prog) {
			if prog[k] == '\'' {
				if strings.HasPrefix(prog[k:], `'\''`) {
					sb.WriteByte('\'')
					k += 4
					continue
				}
				break
			}
			sb.WriteByte(prog[k])
			k++
		}
		out = append(out, sb.String())
		i = k + 1
	}
}

func bypassFlagsLive(prog string) []string {
	var out []string
	for _, f := range strings.Fields(prog) {
		if strings.HasPrefix(f, "--dangerously") {
			out = append(out, f)
		}
	}
	return out
}

// logTurnCost reports what a turn actually cost, read out of the rollout with
// production's own tokenUsage parser (so the job log carries the real number rather than
// an estimate — and the parser gets exercised in passing). Best-effort: silent if the
// rollout has no token_count yet.
func logTurnCost(t *testing.T, label, cxID string) {
	t.Helper()
	p := rolloutPath(cxID)
	if p == "" {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var ev struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(lines[i]), &ev) != nil || ev.Type != "event_msg" {
			continue
		}
		if in, out, read, _, ok := tokenUsage(ev.Payload); ok {
			t.Logf("MEASURED COST [%s]: total=%d tokens (fresh_in=%d cached_read=%d out=%d)",
				label, in+read+out, in, read, out)
			return
		}
	}
}

func waitStatus(slot, want string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if st, ok := status.Read(slot); ok && st.State == want {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// ---- 1 + 2: Stop hook -> idle / rollout lifecycle ---------------------------------

// TestLiveDriftCodexStopHookAndRollout runs ONE real turn through production's own
// launch (hooks included) and checks the two completion signals the CLI route depends
// on. They share a turn deliberately: each is ~5.3k tokens, and both are observable
// from the same completed turn.
//
//	Stop hook  -> status "idle"                     (the state the Console reads)
//	rollout    -> task_started / task_complete      (WireLive's independent self-heal)
//
// Both go through production code (the real `session-status` subcommand, the real
// latestRolloutLifecycle), so a codex change to hook delivery or rollout event names
// fails here rather than silently stranding sessions on "in progress".
func TestLiveDriftCodexStopHookAndRollout(t *testing.T) {
	bin := liveCodexBin(t)
	agentBin := buildAgentBin(t) // before liveHome: needs the real module cache
	liveHome(t)

	work := t.TempDir()
	m := session.Meta{Name: "live-drift", Dir: work, Kind: session.KindCodex}
	slot := session.UUID(m.Dir, m.Name)

	args := append(prodArgs(t, slot, agentBin), "exec", "--skip-git-repo-check", "reply with exactly: pong")
	cmd := exec.Command(bin, args...)
	cmd.Dir = work
	started := time.Now()
	out, err := cmd.CombinedOutput()
	if err != nil {
		failAuthAware(t, "codex exec", err, string(out))
	}
	if mm := tokensUsedRe.FindStringSubmatch(string(out)); mm != nil {
		t.Logf("MEASURED COST [exec, codex's own accounting]: %s tokens", mm[1])
	}

	// 1. Stop hook -> idle. The hook is the CLI route's only completion signal.
	if !waitStatus(slot, "idle", 20*time.Second) {
		st, ok := status.Read(slot)
		t.Fatalf("status = %+v (present=%v), want State=idle.\n"+
			"The Stop hook did not reach production's session-status writer, so a finished "+
			"codex session would stay \"in progress\" in the Console forever.\ncodex output:\n%s", st, ok, out)
	}

	// The same hooks capture codex's own session id (it has no --session-id flag);
	// everything rollout-based hangs off it.
	cxID := sids.Read(slot)
	if cxID == "" {
		t.Fatalf("no codex session id captured — the hook payload no longer carries session_id, " +
			"so resume/fork and every rollout probe (transcript, questions, self-heal) break")
	}

	logTurnCost(t, "stop-hook+rollout", cxID)

	// 2. rollout lifecycle. rolloutCompletedAfter is what WireLive uses to heal a missed Stop.
	path := rolloutPath(cxID)
	if path == "" {
		t.Fatalf("rollout for %s not found under $HOME/.codex/sessions — the layout or naming changed", cxID)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state, at := latestRolloutLifecycle(strings.Split(string(b), "\n"))
	if state != "task_complete" {
		t.Fatalf("latestRolloutLifecycle = %q, want \"task_complete\".\n"+
			"codex renamed/dropped its task_started|task_complete event_msg payloads; "+
			"WireLive can no longer self-heal a missed Stop hook.\nrollout: %s", state, path)
	}
	if at.IsZero() || at.Before(started.Add(-time.Minute)) {
		t.Fatalf("task_complete timestamp %v is missing/stale (turn started %v) — "+
			"rolloutCompletedAfter compares against the working timestamp and would misfire", at, started)
	}
	if !rolloutCompletedAfter(m, started) {
		t.Fatalf("rolloutCompletedAfter = false for a turn that just completed — the self-heal path is broken")
	}
	t.Logf("ok: Stop hook -> idle, rollout task_complete at %s", at.Format(time.RFC3339))
}

// ---- 3: request_user_input (best-effort) -----------------------------------------

// TestLiveDriftCodexPendingQuestion checks the question path end to end: the model must
// actually call request_user_input, which is **not deterministic** — so a model that
// simply answers instead of asking SKIPS rather than fails (best-effort, non-blocking).
//
// One outcome is NOT tolerated: codex refusing the tool ("unavailable in … mode"). That
// is the exact regression f03fbf8 fixed (the Default-mode opt-in silently lapsing), and
// because an unknown -c key is ignored without complaint, a feature rename upstream
// would reintroduce it invisibly. That case fails loudly.
func TestLiveDriftCodexPendingQuestion(t *testing.T) {
	bin := liveCodexBin(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skipf("tmux not on PATH: %v", err)
	}
	agentBin := buildAgentBin(t) // before liveHome: needs the real module cache
	liveHome(t)

	work := t.TempDir()
	m := session.Meta{Name: fmt.Sprintf("live-drift-q-%d", os.Getpid()), Dir: work, Kind: session.KindCodex}
	slot := session.UUID(m.Dir, m.Name)

	// Production's BuildLaunch pre-accepts codex's per-directory trust gate before it
	// ever reaches tmux; buildProgram alone does not. Without this the TUI parks on
	// "Do you trust the contents of this directory?" and never runs the turn — which
	// this test would otherwise misread as "the model chose not to ask".
	ensureFolderTrusted(work)

	// The TUI route, not exec: request_user_input needs an interactive session to park
	// on. The prompt is a positional arg because send-keys text is unreliable on some
	// codex builds (measured).
	prompt := "Use the request_user_input tool right now to ask me whether I prefer " +
		"option A or option B. Do not answer yourself; ask me."
	args := prodArgs(t, slot, agentBin)
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, session.ShellQuote(a))
	}
	// A tmux server of its own, holding the pane under the name the Agent gives it:
	// PendingQuestionID counts only a question asked since that pane's session was created,
	// and asks the server AF_TMUX_SOCKET names.
	sock := fmt.Sprintf("af-live-drift-q-%d", os.Getpid())
	t.Setenv("AF_TMUX_SOCKET", sock)
	tmux := func(args ...string) *exec.Cmd { return exec.Command("tmux", append([]string{"-L", sock}, args...)...) }
	tn := session.TmuxName(m.Name)
	launch := fmt.Sprintf("env HOME=%s %s %s %s", os.Getenv("HOME"), bin,
		strings.Join(quoted, " "), session.ShellQuote(prompt))
	if out, err := tmux("new-session", "-d", "-s", tn,
		"-x", "200", "-y", "50", "-c", work, launch).CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, out)
	}
	defer func() { _ = tmux("kill-server").Run() }()

	pane := func() string {
		out, _ := tmux("capture-pane", "-p", "-t", tn).Output()
		return string(out)
	}

	// Poll production's own probe — the one WireLive calls to light "question pending".
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if id := PendingQuestionID(m); id != "" {
			t.Logf("ok: request_user_input pending, call id %s (HasPendingQuestion=%v)", id, HasPendingQuestion(m))
			logTurnCost(t, "question", sids.Read(slot))
			return
		}
		s := pane()
		// A skip must mean "the model chose not to ask" and nothing else. If the TUI is
		// parked on a gate, the turn never ran, and silently skipping would report false
		// confidence in a path that was never exercised.
		if strings.Contains(s, "Do you trust") {
			t.Fatalf("codex is parked on the directory-trust gate — production's "+
				"ensureFolderTrusted no longer satisfies it (its config.toml format or the gate "+
				"itself changed). Every codex TUI session would stall at launch.\n%s", lastLines(s, 8))
		}
		if strings.Contains(s, "Sign in with ChatGPT") || strings.Contains(s, "Provide your own API key") {
			t.Fatalf("codex is showing its login screen — the credential did not take effect "+
				"(expired/rotated token, or a changed auth.json format).\n%s", lastLines(s, 8))
		}
		if strings.Contains(s, "request_user_input tool is unavailable") ||
			(strings.Contains(s, "unavailable in") && strings.Contains(s, "mode")) {
			t.Fatalf("codex refused request_user_input:\n%s\n\n"+
				"=> The Default-mode opt-in (-c features.…=true from buildProgram) is no longer "+
				"taking effect, so the CLI route's \"question pending\" state can never light. This is the "+
				"regression f0c74e9 fixed; an unknown -c key is ignored silently, so suspect a "+
				"feature rename upstream (Tier 1's TestDriftCodexFeatureFlagsKnown should also be red).",
				strings.TrimSpace(s))
		}
		time.Sleep(500 * time.Millisecond)
	}
	// Non-blocking by design: the model chose not to ask.
	t.Skipf("best-effort: the model did not call request_user_input within the window "+
		"(no refusal seen, so the opt-in itself looks fine). Pane tail:\n%s", lastLines(pane(), 6))
}

func lastLines(s string, n int) string {
	ln := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ln) > n {
		ln = ln[len(ln)-n:]
	}
	return strings.Join(ln, "\n")
}

// ---- 4: managed turn/started, turn/completed ---------------------------------------

// TestLiveDriftCodexManagedTurnNotifications drives the REAL managed driver (supervisor
// -> app-server -> thread/start -> turn/start) and asserts the status transitions that
// production derives purely from the turn notifications:
//
//	turn/started   -> status "working"
//	turn/completed -> status "idle"   + TurnCompleted event
//
// Going through the driver (rather than a raw RPC client) is the point: driver_test's
// mock server supplies these method names itself, so it can never notice a rename. Here
// the names come from the real binary — if codex renames them, status never moves.
func TestLiveDriftCodexManagedTurnNotifications(t *testing.T) {
	liveCodexBin(t)
	liveHome(t)

	// A private port: the live fleet's own app-server owns the default (:7798) on this
	// host and must not be disturbed.
	addr := fmt.Sprintf("ws://127.0.0.1:%d", freePort(t))
	t.Setenv(appServerAddrEnv, addr)
	defer Serve().Shutdown()

	work := t.TempDir()
	m := session.Meta{Name: "live-drift-mgd", Dir: work, Kind: session.KindCodex, Driver: session.DriverManaged}
	slot := session.UUID(m.Dir, m.Name)

	h, err := NewDriver().(interface {
		Resume(session.Meta) (agents.ThreadHandle, error)
	}).Resume(m)
	if err != nil {
		failAuthAware(t, "managed Resume (thread/start)", err, err.Error())
	}

	// The docs/log/30 report seam: main wires recordSessionNotification here, and a managed
	// turn's completion is what consumes the arm. Capture it from the real
	// turn/completed rather than a mock, so a codex rename that stops driving the
	// transition also surfaces as "reports stopped arriving".
	notified := make(chan [2]string, 8)
	agents.SetStateNotifier(func(sid, previous, state, excerpt string) {
		notified <- [2]string{previous, state}
	})
	defer agents.SetStateNotifier(nil)

	// turn/started is transient (it lasts only as long as the turn), so watch for it
	// from before the send rather than sampling after.
	sawWorking := make(chan struct{})
	go func() {
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			if st, ok := status.Read(slot); ok && st.State == "working" {
				close(sawWorking)
				return
			}
			select {
			case <-sawWorking:
				return
			default:
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	if err := h.Send(agents.TurnInput{Prompt: "reply with exactly: pong"}); err != nil {
		failAuthAware(t, "managed Send (turn/start)", err, err.Error())
	}

	var completed bool
	deadline := time.After(120 * time.Second)
	for !completed {
		select {
		case ev := <-h.Events():
			switch ev.TurnState {
			case agents.TurnCompleted:
				completed = true
			case agents.TurnFailed:
				t.Fatalf("managed turn failed (turn/completed status=failed). If this is an auth " +
					"expiry, re-issue the credential per the message in liveHome.")
			}
		case <-deadline:
			t.Fatalf("no TurnCompleted event within the window — codex's turn/completed notification " +
				"never arrived (or its threadId/turn payload changed shape), so managed sessions " +
				"would hang on \"in progress\" with no completion.")
		}
	}

	select {
	case <-sawWorking:
		t.Log("ok: turn/started -> status working")
	default:
		t.Error("status never became \"working\": codex's turn/started notification did not reach " +
			"dispatchNotification (renamed, or its threadId/turn.id payload changed) — the Console " +
			"would show no \"in progress\" and no stop button while the turn runs")
	}
	if !waitStatus(slot, "idle", 20*time.Second) {
		st, _ := status.Read(slot)
		t.Fatalf("status = %+v after completion, want idle — turn/completed no longer persists idle", st)
	}
	// Did the completion reach the report seam? managed has no hooks, so once this breaks a
	// finished turn sends no session report at all (docs/log/30). The notification is
	// asynchronous, so that it never blocks readLoop, hence the wait here.
	var reported bool
	for wait := time.After(10 * time.Second); !reported; {
		select {
		case tr := <-notified:
			reported = tr[1] == "idle"
		case <-wait:
			goto checked
		}
	}
checked:
	if !reported {
		t.Error("the completion never reached the state-notification seam: a managed session's " +
			"turn/completed is not going through agents.MarkTurnEnd — the completion report to the " +
			"operator (docs/log/30) is never sent")
	} else {
		t.Log("ok: turn/completed -> notified the report seam (recordSessionNotification)")
	}
	logTurnCost(t, "managed", sids.Read(slot))
	t.Log("ok: turn/completed -> status idle + TurnCompleted event")
}

// TestLiveDriftCodexManagedQuestion has a model of each kind ask the person, and answers through
// the driver: one that sends the server request and one that uses request_user_input_async, whose
// question, sleep and reply envelope no schema or mock settles. The async one is answered while the
// turn sleeps, and after the turn ended on a handle that read the question back from the thread, as
// a restarted Agent does.
//
// Cost: 4 turns (see this file's header for the measured range).
func TestLiveDriftCodexManagedQuestion(t *testing.T) {
	liveCodexBin(t)
	liveHome(t)
	prev := RememberLaunchDefaults
	RememberLaunchDefaults = func() bool { return true } // a local run borrows the real config.toml
	defer func() { RememberLaunchDefaults = prev }()
	t.Setenv(appServerAddrEnv, fmt.Sprintf("ws://127.0.0.1:%d", freePort(t)))
	defer Serve().Shutdown()

	const ask = "Ask me one question with your user-question tool: pick a letter, options \"Letter A\" and \"Letter B\". "
	const wait = ask + "Then wait for my answer (if the tool returns before I answer, call your sleep tool for 10 minutes; " +
		"do not end your turn). When it arrives, reply with just: GOT <the option>."
	const end = ask + "Then end your turn right away without waiting. When my answer arrives later, reply with just: GOT <the option>."
	var wg sync.WaitGroup
	for _, tc := range []struct {
		name, model, prompt string
		async, ended        bool
	}{
		{"live-ask-sync", "gpt-5.6-luna", wait, false, false},
		{"live-ask-asleep", "gpt-6-luna", wait, true, false},
		{"live-ask-ended", "gpt-6-luna", end, true, true},
	} {
		m := session.Meta{Name: tc.name, Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged, Model: tc.model, Effort: "low"}
		dropTestHandle(t, m.Name)
		wg.Go(func() {
			fail := func(what string, err error) { t.Errorf("%s: %s: %v", tc.name, what, err) }
			th, err := managedDriver{}.Resume(m)
			if err != nil {
				fail("resume", err)
				return
			}
			h := th.(*threadHandle)
			defer func() { _, _ = h.client.call("thread/delete", map[string]any{"threadId": h.tid}, 10*time.Second) }()
			until := func(what string, ok func() bool) bool {
				for deadline := time.Now().Add(80 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
					if ok() {
						return true
					}
				}
				fail(what, errors.New("not seen in time"))
				return false
			}
			if err := h.Send(agents.TurnInput{Prompt: tc.prompt}); err != nil {
				fail("send", err)
				return
			}
			if !until("question", h.hasQuestion) {
				return
			}
			if got := h.asyncQuestionID() != ""; got != tc.async {
				t.Errorf("%s: async question = %v, want %v: %s asks another way now", tc.name, got, tc.async, tc.model)
			}
			if st := ManagedQuestionState(m); st != "question" {
				t.Errorf("%s: state = %q", tc.name, st)
			}
			if tc.ended {
				if !until("turn end", func() bool { return !h.Busy() }) {
					return
				}
				handlesMu.Lock()
				delete(handles, m.Name)
				handlesMu.Unlock()
				if th, err = (managedDriver{}).Resume(m); err != nil {
					fail("resume again", err)
					return
				}
				h = th.(*threadHandle)
			}
			snap, _ := h.Snapshot()
			if snap.Interaction == nil || len(snap.Interaction.Questions) != 1 || len(snap.Interaction.Questions[0].Options) < 2 {
				t.Errorf("%s: interaction = %+v", tc.name, snap.Interaction)
				return
			}
			if err := h.Respond(pick(snap.Interaction.ID, 1)); err != nil {
				fail("respond", err)
				return
			}
			answered := time.Now()
			said := func() bool {
				td, _ := agentImpl{}.Transcript(m)
				n := len(td.Turns)
				return n > 0 && strings.Contains(td.Turns[n-1].Text, "GOT") && strings.Contains(td.Turns[n-1].Text, "Letter B")
			}
			if until("the answer in the model's reply", said) {
				t.Logf("ok: %s: the model had the answer after %.1fs", tc.name, time.Since(answered).Seconds())
			}
			until("turn end", func() bool { return !h.Busy() && !h.hasQuestion() })
		})
	}
	wg.Wait()
}

// ---- 5: forking at a past message (docs/log/55) — lastTurnId is inclusive ---------------

// TestLiveDriftCodexForkAtLastTurn is the one claim about codex that only a real run can
// settle: `thread/fork`'s lastTurnId is **inclusive**, so branching "before the user's Nth
// prompt" means sending the (N-1)th turn id. ResolveForkAt does that translation, and an
// off-by-one there is invisible in the mirror — the branch just quietly carries the very
// prompt the user wanted to retake.
//
// The mock in fork_at_test.go can only prove we SENT lastTurnId; the schema's word
// "inclusive" is documentation, not behaviour. This drives two real turns, branches at the
// second, and counts what the fork actually got.
//
// Cost: 2 turns (see this file's header for the measured range).
func TestLiveDriftCodexForkAtLastTurn(t *testing.T) {
	liveCodexBin(t)
	liveHome(t)

	addr := fmt.Sprintf("ws://127.0.0.1:%d", freePort(t))
	t.Setenv(appServerAddrEnv, addr)
	defer Serve().Shutdown()

	work := t.TempDir()
	m := session.Meta{Name: "live-drift-forkat", Dir: work, Kind: session.KindCodex, Driver: session.DriverManaged}
	slot := session.UUID(m.Dir, m.Name)

	h, err := NewDriver().(interface {
		Resume(session.Meta) (agents.ThreadHandle, error)
	}).Resume(m)
	if err != nil {
		failAuthAware(t, "managed Resume (thread/start)", err, err.Error())
	}
	liveDriftTurn(t, h, "reply with exactly: ALPHA")
	liveDriftTurn(t, h, "reply with exactly: BETA")

	srcTid := sids.Read(slot)
	if srcTid == "" {
		t.Fatal("no codex thread id recorded for the slot")
	}
	logTurnCost(t, "fork-at source", srcTid)

	// The anchor the Console would send: the SECOND user turn's AnchorID, straight off the
	// real rollout (so a change in how codex records turn ids fails here too).
	td, _ := readTranscript(m)
	var userAnchors []string
	for _, tn := range td.Turns {
		if tn.Role == "user" && tn.AnchorID != "" {
			userAnchors = append(userAnchors, tn.AnchorID)
		}
	}
	if len(userAnchors) < 2 {
		t.Fatalf("transcript has %d anchored user turns after 2 turns — turn ids are no longer "+
			"recoverable from the rollout, so the mirror can't offer \"fork from here\"", len(userAnchors))
	}
	first, second := userAnchors[0], userAnchors[len(userAnchors)-1]
	if first == second {
		t.Fatalf("both user turns share turn id %s — task_started no longer delimits turns", first)
	}
	resolved, err := (agentImpl{}).ResolveForkAt(m, agents.ForkPoint{Anchor: second})
	if err != nil {
		t.Fatalf("ResolveForkAt(%s): %v", second, err)
	}
	if resolved != first {
		t.Fatalf("ResolveForkAt returned %s, want the PREVIOUS turn %s", resolved, first)
	}

	cl, err := newAppClient(addr)
	if err != nil {
		t.Fatalf("app client: %v", err)
	}
	defer cl.close()
	go cl.readLoop()

	st, err := threadFork(cl, srcTid, work, resolved, "")
	if err != nil {
		t.Fatalf("threadFork(lastTurnId=%s): %v", resolved, err)
	}
	if st.threadID == "" {
		t.Fatal("fork returned no thread id")
	}

	// What the fork actually carries. thread/read populates turns on demand, so this needs
	// no further model spend.
	got := liveThreadTurnIDs(t, cl, st.threadID)
	src := liveThreadTurnIDs(t, cl, srcTid)
	if len(src) != 2 {
		t.Fatalf("source thread has %d turns, want 2 (setup did not produce what this test assumes)", len(src))
	}
	if len(got) != 1 {
		t.Fatalf("fork carries %d turns, want 1: lastTurnId is not inclusive-through-that-turn anymore. "+
			"ResolveForkAt's -1 translation (docs/log/55 §55.3) is now wrong in the other direction — "+
			"branches would carry the prompt the user meant to retake. src=%v fork=%v", len(got), src, got)
	}
	if got[0] != resolved {
		t.Errorf("fork kept turn %s, want %s (the turn we forked through)", got[0], resolved)
	}

	// thread/read resolves a paginated base even when the local rollout has
	// no messages of its own. The mirror must see that same boundary.
	fork := session.Meta{Name: "live-drift-child", Dir: work, Kind: session.KindCodex, Driver: session.DriverManaged}
	RememberSid(session.UUID(work, fork.Name), st.threadID)
	mirror, _ := readTranscript(fork)
	var prompts []string
	for _, turn := range mirror.Turns {
		if turn.Role == "user" && turn.AnchorID != "" {
			prompts = append(prompts, turn.AnchorID)
		}
	}
	if len(prompts) != 1 || prompts[0] != resolved {
		t.Fatalf("fork mirror anchors = %v, want %v from thread/read", prompts, got)
	}
}

// liveDriftTurn sends one prompt and waits for the driver's completion event.
func liveDriftTurn(t *testing.T, h agents.ThreadHandle, prompt string) {
	t.Helper()
	if err := h.Send(agents.TurnInput{Prompt: prompt}); err != nil {
		failAuthAware(t, "managed Send (turn/start)", err, err.Error())
	}
	deadline := time.After(180 * time.Second)
	for {
		select {
		case ev := <-h.Events():
			switch ev.TurnState {
			case agents.TurnCompleted:
				return
			case agents.TurnFailed:
				t.Fatalf("turn failed for prompt %q", prompt)
			}
		case <-deadline:
			t.Fatalf("no completion for prompt %q", prompt)
		}
	}
}

// liveThreadTurnIDs reads a thread's turn ids via thread/read (includeTurns).
func liveThreadTurnIDs(t *testing.T, cl *appClient, tid string) []string {
	t.Helper()
	res, err := cl.call("thread/read", map[string]any{"threadId": tid, "includeTurns": true}, 30*time.Second)
	if err != nil {
		t.Fatalf("thread/read %s: %v", tid, err)
	}
	var out struct {
		Thread struct {
			Turns []struct {
				ID string `json:"id"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatalf("thread/read %s payload: %v", tid, err)
	}
	ids := make([]string, 0, len(out.Thread.Turns))
	for _, tn := range out.Thread.Turns {
		ids = append(ids, tn.ID)
	}
	return ids
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// TestLiveDriftCodexThreadMCPConfigAppliesOnResume measures a resume into the daemon that
// still holds the thread — the shape an Agent restart that adopts the daemon takes. A managed
// session's MCP child learns which session it serves from the thread config (docs/log/27
// §9.3.1), and a thread has no rollout to resume until a real turn has started, which Tier 1
// cannot buy.
//
// Resuming with a DIFFERENT value than the thread started with is what makes this
// conclusive: codex answers a loaded thread as it is, so the new value must NOT appear. The
// session keeps its name anyway, because the driver always resumes with the name it started
// with. The resume into a REPLACED daemon, which does apply the config, is
// TestLiveDriftCodexThreadMCPConfigAppliesOnColdResume.
func TestLiveDriftCodexThreadMCPConfigAppliesOnResume(t *testing.T) {
	liveCodexBin(t)
	liveHome(t)

	addr := fmt.Sprintf("ws://127.0.0.1:%d", freePort(t))
	t.Setenv(appServerAddrEnv, addr)
	defer Serve().Shutdown()

	probes := t.TempDir()
	work := t.TempDir()
	m := session.Meta{Name: "live-drift-mcpid", Dir: work, Kind: session.KindCodex, Driver: session.DriverManaged}

	// The registry reads the user's encrypted store; substitute a probe that records
	// the AF_SESSION_NAME it was spawned with, under the af builtin's identity so it
	// travels the production stamping path.
	old := sessionMCPDefs
	sessionMCPDefs = func() ([]mcpreg.ServerDef, error) {
		return []mcpreg.ServerDef{{
			ID: mcpreg.BuiltinAF, Name: mcpreg.BuiltinAF, Origin: mcpreg.OriginBuiltin,
			Transport: mcpreg.TransportStdio, Command: "/bin/sh",
			// Records and EXITS. A probe that lingers would leave a live MCP child
			// across the resume, and "no new spawn" would then be ambiguous: config
			// ignored, or connection reused? With no child alive at resume time, a
			// missing marker can only mean the config was not applied.
			Args: []string{"-c",
				`printf '%s' "${AF_SESSION_NAME-<unset>}" > "` + probes + `/$AF_SESSION_NAME"`},
			Enabled: true,
		}}, nil
	}
	t.Cleanup(func() { sessionMCPDefs = old })

	h, err := NewDriver().(interface {
		Resume(session.Meta) (agents.ThreadHandle, error)
	}).Resume(m)
	if err != nil {
		failAuthAware(t, "managed Resume (thread/start)", err, err.Error())
	}
	if got := liveWaitProbe(t, filepath.Join(probes, m.Name)); got != m.Name {
		t.Fatalf("thread/start probe read %q, want the session name %q", got, m.Name)
	}

	// One real turn: this is what gives the thread a rollout, and it is the whole
	// reason this measurement is Tier 2.
	liveDriftTurn(t, h, "reply with exactly: pong")
	tid := sids.Read(session.UUID(m.Dir, m.Name))
	if tid == "" {
		t.Fatal("no codex thread id recorded for the slot")
	}
	logTurnCost(t, "mcp-identity resume", tid)

	cl, err := newAppClient(addr)
	if err != nil {
		t.Fatalf("app client: %v", err)
	}
	defer cl.close()
	go cl.readLoop()

	// Resume with a DIFFERENTLY NAMED server. The name is what makes the answer
	// unambiguous: the inventory reported for the thread says whether resume applied
	// the map at all, independently of whether it spawns the child eagerly.
	const resumed = "live-drift-mcpid-2"
	const resumeServer = "af_resume_probe"
	sessionMCPDefs = func() ([]mcpreg.ServerDef, error) {
		return []mcpreg.ServerDef{{
			ID: mcpreg.BuiltinAF, Name: resumeServer, Origin: mcpreg.OriginBuiltin,
			Transport: mcpreg.TransportStdio, Command: "/bin/sh",
			Args: []string{"-c",
				`printf '%s' "${AF_SESSION_NAME-<unset>}" > "` + probes + `/$AF_SESSION_NAME"`},
			Enabled: true,
		}}, nil
	}
	if _, err := threadResume(cl, tid, work, resumed); err != nil {
		t.Fatalf("threadResume(%s): %v", tid, err)
	}

	// Measured on 0.147.0 and 0.156.1: a loaded thread keeps the configuration it started
	// with. codex-rs thread_resume_inner returns a running thread before it reads the
	// request's config at all.
	for i := 0; i < 40; i++ {
		if liveThreadMCPNames(t, cl, tid)[resumeServer] {
			t.Fatalf("resuming a LOADED thread now applies config.mcp_servers (%q appeared for %s). "+
				"Harmless for the session name (the driver resumes with the same one), but the "+
				"record in docs/log/117 no longer holds: re-measure and flip this assertion.", resumeServer, tid)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(probes, resumed)); err == nil {
		t.Fatalf("a child was spawned for the resumed thread after all — the inventory and the " +
			"spawn disagree, so this measurement is not reading what it thinks it is")
	}
	t.Logf("resuming a loaded thread ignores config.mcp_servers: it keeps the configuration it " +
		"was STARTED with, which carries the same session name")

	// Free follow-up while a resumed thread is in hand: can the settings channel carry
	// what resume drops? Informational — a failure here is not a contract break, it is
	// the answer to "is there a fix".
	_, err = cl.call("thread/settings/update", map[string]any{
		"threadId": tid,
		"config":   map[string]any{"mcp_servers": map[string]any{resumeServer: map[string]any{"command": "/bin/true"}}},
	}, 10*time.Second)
	switch {
	case err != nil:
		t.Logf("thread/settings/update rejects mcp_servers (%v) — no repair channel there", err)
	case liveThreadMCPNames(t, cl, tid)[resumeServer]:
		t.Logf("FIX AVAILABLE: thread/settings/update DOES apply mcp_servers — the driver can " +
			"re-assert the af entry after resume, the same way it re-asserts the bypass policies")
	default:
		t.Logf("thread/settings/update accepted mcp_servers but nothing changed — no repair channel")
	}
}

// TestLiveDriftCodexThreadMCPConfigAppliesOnColdResume measures the case the test above
// cannot: a thread resumed into a REPLACED daemon, where it is not loaded. The same-daemon
// resume returns the running thread as it was started, so its answer says nothing about a
// resume that has to rebuild the thread from its rollout — the shape every managed session
// takes after a daemon crash or Restart, and the one that loses AF_SESSION_NAME if the config
// is ignored there too.
func TestLiveDriftCodexThreadMCPConfigAppliesOnColdResume(t *testing.T) {
	liveCodexBin(t)
	liveHome(t)

	addr := fmt.Sprintf("ws://127.0.0.1:%d", freePort(t))
	t.Setenv(appServerAddrEnv, addr)
	defer Serve().Shutdown()

	probes := t.TempDir()
	work := t.TempDir()
	m := session.Meta{Name: "live-drift-cold", Dir: work, Kind: session.KindCodex, Driver: session.DriverManaged}
	probeDef := func(server string) []mcpreg.ServerDef {
		return []mcpreg.ServerDef{{
			ID: mcpreg.BuiltinAF, Name: server, Origin: mcpreg.OriginBuiltin,
			Transport: mcpreg.TransportStdio, Command: "/bin/sh",
			Args: []string{"-c",
				`printf '%s' "${AF_SESSION_NAME-<unset>}" > "` + probes + `/$AF_SESSION_NAME"`},
			Enabled: true,
		}}
	}
	old := sessionMCPDefs
	sessionMCPDefs = func() ([]mcpreg.ServerDef, error) { return probeDef(mcpreg.BuiltinAF), nil }
	t.Cleanup(func() { sessionMCPDefs = old })

	h, err := NewDriver().(interface {
		Resume(session.Meta) (agents.ThreadHandle, error)
	}).Resume(m)
	if err != nil {
		failAuthAware(t, "managed Resume (thread/start)", err, err.Error())
	}
	if got := liveWaitProbe(t, filepath.Join(probes, m.Name)); got != m.Name {
		t.Fatalf("thread/start probe read %q, want %q", got, m.Name)
	}
	liveDriftTurn(t, h, "reply with exactly: pong")
	tid := sids.Read(session.UUID(m.Dir, m.Name))
	if tid == "" {
		t.Fatal("no codex thread id recorded for the slot")
	}
	logTurnCost(t, "mcp-identity cold resume", tid)

	// Replace the daemon: the new generation has never loaded tid.
	Serve().Shutdown()
	if healthy(addr) {
		t.Fatalf("daemon at %s still answers after Shutdown", addr)
	}
	// Shutdown clears the address; without it Ensure would start on the shared default port.
	t.Setenv(appServerAddrEnv, addr)
	if _, _, err := Serve().Ensure(); err != nil {
		t.Fatalf("Ensure (new daemon): %v", err)
	}
	cl, err := newAppClient(addr)
	if err != nil {
		t.Fatalf("app client: %v", err)
	}
	defer cl.close()
	go cl.readLoop()

	// A different server name and session name than the start used: the isolated HOME's
	// config.toml has no MCP servers, so either can only come from this resume's config.
	const resumed = "live-drift-cold-2"
	const resumeServer = "af_cold_probe"
	sessionMCPDefs = func() ([]mcpreg.ServerDef, error) { return probeDef(resumeServer), nil }
	if _, err := threadResume(cl, tid, work, resumed); err != nil {
		t.Fatalf("threadResume(%s) into the new daemon: %v", tid, err)
	}
	var inInventory bool
	for i := 0; i < 40 && !inInventory; i++ {
		inInventory = liveThreadMCPNames(t, cl, tid)[resumeServer]
		time.Sleep(250 * time.Millisecond)
	}
	b, probeErr := os.ReadFile(filepath.Join(probes, resumed))
	t.Logf("cold resume: inventory has %q = %v; probe %q (err %v)", resumeServer, inInventory, b, probeErr)
	if !inInventory {
		t.Fatalf("cold thread/resume did NOT apply config.mcp_servers: a managed session resumed " +
			"into a replaced daemon loses AF_SESSION_NAME (docs/log/117)")
	}
	if probeErr == nil && string(b) != resumed {
		t.Fatalf("resumed probe read %q, want %q", b, resumed)
	}
}

// liveThreadMCPNames reports the MCP inventory codex attributes to a thread.
func liveThreadMCPNames(t *testing.T, cl *appClient, tid string) map[string]bool {
	t.Helper()
	res, err := cl.call("mcpServerStatus/list", map[string]any{"threadId": tid}, 10*time.Second)
	if err != nil {
		return map[string]bool{}
	}
	var body struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if json.Unmarshal(res, &body) != nil {
		return map[string]bool{}
	}
	out := map[string]bool{}
	for _, s := range body.Data {
		out[s.Name] = true
	}
	return out
}

func liveWaitProbe(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("MCP probe %s never ran", path)
	return ""
}
