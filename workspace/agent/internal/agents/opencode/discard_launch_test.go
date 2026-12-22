package opencode

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A launch that was refused or failed before its meta was published leaves its conversation in
// opencode's database and the slot's pointer to it; DiscardUnpublishedLaunch removes both (#6306).

func discardMeta(t *testing.T, name string) session.Meta {
	t.Helper()
	return session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode, Driver: session.DriverManaged}
}

func TestDiscardUnpublishedLaunchDeletesTheSlotsConversation(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discnew")
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_a"] = sharedMetadata(sid, m.Name)
	d.sessions["ses_other"] = sharedMetadata("other", "other")
	sids.Write(sid, "ses_a")
	t.Cleanup(func() { sids.Remove(sid) })

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, left := d.sessions["ses_a"]
	_, other := d.sessions["ses_other"]
	d.mu.Unlock()
	if left || !other {
		t.Errorf("conversation left=%v, another slot's conversation kept=%v", left, other)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer to the deleted conversation stayed: %q", got)
	}
}

// A fork's copy carries its source's tags until the launch names it for its shell, and its claim
// record names it; the source stays.
func TestDiscardUnpublishedLaunchDeletesAForkCopyAndNotItsSource(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discfork")
	m.ForkFrom = "ses_src"
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_src"] = sharedMetadata("srcsid", "srcname")
	d.sessions["ses_copy"] = sharedMetadata("srcsid", "srcname")
	sids.Write(sid, "ses_copy")
	t.Cleanup(func() { sids.Remove(sid) })
	claim := filepath.Join(paths.AgentStateDir(), "opencode-claim", url.PathEscape("ses_copy"))
	if err := os.MkdirAll(filepath.Dir(claim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim, []byte(sid), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, copyLeft := d.sessions["ses_copy"]
	_, srcLeft := d.sessions["ses_src"]
	d.mu.Unlock()
	if copyLeft || !srcLeft {
		t.Errorf("copy left=%v, source kept=%v", copyLeft, srcLeft)
	}
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Errorf("the claim record of the deleted copy stayed: %v", err)
	}
}

func TestDiscardUnpublishedLaunchNeverDeletesTheForkSource(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discsrc")
	m.ForkFrom = "ses_src"
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_src"] = sharedMetadata("srcsid", "srcname")
	sids.Write(sid, "ses_src")
	t.Cleanup(func() { sids.Remove(sid) })

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, srcLeft := d.sessions["ses_src"]
	d.mu.Unlock()
	if !srcLeft {
		t.Error("the source of the fork was deleted")
	}
}

func TestDiscardUnpublishedLaunchWithoutAConversationDoesNothing(t *testing.T) {
	d := newSharedDaemon(t)
	if err := (agentImpl{}).DiscardUnpublishedLaunch(discardMeta(t, "discnone")); err != nil {
		t.Fatal(err)
	}
	if got := d.callsMatching("DELETE"); len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
}

// A conversation that is gone already is not a failure, and the pointer still goes.
func TestDiscardUnpublishedLaunchToleratesAGoneConversation(t *testing.T) {
	newSharedDaemon(t)
	m := discardMeta(t, "discgone")
	sid := session.UUID(m.Dir, m.Name)
	sids.Write(sid, "ses_missing")
	t.Cleanup(func() { sids.Remove(sid) })
	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer stayed: %q", got)
	}
}

// With the serve down the conversation cannot be deleted, and the pointer that names it stays.
func TestDiscardUnpublishedLaunchKeepsThePointerWhenTheServerCannotBeReached(t *testing.T) {
	d := newSharedDaemon(t)
	m := discardMeta(t, "discdown")
	sid := session.UUID(m.Dir, m.Name)
	d.sessions["ses_a"] = sharedMetadata(sid, m.Name)
	sids.Write(sid, "ses_a")
	t.Cleanup(func() { sids.Remove(sid) })
	d.srv.Close()

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err == nil {
		t.Fatal("an unreachable server was reported as a discard")
	}
	if got := sids.Read(sid); got != "ses_a" {
		t.Errorf("the pointer = %q, want it kept", got)
	}
}

// discardCLI puts a stand-in `opencode` on PATH that records its arguments and environment, then
// runs body. It returns the file the arguments are appended to.
func discardCLI(t *testing.T, body string) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\nenv > '" + log + ".env'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return log
}

// routedSlot is a routed Managed slot whose own server is gone, holding conversation ses and the
// claim record of a fork copy.
func routedSlot(t *testing.T, name, ses string) (m session.Meta, sid, claim string) {
	t.Helper()
	m = discardMeta(t, name)
	m.Route = &agents.RouteSelection{Route: "bedrock", Connection: "prof1@eu-west-1"}
	sid = session.UUID(m.Dir, m.Name)
	sids.Write(sid, ses)
	t.Cleanup(func() { sids.Remove(sid) })
	claim = filepath.Join(paths.AgentStateDir(), "opencode-claim", url.PathEscape(ses))
	if err := os.MkdirAll(filepath.Dir(claim), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claim, []byte(sid), 0o600); err != nil {
		t.Fatal(err)
	}
	return m, sid, claim
}

// A routed launch that fails has stopped its server before the discard (#6748), so the
// conversation is deleted through the CLI, without the session's identity or the workspace's keys.
func TestDiscardUnpublishedLaunchDeletesARoutedConversationWithoutItsServer(t *testing.T) {
	d := newSharedDaemon(t)
	log := discardCLI(t, "")
	m, sid, claim := routedSlot(t, "discrouted", "ses_routed")
	dropped := []string{"AF_SESSION_SID", "AF_SESSION_NAME", "AF_WORK_DIR", sharedServeEnv,
		"OPENCODE_SERVER_USERNAME", "OPENCODE_SERVER_PASSWORD", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR",
		"OPENCODE_CLI_CONFIG_CONTENT", opencodeKeyEnv, EngineProviderKeyEnv, "AF_ROUTE_ISSUE_TOKEN",
		"AF_ENGINE_ISSUE_TOKEN"}
	for _, name := range dropped {
		t.Setenv(name, "must-not-pass")
	}
	t.Setenv("AF_TEST_KEPT", "kept")

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(argv)) != "session delete ses_routed --standalone" {
		t.Fatalf("opencode ran %q (%v)", argv, err)
	}
	env, err := os.ReadFile(log + ".env")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(string(env), "\n") {
		k, v, _ := strings.Cut(line, "=")
		got[k] = v
	}
	if got["AF_TEST_KEPT"] != "kept" {
		t.Error("the Agent's environment was not passed on")
	}
	for _, name := range dropped {
		if _, ok := got[name]; ok {
			t.Errorf("the CLI inherited %s", name)
		}
	}
	if calls := d.callsMatching("DELETE"); len(calls) != 0 {
		t.Errorf("the shared serve was asked: %v", calls)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer stayed: %q", got)
	}
	if _, err := os.Stat(claim); !os.IsNotExist(err) {
		t.Errorf("the claim record stayed: %v", err)
	}
}

func TestDiscardUnpublishedLaunchToleratesAGoneRoutedConversation(t *testing.T) {
	newSharedDaemon(t)
	discardCLI(t, `echo "Session not found: ses_routed"; exit 1`)
	m, sid, _ := routedSlot(t, "discroutedgone", "ses_routed")
	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer stayed: %q", got)
	}
}

func TestDiscardUnpublishedLaunchKeepsTheRoutedPointerWhenTheCLIFails(t *testing.T) {
	for name, tc := range map[string]struct{ body, reason string }{
		"failure":                      {`echo "database is locked" >&2; exit 2`, "database is locked"},
		"another conversation is gone": {`echo "Session not found: ses_other"; exit 1`, "ses_other"},
	} {
		t.Run(name, func(t *testing.T) {
			newSharedDaemon(t)
			discardCLI(t, tc.body)
			m, sid, claim := routedSlot(t, "discroutedfail", "ses_routed")
			err := (agentImpl{}).DiscardUnpublishedLaunch(m)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("err = %v, want the CLI's reason", err)
			}
			if got := sids.Read(sid); got != "ses_routed" {
				t.Errorf("the pointer = %q, want it kept", got)
			}
			if _, err := os.Stat(claim); err != nil {
				t.Errorf("the claim record went: %v", err)
			}
		})
	}
}

// A CLI that hangs is ended with everything it started.
func TestDiscardUnpublishedLaunchEndsAHungCLI(t *testing.T) {
	newSharedDaemon(t)
	pidFile := filepath.Join(t.TempDir(), "child")
	discardCLI(t, "sleep 60 &\necho $! > '"+pidFile+"'\nwait")
	m, sid, _ := routedSlot(t, "discroutedhang", "ses_routed")
	old := offlineDeleteTimeout
	offlineDeleteTimeout = 2 * time.Second
	t.Cleanup(func() { offlineDeleteTimeout = old })

	began := time.Now()
	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err == nil {
		t.Fatal("a delete that never finished was reported as done")
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("the discard took %v", took)
	}
	if got := sids.Read(sid); got != "ses_routed" {
		t.Errorf("the pointer = %q, want it kept", got)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	// The killed child may still be a zombie until its new parent reaps it.
	deadline := time.Now().Add(5 * time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil || strings.Contains(string(stat), ") Z ") {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the CLI's child %d is still running", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A routed server that is still up is asked itself; no CLI is started.
func TestDiscardUnpublishedLaunchAsksTheRoutedServerThatIsUp(t *testing.T) {
	newSharedDaemon(t)
	log := discardCLI(t, "")
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deleted = append(deleted, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	m, sid, _ := routedSlot(t, "discroutedup", "ses_routed")
	routeServes.mu.Lock()
	routeServes.byName[m.Name] = &routeServe{name: m.Name, addr: srv.URL, up: true}
	routeServes.mu.Unlock()
	t.Cleanup(func() {
		routeServes.mu.Lock()
		delete(routeServes.byName, m.Name)
		routeServes.mu.Unlock()
	})

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	if strings.Join(deleted, ",") != "DELETE /api/session/ses_routed" {
		t.Errorf("the session's server saw %v", deleted)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("a CLI was started beside the running server: %v", err)
	}
	if got := sids.Read(sid); got != "" {
		t.Errorf("the pointer stayed: %q", got)
	}
}

// A --standalone Terminal slot's server cannot be reached: nothing is deleted, by the API or the
// CLI, the pointer stays for a later cleanup, and that is not reported as a failure.
func TestDiscardUnpublishedLaunchKeepsAStandaloneTerminalSlotsConversation(t *testing.T) {
	d := newSharedDaemon(t)
	log := discardCLI(t, "")
	m := discardMeta(t, "discalone")
	m.Driver = session.DriverTUI
	sid := session.UUID(m.Dir, m.Name)
	markSlotMode(sid, modeStandalone)
	d.sessions["ses_a"] = sharedMetadata(sid, m.Name)
	sids.Write(sid, "ses_a")
	t.Cleanup(func() { sids.Remove(sid); slotModes.Remove(sid) })

	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err != nil {
		t.Fatal(err)
	}
	if got := d.callsMatching("DELETE"); len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("a CLI was started for a standalone slot: %v", err)
	}
	if got := sids.Read(sid); got != "ses_a" {
		t.Errorf("the pointer = %q, want it kept", got)
	}
}

// A server that hangs delays the failed launch's answer by the discard's own bound, not by the
// client's.
func TestDiscardUnpublishedLaunchDoesNotWaitOutAHungServer(t *testing.T) {
	newSharedDaemon(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // before Close, which waits for the handler
	t.Setenv(serveAddrEnv, srv.URL)
	m := discardMeta(t, "dischung")
	sid := session.UUID(m.Dir, m.Name)
	sids.Write(sid, "ses_a")
	t.Cleanup(func() { sids.Remove(sid) })
	old := discardAPITimeout
	discardAPITimeout = 200 * time.Millisecond
	t.Cleanup(func() { discardAPITimeout = old })

	began := time.Now()
	if err := (agentImpl{}).DiscardUnpublishedLaunch(m); err == nil {
		t.Fatal("a delete that was never answered was reported as done")
	}
	if took := time.Since(began); took >= serveClient.Timeout/2 {
		t.Errorf("the discard waited %v", took)
	}
	if got := sids.Read(sid); got != "ses_a" {
		t.Errorf("the pointer = %q, want it kept", got)
	}
}
