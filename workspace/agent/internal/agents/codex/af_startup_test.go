package codex

// #5803: a managed codex thread must start with af's MCP server, and when that server fails to
// start the driver must say so instead of letting the thread run on without any af_* tool.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// testAFName is af's server name as the tracker reads it: this process's, whatever earlier tests
// left it as. The tracker matches it exactly, so the tests must use the same one.
func testAFName() string { return mcpreg.AFServerName() }

type afFailure struct{ session, server, reason string }

// captureAFFailures replaces the seam sessionx fills and resets the tracker.
func captureAFFailures(t *testing.T) func() []afFailure {
	t.Helper()
	var mu sync.Mutex
	var got []afFailure
	old := AFServerFailed
	AFServerFailed = func(session, server, reason string) {
		mu.Lock()
		got = append(got, afFailure{session, server, reason})
		mu.Unlock()
	}
	resetAFStartup()
	t.Cleanup(func() {
		AFServerFailed = old
		resetAFStartup()
	})
	return func() []afFailure {
		mu.Lock()
		defer mu.Unlock()
		return append([]afFailure(nil), got...)
	}
}

func resetAFStartup() {
	afStartup.mu.Lock()
	afStartup.watch = map[string]*afStartupWatch{}
	afStartup.early = map[string]mcpStartupUpdate{}
	afStartup.earlyOrder = nil
	afStartup.mu.Unlock()
}

// waitAFFailures waits for the hook, which runs on a goroutine of its own.
func waitAFFailures(t *testing.T, got func() []afFailure, n int) []afFailure {
	t.Helper()
	deadline := time.Now().Add(waitBackstop)
	for time.Now().Before(deadline) {
		if g := got(); len(g) >= n {
			return g
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("AFServerFailed called %d times, want %d", len(got()), n)
	return nil
}

func startupNote(tid, name, status, errText string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"threadId": tid, "name": name, "status": status, "error": errText})
	return b
}

func stageManagedLaunch(t *testing.T) (*mockCodexServer, *appClient) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	prev := RememberLaunchDefaults
	RememberLaunchDefaults = func() bool { return true }
	t.Cleanup(func() { RememberLaunchDefaults = prev })
	d := afDef()
	d.Name = testAFName()
	stubSessionMCPDefs(t, []mcpreg.ServerDef{d}, nil)
	return newMockCodexServer(t)
}

func dropTestHandle(t *testing.T, name string) {
	t.Cleanup(func() {
		handlesMu.Lock()
		delete(handles, name)
		handlesMu.Unlock()
	})
}

// The thread the driver starts (or forks) for a managed session carries af's own entry, under the
// name config.toml uses and with the session's name in its env. Without it the thread falls back
// to whatever the file layers hold, and the session cannot name itself to af.
func TestManagedThreadStartsWithTheAFServer(t *testing.T) {
	mock, client := stageManagedLaunch(t)
	mock.mu.Lock()
	mock.threadRPC = func(method string) (map[string]any, string) {
		return map[string]any{"thread": map[string]string{"id": "thr-" + method}}, ""
	}
	mock.mu.Unlock()
	for _, tc := range []struct{ name, method, forkFrom string }{
		{"afstart01", "thread/start", ""},
		{"affork01", "thread/fork", "parent-thread"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			m := session.Meta{Name: tc.name, Dir: t.TempDir(), Kind: session.KindCodex, ForkFrom: tc.forkFrom}
			dropTestHandle(t, m.Name)
			if _, err := (managedDriver{}).resumeThread(m, client, 1); err != nil {
				t.Fatal(err)
			}
			raw, ok := mock.lastCall(tc.method)
			if !ok {
				t.Fatalf("no %s sent", tc.method)
			}
			var p struct {
				Config struct {
					MCPServers map[string]struct {
						Command string            `json:"command"`
						Env     map[string]string `json:"env"`
					} `json:"mcp_servers"`
				} `json:"config"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			af, ok := p.Config.MCPServers[testAFName()]
			if !ok {
				t.Fatalf("%s config.mcp_servers = %v, want the af entry %s: the thread would start without "+
					"af's per-session server (#5803)", tc.method, p.Config.MCPServers, testAFName())
			}
			if af.Command == "" || af.Env["AF_SESSION_NAME"] != m.Name {
				t.Fatalf("af entry = %+v, want a full entry with AF_SESSION_NAME=%s", af, m.Name)
			}
		})
	}
}

// A failure of af's server on a managed thread reaches AFServerFailed once, named by its session,
// with codex's reason on one line.
func TestAFStartupFailureIsReportedOnce(t *testing.T) {
	got := captureAFFailures(t)
	mock, client := stageManagedLaunch(t)
	mock.mu.Lock()
	mock.threadRPC = func(string) (map[string]any, string) {
		return map[string]any{"thread": map[string]string{"id": "thr-fail"}}, ""
	}
	mock.mu.Unlock()
	m := session.Meta{Name: "affail01", Dir: t.TempDir(), Kind: session.KindCodex}
	dropTestHandle(t, m.Name)
	if _, err := (managedDriver{}).resumeThread(m, client, 1); err != nil {
		t.Fatal(err)
	}

	// Through the real connection: the notification is read by readLoop and dispatched.
	mock.notify("mcpServer/startupStatus/updated", map[string]any{
		"threadId": "thr-fail", "name": testAFName(), "status": "failed",
		"error": "MCP client for `" + testAFName() + "` timed out after 30 seconds.\nAdd or adjust `startup_timeout_sec`",
	})
	g := waitAFFailures(t, got, 1)
	if g[0].session != m.Name || g[0].server != testAFName() {
		t.Fatalf("reported %+v, want session %s server %s", g[0], m.Name, testAFName())
	}
	if strings.Contains(g[0].reason, "\n") || !strings.Contains(g[0].reason, "timed out after 30 seconds") {
		t.Fatalf("reason = %q, want codex's error on one line", g[0].reason)
	}

	// The same thread again tells nobody.
	noteMCPStartup(startupNote("thr-fail", testAFName(), "failed", "again"))
	time.Sleep(50 * time.Millisecond)
	if n := len(got()); n != 1 {
		t.Fatalf("AFServerFailed called %d times, want once per thread", n)
	}
}

// Only af's own server failing counts, checked on a thread that has not been told yet (a told
// thread would hide a broken filter behind the once-per-thread rule).
func TestAFStartupIgnoresWhatIsNotAFFailing(t *testing.T) {
	got := captureAFFailures(t)
	shaped := "af_00000000" // af's shape, not af's name: a trusted project's own entry
	if shaped == testAFName() {
		shaped = "af_11111111"
	}
	for _, watched := range []bool{true, false} {
		tid := "thr-quiet-watched"
		if !watched {
			tid = "thr-quiet-early"
		} else {
			watchAFStartup(tid, "afquiet01")
		}
		noteMCPStartup(startupNote(tid, "github", "failed", "a user's server"))
		noteMCPStartup(startupNote(tid, shaped, "failed", "a look-alike"))
		noteMCPStartup(startupNote(tid, testAFName(), "cancelled", "thread shut down"))
		noteMCPStartup(startupNote(tid, testAFName(), "ready", ""))
		noteMCPStartup(startupNote(tid, testAFName(), "starting", ""))
		if !watched {
			watchAFStartup(tid, "afquiet02")
		}
	}
	time.Sleep(50 * time.Millisecond)
	if g := got(); len(g) != 0 {
		t.Fatalf("reported %+v; nothing here is af failing", g)
	}
	// The control: the same thread does report af's own failure.
	noteMCPStartup(startupNote("thr-quiet-watched", testAFName(), "failed", "real"))
	waitAFFailures(t, got, 1)
}

// A server that exits at once can fail before resumeThread has the thread id; the failure waits
// for the watch instead of being lost.
func TestAFStartupFailureBeforeTheWatchIsKept(t *testing.T) {
	got := captureAFFailures(t)
	noteMCPStartup(startupNote("thr-early", testAFName(), "failed", "Broken pipe"))
	if n := len(got()); n != 0 {
		t.Fatalf("told %d times before any session owned the thread", n)
	}
	watchAFStartup("thr-early", "afearly01")
	g := waitAFFailures(t, got, 1)
	if g[0].session != "afearly01" || g[0].reason != "Broken pipe" {
		t.Fatalf("reported %+v", g[0])
	}
	// Watching the same thread again (another Resume) does not repeat it.
	watchAFStartup("thr-early", "afearly01")
	noteMCPStartup(startupNote("thr-early", testAFName(), "failed", "Broken pipe"))
	time.Sleep(50 * time.Millisecond)
	if n := len(got()); n != 1 {
		t.Fatalf("told %d times, want 1", n)
	}
}

// Failures of threads nobody watches are bounded, and a thread whose handle was dropped and that
// is loaded again is a new chance to fail and be told.
func TestAFStartupEarlyFailuresAreBoundedAndForgetReArms(t *testing.T) {
	got := captureAFFailures(t)
	// Other servers failing first, however many, do not crowd out af's failure, and a repeated
	// af failure takes one slot.
	for i := 0; i < 20; i++ {
		noteMCPStartup(startupNote("thr-dup", "other", "failed", "x"))
	}
	noteMCPStartup(startupNote("thr-dup", testAFName(), "failed", "af's"))
	noteMCPStartup(startupNote("thr-dup", testAFName(), "failed", "again"))
	afStartup.mu.Lock()
	dup, kept := len(afStartup.earlyOrder), afStartup.early["thr-dup"]
	afStartup.mu.Unlock()
	if dup != 1 || kept.Name != testAFName() || kept.Error != "af's" {
		t.Fatalf("one thread holds %d order entries and keeps %+v, want 1 and af's first failure", dup, kept)
	}
	watchAFStartup("thr-dup", "afdup01")
	if g := waitAFFailures(t, got, 1); g[0].session != "afdup01" || g[0].reason != "af's" {
		t.Fatalf("reported %+v", g[0])
	}
	for i := 0; i < afStartupEarlyCap+10; i++ {
		noteMCPStartup(startupNote("thr-other-"+string(rune('a'+i%26))+strings.Repeat("x", i), testAFName(), "failed", "x"))
	}
	afStartup.mu.Lock()
	early, order := len(afStartup.early), len(afStartup.earlyOrder)
	afStartup.mu.Unlock()
	if early != afStartupEarlyCap || order != afStartupEarlyCap {
		t.Fatalf("early = %d (order %d), want capped at %d", early, order, afStartupEarlyCap)
	}

	watchAFStartup("thr-again", "afagain01")
	noteMCPStartup(startupNote("thr-again", testAFName(), "failed", "first"))
	waitAFFailures(t, got, 2)
	forgetAFStartup("thr-again")
	watchAFStartup("thr-again", "afagain01")
	noteMCPStartup(startupNote("thr-again", testAFName(), "failed", "second"))
	g := waitAFFailures(t, got, 3)
	if g[2].reason != "second" {
		t.Fatalf("second report = %+v", g[2])
	}
}
