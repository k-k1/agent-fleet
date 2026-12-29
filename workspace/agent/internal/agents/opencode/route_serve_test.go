package opencode

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// fakeRouteServeEnv makes the test binary a stand-in for `opencode serve` (TestMain): it answers
// /api/info as an opencode 2 server only with the password from its environment, holds
// /api/event open, and writes its environment to $AF_TEST_ROUTE_SERVE_LOG.
const fakeRouteServeEnv = "AF_TEST_FAKE_ROUTE_SERVE"

func runFakeRouteServe() {
	port := ""
	for i, a := range os.Args {
		if a == "--port" && i+1 < len(os.Args) {
			port = os.Args[i+1]
		}
	}
	if f := os.Getenv("AF_TEST_ROUTE_SERVE_LOG"); f != "" {
		_ = os.WriteFile(f, []byte(strings.Join(os.Environ(), "\n")), 0o600)
	}
	pw := os.Getenv("OPENCODE_SERVER_PASSWORD")
	mux := http.NewServeMux()
	auth := func(r *http.Request) bool {
		u, p, ok := r.BasicAuth()
		return ok && u == serveUser && p == pw
	}
	mux.HandleFunc("/api/info", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"version":"2.2.6","pid":%d}`, os.Getpid())
	})
	mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	// As opencode does: say why on stderr and exit with a failure (a taken port, mostly).
	fmt.Fprintln(os.Stderr, "stand-in route server:", http.ListenAndServe("127.0.0.1:"+port, mux))
	os.Exit(1)
}

// withStderr is a start error with the server's stderr, which Error() leaves out.
func withStderr(err error) string {
	return fmt.Sprintf("%v; its stderr: %q", err, agents.StartErrStderr(err))
}

// takenPort is a loopback port another listener holds until the test ends.
func takenPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// useRoutePorts replaces freeLoopbackPort for the test; pick gets the number of the call, from 1.
// It returns the count of calls so far.
func useRoutePorts(t *testing.T, pick func(call int) (string, error)) *int {
	t.Helper()
	calls := new(int)
	old := freeLoopbackPort
	freeLoopbackPort = func() (string, error) { *calls++; return pick(*calls) }
	t.Cleanup(func() { freeLoopbackPort = old })
	return calls
}

// useFakeRouteServe puts an `opencode` on PATH that runs the stand-in, and returns the file its
// environment is written to.
func useFakeRouteServe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "env")
	script := "#!/bin/sh\nexec env " + fakeRouteServeEnv + "=1 AF_TEST_ROUTE_SERVE_LOG=" + log + " " + exe + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func managedBedrockMeta(t *testing.T, name string) session.Meta {
	t.Helper()
	m := bedrockMeta(t, name)
	m.Driver = session.DriverManaged
	return m
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// A Managed session on the route gets a server of its own: the route's bearer and inline config,
// the session's identity, none of the workspace's provider keys or the shared-server marker; it is
// the gateway's caller root while it runs, its password reaches it and no other host, and a stop
// leaves no process and no root behind.
func TestRouteServeIsTheSessionsOwn(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	log := useFakeRouteServe(t)
	withGateway(t, &fakeGateway{})
	// A provider key the workspace stores, which must not reach this server even when the Agent's
	// own environment carries it, and whatever the usage preference (off: the shared server gets
	// no key at all, so its key list names none to drop).
	prevPref := UsagePref
	UsagePref = func() string { return UsageOff }
	t.Cleanup(func() { UsagePref = prevPref })
	if err := secrets.Update(func(d *secrets.Data) error {
		d.Opencode = map[string]string{"ANTHROPIC_API_KEY": "workspace-key"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "workspace-key")
	t.Setenv(opencodeKeyEnv, "zen-key")
	t.Setenv(EngineProviderKeyEnv, "engine-token")
	t.Setenv("AF_ROUTE_ISSUE_TOKEN", "issue-token")
	t.Setenv("AF_ENGINE_ISSUE_TOKEN", "issue-token")
	t.Setenv(sharedServeEnv, "1")
	t.Setenv("OPENCODE_CONFIG_DIR", "/elsewhere")
	// A file under an inherited config root that would widen a pin: the route's server gets
	// XDG_CONFIG_HOME pinned to the HOME root, never reads it, and must not be refused for it.
	foreign := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", foreign)
	if err := os.MkdirAll(filepath.Join(foreign, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "opencode", "opencode.json"), []byte(`{"enabled_providers":["anthropic"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := managedBedrockMeta(t, "oc_route1")

	addr, gen, err := ensureRouteServe(m)
	if err != nil {
		t.Fatalf("ensureRouteServe: %s", withStderr(err))
	}
	t.Cleanup(func() { stopRouteServe(m.Name, "test") })
	if addr == serveAddr() || gen <= 0 {
		t.Fatalf("addr %q gen %d: not a private server", addr, gen)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(b), "\n")
	for _, want := range []string{"AWS_BEARER_TOKEN_BEDROCK=" + testBearer, "AF_SESSION_NAME=" + m.Name, "OPENCODE_SERVER_USERNAME=" + serveUser} {
		if !slices.Contains(env, want) {
			t.Errorf("server environment lacks %s", want)
		}
	}
	for _, prefix := range []string{routeConfigKey + "=", "AWS_REGION=", "AF_WORK_DIR="} {
		if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, prefix) }) {
			t.Errorf("server environment lacks %s…", prefix)
		}
	}
	for _, banned := range []string{"ANTHROPIC_API_KEY=", opencodeKeyEnv + "=", EngineProviderKeyEnv + "=",
		"AF_ROUTE_ISSUE_TOKEN=", "AF_ENGINE_ISSUE_TOKEN=", sharedServeEnv + "=", "OPENCODE_CONFIG_DIR=", "AF_SESSION_SID="} {
		if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, banned) }) {
			t.Errorf("server environment carries %s", banned)
		}
	}

	roots := agents.RuntimeRoots(m.Name)
	if len(roots) != 1 || !alive(roots[0]) {
		t.Fatalf("runtime roots = %v, want the live server process", roots)
	}
	if got := agents.RuntimeRoots("someone_else"); len(got) != 0 {
		t.Fatalf("another session has roots %v", got)
	}
	if !healthy(addr) {
		t.Fatal("the server's own password did not reach it")
	}
	if p := passwordFor(mustURL(t, "http://127.0.0.1:1/")); p != "" {
		t.Fatal("a route server's password went to another host")
	}
	if got := routeServeGen(addr); got != gen {
		t.Fatalf("routeServeGen = %d, want %d", got, gen)
	}

	// A second ensure keeps the running server.
	if addr2, gen2, err := ensureRouteServe(m); err != nil || addr2 != addr || gen2 != gen {
		t.Fatalf("second ensure = %q %d %v, want the same server", addr2, gen2, err)
	}

	g := agents.CurrentRouteGateway().(*fakeGateway)
	stopRouteServe(m.Name, "test")
	if g.revokedCount() == 0 {
		t.Fatal("a stopped server's route token was not ended")
	}
	if alive(roots[0]) {
		t.Fatal("the server outlived its stop")
	}
	if got := agents.RuntimeRoots(m.Name); len(got) != 0 {
		t.Fatalf("roots after stop = %v", got)
	}
	if routeServeGen(addr) != -1 {
		t.Fatal("a stopped server still has a generation")
	}
}

// A server that dies on its own is forgotten, and the next ensure starts a new one. The kernel may
// hand the replacement the port the dead server freed, so "replaced" is judged by the registered
// server, its process and its generation, never by a different address.
func TestRouteServeIsReplacedAfterItDies(t *testing.T) {
	for _, tc := range []struct {
		name      string
		samePort  bool
		sessionID string
	}{
		{"any port", false, "oc_route2"},
		{"same port as the dead server", true, "oc_route2b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedHome(t)
			useMajor(t, 2)
			useFakeRouteServe(t)
			g := &fakeGateway{}
			withGateway(t, g)
			m := managedBedrockMeta(t, tc.sessionID)
			addr, gen, err := ensureRouteServe(m)
			if err != nil {
				t.Fatal(withStderr(err))
			}
			t.Cleanup(func() { stopRouteServe(m.Name, "test") })
			rs := routeServeOf(m.Name)
			oldPid := rs.cmd.Process.Pid
			// A handle on it, so the death is a crash of a running session and not a start's leftover.
			h := &threadHandle{name: m.Name, routed: true, alive: true, addr: addr, events: make(chan agents.Event, 64)}
			handlesMu.Lock()
			handles[m.Name] = h
			handlesMu.Unlock()
			t.Cleanup(func() { forgetHandle(m.Name, h) })
			_ = rs.cmd.Process.Kill()
			select {
			case <-rs.done:
			case <-time.After(5 * time.Second):
				t.Fatal("the dead server was not reaped")
			}
			if routeServeOf(m.Name) != nil || len(agents.RuntimeRoots(m.Name)) != 0 {
				t.Fatal("a dead server is still registered")
			}
			deadline := time.Now().Add(5 * time.Second)
			for g.revokedCount() == 0 && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if g.revokedCount() == 0 {
				t.Fatal("a dead server's route token was not ended")
			}
			if tc.samePort {
				_, port, _ := strings.Cut(strings.TrimPrefix(addr, "http://"), ":")
				old := freeLoopbackPort
				freeLoopbackPort = func() (string, error) { return port, nil }
				t.Cleanup(func() { freeLoopbackPort = old })
			}
			addr2, gen2, err := ensureRouteServe(m)
			if err != nil {
				t.Fatal(withStderr(err))
			}
			if tc.samePort && addr2 != addr {
				t.Fatalf("test setup: replacement at %q, want the dead server's %q", addr2, addr)
			}
			rs2 := routeServeOf(m.Name)
			if rs2 == nil || rs2 == rs || rs2.addr != addr2 || rs2.gen != gen2 {
				t.Fatalf("registered server %+v is not a new one at %q gen %d", rs2, addr2, gen2)
			}
			if gen2 <= gen {
				t.Fatalf("replacement gen %d, after gen %d", gen2, gen)
			}
			if rs2.cmd.Process.Pid == oldPid {
				t.Fatalf("replacement is the old process %d", oldPid)
			}
			if alive(oldPid) {
				t.Fatalf("the dead server's process %d is still alive", oldPid)
			}
			if !healthy(addr2) {
				t.Fatal("the replacement does not answer")
			}
		})
	}
}

// A server that never answers is killed and leaves nothing registered.
func TestRouteServeThatNeverAnswersLeavesNothing(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	bin := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\necho $$ > "+pidFile+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	g := &fakeGateway{}
	withGateway(t, g)
	old := routeServeStartTimeout
	routeServeStartTimeout = time.Second
	t.Cleanup(func() { routeServeStartTimeout = old })
	m := managedBedrockMeta(t, "oc_route3")
	_, _, err := ensureRouteServe(m)
	if err == nil {
		t.Fatal("a server that never answered was accepted")
	}
	if errors.Is(err, errRouteServeExited) || !strings.Contains(err.Error(), "did not start in time") {
		t.Fatalf("a server that was still running is reported as %q", err)
	}
	if routeServeOf(m.Name) != nil {
		t.Fatal("a failed server is still registered")
	}
	if g.revokedCount() == 0 {
		t.Fatal("a failed start kept its route token")
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	fmt.Sscan(strings.TrimSpace(string(b)), &pid)
	if pid == 0 || alive(pid) {
		t.Fatalf("the failed server (pid %d) is still running", pid)
	}
}

// Another process can take the port between its choice and the server's bind. The server then
// exits, and the start goes on with another port, another password and the same bearer.
func TestRouteServeStartsOnAnotherPortWhenItsPortIsTaken(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	log := useFakeRouteServe(t)
	g := &fakeGateway{}
	withGateway(t, g)
	taken, free := takenPort(t), freeLoopbackPort
	var firstPassword string
	m := managedBedrockMeta(t, "oc_route13")
	calls := useRoutePorts(t, func(call int) (string, error) {
		if call == 1 {
			return taken, nil
		}
		b, _ := os.ReadFile(log) // the first process's environment
		firstPassword = passwordIn(string(b))
		return free()
	})
	addr, _, err := ensureRouteServe(m)
	if err != nil {
		t.Fatal(withStderr(err))
	}
	t.Cleanup(func() { stopRouteServe(m.Name, "test") })
	if *calls != 2 || strings.HasSuffix(addr, ":"+taken) || !healthy(addr) {
		t.Fatalf("server at %q after %d port choices, want a second port that answers", addr, *calls)
	}
	if rs := routeServeOf(m.Name); rs == nil || rs.addr != addr {
		t.Fatalf("registered server %+v, want the one at %q", rs, addr)
	} else if firstPassword == "" || rs.password == firstPassword {
		t.Fatal("the second attempt reuses the password whoever holds the first port was sent")
	}
	if len(g.loopback) != 1 || g.revokedCount() != 0 {
		t.Fatalf("%d bearers issued, %d ended; want the first one still in use", len(g.loopback), g.revokedCount())
	}
}

// A server that exits every time is given up after a bounded number of attempts, and the error
// says that it exited, with its stderr, not that it was slow.
func TestRouteServeThatKeepsExitingIsGivenUp(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	useFakeRouteServe(t)
	g := &fakeGateway{}
	withGateway(t, g)
	taken := takenPort(t)
	calls := useRoutePorts(t, func(int) (string, error) { return taken, nil })
	m := managedBedrockMeta(t, "oc_route14")
	_, _, err := ensureRouteServe(m)
	if !errors.Is(err, errRouteServeExited) || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("err = %v, want the early exit and its status", err)
	}
	if got := agents.StartErrStderr(err); !strings.Contains(got, "address already in use") {
		t.Fatalf("stderr in the error = %q, want the bind error", got)
	}
	if *calls != routeServeStartAttempts {
		t.Fatalf("%d attempts, want %d", *calls, routeServeStartAttempts)
	}
	if routeServeOf(m.Name) != nil {
		t.Fatal("a failed server is still registered")
	}
	if g.revokedCount() == 0 {
		t.Fatal("a failed start kept its route token")
	}
}

// All attempts of one start share its deadline: the waits of several do not add up.
func TestRouteServeAttemptsShareTheDeadline(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\nsleep 2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	withGateway(t, &fakeGateway{})
	old := routeServeStartTimeout
	routeServeStartTimeout = 3 * time.Second
	t.Cleanup(func() { routeServeStartTimeout = old })
	free := freeLoopbackPort
	calls := useRoutePorts(t, func(int) (string, error) { return free() })
	// The second process would exit by itself after the deadline, so it is stopped there instead.
	if _, _, err := ensureRouteServe(managedBedrockMeta(t, "oc_route15")); err == nil || errors.Is(err, errRouteServeExited) {
		t.Fatalf("err = %v, want the start's own deadline to end the second attempt", err)
	}
	if *calls != 2 {
		t.Fatalf("%d attempts of 2 s each within 3 s, want 2", *calls)
	}
}

// The workspace's stop can begin between two attempts: the next one is refused.
func TestRouteServeIsNotRetriedAfterShutdown(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	useFakeRouteServe(t)
	g := &fakeGateway{}
	withGateway(t, g)
	t.Cleanup(func() {
		routeServes.mu.Lock()
		routeServes.closed = false
		routeServes.mu.Unlock()
	})
	taken, free := takenPort(t), freeLoopbackPort
	calls := useRoutePorts(t, func(call int) (string, error) {
		if call == 1 {
			return taken, nil
		}
		routeServes.mu.Lock()
		routeServes.closed = true
		routeServes.mu.Unlock()
		return free()
	})
	m := managedBedrockMeta(t, "oc_route16")
	if _, _, err := ensureRouteServe(m); err == nil {
		stopRouteServe(m.Name, "test")
		t.Fatal("a server started after the shutdown began")
	}
	if *calls != 2 || routeServeOf(m.Name) != nil || g.revokedCount() == 0 {
		t.Fatalf("%d port choices, registered %v, %d bearers ended", *calls, routeServeOf(m.Name), g.revokedCount())
	}
}

// passwordIn is the server password in an environment written one variable per line.
func passwordIn(env string) string {
	for _, kv := range strings.Split(env, "\n") {
		if v, ok := strings.CutPrefix(kv, "OPENCODE_SERVER_PASSWORD="); ok {
			return v
		}
	}
	return ""
}

// The route's refusals stop the start before any process: a session without a route, and one the
// gateway refuses.
func TestRouteServeRefusesBeforeStarting(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	log := useFakeRouteServe(t)
	m := managedBedrockMeta(t, "oc_route4")
	m.Route = nil
	if _, _, err := ensureRouteServe(m); err == nil {
		t.Fatal("a session without a route got a route server")
	}
	withGateway(t, &fakeGateway{refuse: &agents.RouteRefusal{Status: 403, Code: "route_connection_forbidden", Message: "no"}})
	if _, _, err := ensureRouteServe(managedBedrockMeta(t, "oc_route5")); err == nil {
		t.Fatal("a refused route got a server")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a server was started for a refused route")
	}
}

// The shared daemon's demand and its handle lists leave the routed sessions out: they do not keep
// it up, and its death or drain is not theirs.
func TestSharedServeLeavesRoutedHandlesOut(t *testing.T) {
	handlesMu.Lock()
	saved := handles
	handles = map[string]*threadHandle{
		"plain":  {name: "plain", alive: true},
		"routed": {name: "routed", routed: true, alive: true},
	}
	handlesMu.Unlock()
	t.Cleanup(func() {
		handlesMu.Lock()
		handles = saved
		handlesMu.Unlock()
	})
	stubTerminalSlots(t, func() []session.Meta { return nil })
	// Relative to the plain handle alone: an OAuth flow another test left counts as demand too.
	withRouted := dependents()
	handlesMu.Lock()
	delete(handles, "routed")
	handlesMu.Unlock()
	if plain := dependents(); withRouted != plain {
		t.Fatalf("dependents = %d with the routed session, %d without: it runs on its own server", withRouted, plain)
	}
	handlesMu.Lock()
	handles["routed"] = &threadHandle{name: "routed", routed: true, alive: true}
	handlesMu.Unlock()
	hs := sharedHandles()
	if len(hs) != 1 || hs[0].name != "plain" {
		t.Fatalf("sharedHandles = %v", hs)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A server being stopped while its session's handle stays (the workspace's shutdown) is not a
// server that stopped answering: the handle is not marked lost, so no reconcile starts another.
func TestRouteServeStopIsNoFailure(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	useFakeRouteServe(t)
	withGateway(t, &fakeGateway{})
	m := managedBedrockMeta(t, "oc_route6")
	addr, _, err := ensureRouteServe(m)
	if err != nil {
		t.Fatal(withStderr(err))
	}
	h := &threadHandle{name: m.Name, routed: true, alive: true, addr: addr, events: make(chan agents.Event, 64)}
	handlesMu.Lock()
	handles[m.Name] = h
	handlesMu.Unlock()
	t.Cleanup(func() { forgetHandle(m.Name, h) })
	for i := 0; i < 5; i++ {
		if _, _, err := ensureRouteServe(m); err != nil {
			t.Fatal(withStderr(err))
		}
		time.Sleep(300 * time.Millisecond) // the event stream is up
		stopRouteServe(m.Name, "shutdown")
		time.Sleep(1500 * time.Millisecond) // past the monitor's health probe
		h.mu.Lock()
		lost := !h.alive
		h.mu.Unlock()
		if lost {
			t.Fatalf("round %d: a deliberate stop marked the handle lost", i)
		}
	}
}

// A stop that finds no handle still ends the session's server: a Resume may be starting it.
func TestDropHandleWithoutHandleStopsTheServer(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	useFakeRouteServe(t)
	withGateway(t, &fakeGateway{})
	m := managedBedrockMeta(t, "oc_route7")
	if _, _, err := ensureRouteServe(m); err != nil {
		t.Fatal(withStderr(err))
	}
	t.Cleanup(func() { stopRouteServe(m.Name, "test") })
	before := dropEpochOf(m.Name)
	DropHandle(m.Name)
	if routeServeOf(m.Name) != nil {
		t.Fatal("the server outlived a stop of its session")
	}
	if dropEpochOf(m.Name) == before {
		t.Fatal("the stop was not recorded for a Resume in flight")
	}
}

// A Resume whose conversation cannot be prepared leaves no server behind: a create or fork that
// fails is never listed, so nothing would stop it.
func TestResumeThatFailsStopsItsServer(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	useFakeRouteServe(t)
	withGateway(t, &fakeGateway{})
	m := managedBedrockMeta(t, "oc_route8")
	t.Cleanup(func() {
		stopRouteServe(m.Name, "test")
		DropHandle(m.Name)
	})
	if _, err := (managedDriver{}).resume(m); err == nil {
		t.Fatal("the stand-in has no session API; resume should fail")
	}
	if routeServeOf(m.Name) != nil {
		t.Fatal("a failed resume left its server running")
	}
}

// A start that fails before a process runs (here: an opencode that is not a valid executable) takes back
// the bearer it was issued.
func TestRouteServeStartFailureEndsItsToken(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte{0x7f, 0x45, 0x4c, 0x46, 0}, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	g := &fakeGateway{}
	withGateway(t, g)
	m := managedBedrockMeta(t, "oc_route9")
	free := freeLoopbackPort
	calls := useRoutePorts(t, func(int) (string, error) { return free() })
	_, _, err := ensureRouteServe(m)
	if err == nil {
		stopRouteServe(m.Name, "test")
		t.Fatal("a server that cannot be executed was started")
	}
	if errors.Is(err, errRouteServeExited) || *calls != 1 {
		t.Fatalf("%d attempts, err = %v; another port cannot help a file that does not execute", *calls, err)
	}
	if len(g.loopback) == 0 {
		t.Fatal("the start failed before the route issued a token; the test checks nothing")
	}
	if g.revokedCount() == 0 {
		t.Fatal("a failed start kept its route token")
	}
}

// The cleanup of one Resume ends only the server it used: a later Resume's server is left alone.
func TestStopRouteServeGenSparesAnotherGeneration(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	useFakeRouteServe(t)
	withGateway(t, &fakeGateway{})
	m := managedBedrockMeta(t, "oc_route10")
	_, gen, err := ensureRouteServe(m)
	if err != nil {
		t.Fatal(withStderr(err))
	}
	t.Cleanup(func() { stopRouteServe(m.Name, "test") })
	stopRouteServeGen(m.Name, gen-1, "an older resume failed")
	if routeServeOf(m.Name) == nil {
		t.Fatal("an older generation's cleanup stopped the current server")
	}
	stopRouteServeGen(m.Name, gen, "this resume failed")
	if routeServeOf(m.Name) != nil {
		t.Fatal("the generation's own cleanup left it running")
	}
}

// Once the workspace's graceful stop has begun, no server starts: a reconcile racing it would
// leave one behind.
func TestNoRouteServeStartsAfterShutdown(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	log := useFakeRouteServe(t)
	withGateway(t, &fakeGateway{})
	t.Cleanup(func() {
		routeServes.mu.Lock()
		routeServes.closed = false
		routeServes.mu.Unlock()
	})
	stopAllRouteServes()
	if _, _, err := ensureRouteServe(managedBedrockMeta(t, "oc_route11")); err == nil {
		stopRouteServe("oc_route11", "test")
		t.Fatal("a server started after the shutdown began")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a process was started after the shutdown began")
	}
}

// The stop's check and the start's registration are one step: a start that passed the first check
// before the stop began is refused when it registers, and starts no process.
func TestRouteServeStartRefusedOnceClosed(t *testing.T) {
	isolatedHome(t)
	useMajor(t, 2)
	log := useFakeRouteServe(t)
	g := &fakeGateway{}
	withGateway(t, g)
	routeServes.mu.Lock()
	routeServes.closed = true
	routeServes.mu.Unlock()
	t.Cleanup(func() {
		routeServes.mu.Lock()
		routeServes.closed = false
		routeServes.mu.Unlock()
	})
	m := managedBedrockMeta(t, "oc_route12")
	l := routeServeLock(m.Name)
	l.Lock()
	_, _, err := startRouteServe(m) // past ensureRouteServe's own check
	l.Unlock()
	if err == nil {
		stopRouteServe(m.Name, "test")
		t.Fatal("a start registered after the stop began")
	}
	if routeServeOf(m.Name) != nil {
		t.Fatal("a refused start is registered")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a refused start ran a process")
	}
	if g.revokedCount() == 0 {
		t.Fatal("a refused start kept its route token")
	}
}
