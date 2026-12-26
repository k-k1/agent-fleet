package opencode

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var signedInConns = []map[string]any{{"type": "credential", "id": "cred_1", "label": "acme"}}

// heldFixture is a Zen-only member whose account the fake daemon reports, with the stored
// opencode key given ("" for none). Background refreshes are counted, not run, so the test decides
// when the next reading lands.
func heldFixture(t *testing.T, key string) (d *fakeDaemon, refreshes *int) {
	t.Helper()
	d = newFakeDaemon(t)
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	noteDaemonStart(stampNow(), nil, int(genSnap.Load())) // account readings are recorded for this life
	useIsolationPolicy(t, zenOnlyPolicy)
	stubUsagePref(t, UsageZen)
	keys := map[string]string{}
	if key != "" {
		keys[opencodeKeyEnv] = key
	}
	storedKeysAre(t, keys, true)
	oldView, oldRefresh := credentialView, refreshOAuthAsync
	refreshes = new(int)
	t.Cleanup(func() { credentialView, refreshOAuthAsync = oldView, oldRefresh })
	credentialView = func(read func() oauthState) (map[string]string, string, oauthState, *secrets.CustomAPIConn) {
		return keys, UsageZen, read(), nil
	}
	refreshOAuthAsync = func() { *refreshes++ }
	stream := accountStreamUp()
	t.Cleanup(func() { accountStreamDown(stream) })
	return d, refreshes
}

// ageAccountView makes the last reading older than its TTL, as a pause between two messages does.
func ageAccountView() {
	oauthMu.Lock()
	oauthAt = time.Now().Add(-oauthStatusTTL - time.Second)
	at := oauthAt
	oauthMu.Unlock()
	heldMu.Lock()
	heldAt = at
	heldMu.Unlock()
}

// accountEvents counts the account observations recorded for the ledger.
func accountEvents() (n int) {
	evs, _ := readBindEvents()
	for _, e := range evs {
		if e.Kind == evAccount {
			n++
		}
	}
	return n
}

func waitHeld(t *testing.T, what string, ok func(oauthState) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		heldMu.Lock()
		st := heldAccount
		heldMu.Unlock()
		if ok(st) {
			return
		}
	}
	t.Fatalf("%s: the held account never got there", what)
}

// #7068: a reading of an unchanged account that merely expired, or that is being taken again,
// still answers for input to a live session. A launch still needs a current one, and an account
// that signed in is another route from the reading that saw it on.
func TestExpiredAccountReadingAnswersForALiveSession(t *testing.T) {
	d, refreshes := heldFixture(t, "")
	a := agentImpl{}
	byDefault := session.Meta{Kind: session.KindOpencode, Driver: session.DriverManaged}
	named := byDefault
	named.Model = "opencode/big-pickle"
	live := func(when string, wantNamed, wantDefault routes.Launch) {
		t.Helper()
		if got := a.ResolveLiveLaunch(named, freeLaunch); got != wantNamed {
			t.Errorf("%s: a named free model resolves to %+v, want %+v", when, got, wantNamed)
		}
		if got := a.ResolveLiveLaunch(byDefault, freeLaunch); got != wantDefault {
			t.Errorf("%s: no model named resolves to %+v, want %+v", when, got, wantDefault)
		}
	}
	none := routes.Launch{}

	live("before any reading", none, none)
	oauthStatus()
	live("a current reading", freeLaunch, freeLaunch)

	ageAccountView()
	*refreshes = 0
	live("an expired reading", freeLaunch, freeLaunch)
	if *refreshes == 0 {
		t.Error("an expired reading started no refresh, so an unreported change would never be seen")
	}
	if l := a.ResolveLaunch(named); l != none || a.HoldsDefaultLaunch(byDefault, freeLaunch) {
		t.Errorf("a launch was judged on an expired reading: %+v", l)
	}
	oauthMu.Lock() // a refresh in flight holds it over the daemon call
	live("a refresh in flight", freeLaunch, freeLaunch)
	oauthMu.Unlock()

	// A sign-in: unknown from the moment it is known about, the account's route once read.
	d.setConns(signedInConns)
	invalidateOAuthStatus()
	live("a sign-in not read yet", none, none)
	oauthStatus()
	account := routes.Launch{Route: routes.RouteOpencodeAccount, Binding: accountBinding("cred_1")}
	live("signed in", account, none)

	// One nobody reported is seen by the refresh the expired reading starts.
	d.setConns(nil)
	ageAccountView()
	live("an unreported sign-out, before the refresh", account, none)
	oauthStatus()
	live("an unreported sign-out, after the refresh", freeLaunch, freeLaunch)
}

// #7068: with a stored key under a Zen-only policy the pin differs between "signed out" and
// "unknown", so the generation must follow the account, never the age of its reading. Both the
// check at Ensure and the publication of a new daemon are covered.
func TestExpiredAccountReadingLeavesTheServeAlone(t *testing.T) {
	d, _ := heldFixture(t, "oc-key")
	unread := credentialGen()
	oauthStatus()
	gen := credentialGen()
	if gen == unread {
		t.Fatal("control: the generation does not depend on the account here, so the test proves nothing")
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	s := &Supervisor{up: true, cmd: cmd, credGen: gen}
	admit := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.policyAdmitLocked(serveAddr())
	}

	ageAccountView()
	if err := admit(); err != nil {
		t.Errorf("an expired reading made the serve stale: %v", err)
	}
	s.readAccountAfterPublish()
	if oauthCached().known {
		t.Error("a new daemon's life began with the reading of the one before it still current")
	}
	if got := credentialGen(); got != gen {
		t.Error("publishing a daemon changed its own generation")
	}

	d.setConns(signedInConns)
	oauthStatus()
	if credentialGen() == gen {
		t.Error("an account that signed in left the generation as it was")
	}
	s.securing = true // the refusal is what is asserted; no restart is run on this process
	if err := admit(); !errors.Is(err, ErrServeUnverified) {
		t.Errorf("a serve pinned for a signed-out account was admitted: %v", err)
	}
}

// The same start after an idle stop: no daemon ran to report a change, so no process is ever
// started on the old reading. The first one is pinned as if the account might be signed in and
// reads it; when that opens the provider, a second one pinned on the reading is what gets
// published. A daemon that does not tell in time, its request hanging included, is published on the
// cautious pin.
func TestAServeStartedOnAnExpiredReadingReadsTheAccountFirst(t *testing.T) {
	const signedIn = `[{"type":"credential","id":"cred_1"}]`
	for name, tc := range map[string]struct {
		conns  string // what the new daemon reports; "" for an account it never tells
		spawns int
		opened bool // the published pin opens the opencode provider
	}{
		"unchanged":               {"[]", 2, true},
		"signed in while stopped": {signedIn, 1, false},
		"the request hangs":       {"", 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			heldFixture(t, "oc-key")
			if err := secrets.Update(func(s *secrets.Data) error { // the start's gate reads the store itself
				s.Opencode = map[string]string{opencodeKeyEnv: "oc-key"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			useMajor(t, 2)
			t.Setenv(standaloneEnv, "")
			t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
			oldWait := startAccountWait
			t.Cleanup(func() { startAccountWait = oldWait })
			if tc.conns == "" {
				startAccountWait = 300 * time.Millisecond
			}
			oauthStatus()
			ageAccountView()

			dir := t.TempDir()
			pins, running := filepath.Join(dir, "pins"), filepath.Join(dir, "running")
			bin := t.TempDir()
			script := "#!/bin/sh\necho \"$" + routeConfigKey + "\" >> " + pins + "\n: > " + running + "\nexec sleep 30\n"
			if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := os.Stat(running); err != nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == eventURL(""):
					w.WriteHeader(http.StatusNotFound)
				case r.URL.Path != "/api/integration/opencode":
					_, _ = w.Write([]byte(`{"version":"2.0.28"}`))
				case tc.conns == "":
					<-release
				default:
					_ = os.Remove(running) // the next process has to come up for itself
					_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":` + tc.conns + `}}`))
				}
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			t.Setenv(serveAddrEnv, srv.URL)
			oauthProbe = func() (string, bool) { // newFakeDaemon restores it
				_, err := os.Stat(running)
				return srv.URL, err == nil
			}

			s := &Supervisor{firstReading: func() {}}
			t.Cleanup(s.Shutdown)
			recorded := accountEvents()
			start := time.Now()
			if _, _, err := s.Ensure(); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("the start took %v", d)
			}
			b, err := os.ReadFile(pins)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) != tc.spawns {
				t.Fatalf("%d processes were started, want %d:\n%s", len(lines), tc.spawns, b)
			}
			if strings.Contains(lines[0], `"opencode"`) {
				t.Errorf("the first process was pinned on the old reading: %s", lines[0])
			}
			if got := strings.Contains(lines[len(lines)-1], `"opencode"`); got != tc.opened {
				t.Errorf("the published pin opens opencode = %v, want %v: %s", got, tc.opened, lines[len(lines)-1])
			}
			if s.credGen != credentialGen() {
				t.Error("the published daemon is stale at once")
			}
			// A start event is stamped with its spawn, so an account line written before it would read
			// as a clock that went back.
			if n := accountEvents(); n != recorded {
				t.Errorf("reading an unpublished daemon wrote %d account events", n-recorded)
			}
		})
	}
}

// The serve's own events report a sign-in or sign-out made past the Agent: the held account is
// dropped on the spot and read again. Another integration's credential is not it.
func TestCredentialEventDropsTheHeldAccount(t *testing.T) {
	d, _ := heldFixture(t, "")
	oauthStatus()
	d.setConns(signedInConns)
	epoch := startReading().epoch
	handleServeEvent([]byte(`{"type":"credential.updated","data":{"integrationID":"github","credentialID":"c"}}`))
	if startReading().epoch != epoch {
		t.Error("another integration's credential dropped the account")
	}
	for _, ev := range []string{
		`{"type":"credential.updated","data":{"integrationID":"opencode","credentialID":"cred_1"}}`,
		`{"type":"credential.switched","data":{"integrationID":"opencode","credentialID":null}}`,
	} {
		oauthMu.Lock() // the re-read cannot run yet, and the handler must not wait for it
		handleServeEvent([]byte(ev))
		heldMu.Lock()
		known := heldAccount.known
		heldMu.Unlock()
		oauthMu.Unlock()
		if known {
			t.Errorf("%s: the account was still held", ev)
		}
		waitHeld(t, ev, func(st oauthState) bool { return st.connected })
	}
}

// From the moment a change is reported, neither the current view a launch counts nor the held one
// answers with the old account, and a reading that was under way then brings neither back.
func TestAReadingFromBeforeAChangeIsNoEvidence(t *testing.T) {
	heldFixture(t, "")
	named := session.Meta{Kind: session.KindOpencode, Driver: session.DriverManaged, Model: "opencode/x"}
	check := func(when string, want routes.Launch) {
		t.Helper()
		if l := (agentImpl{}).ResolveLaunch(named); l != want {
			t.Errorf("%s: a launch resolves to %+v, want %+v", when, l, want)
		}
		if l := (agentImpl{}).ResolveLiveLaunch(named, freeLaunch); l != want {
			t.Errorf("%s: live input resolves to %+v, want %+v", when, l, want)
		}
	}
	oauthStatus()
	check("control: a current reading", freeLaunch)
	dropHeldAccount() // what the event handler does before it returns
	check("a change just reported", routes.Launch{})

	asked, answer := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(asked)
		<-answer
		_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":[{"type":"credential","id":"cred_1"}]}}`))
	}))
	t.Cleanup(srv.Close)
	oauthProbe = func() (string, bool) { return srv.URL, true } // newFakeDaemon restores it
	done := make(chan struct{})
	go func() { defer close(done); oauthStatus() }()
	<-asked
	recorded := accountEvents()
	dropHeldAccount()
	close(answer)
	<-done
	if accountEvents() != recorded {
		t.Error("a reading the account changed under was recorded as evidence")
	}
	check("a reading that began before the change", routes.Launch{})
}

// An expired reading answers only while its refresh can still land: past heldGrace without one the
// account is unknown, for live input and for the generation, until a reading succeeds.
func TestAnExpiredReadingThatCannotBeRenewedStopsAnswering(t *testing.T) {
	heldFixture(t, "oc-key")
	unknown := credentialGen()
	oauthStatus()
	gen := credentialGen()
	ageAccountView()
	for range 2 {
		if !oauthHeld().known || credentialGen() != gen {
			t.Fatal("an expired reading did not answer while its refresh was pending")
		}
	}
	heldMu.Lock()
	heldAsked = heldAsked.Add(-heldGrace)
	heldMu.Unlock()
	if oauthHeld().known || credentialGen() != unknown {
		t.Error("an expired reading still answers although no refresh landed")
	}
	oauthStatus()
	if !oauthHeld().known || credentialGen() != gen {
		t.Error("a new reading does not answer again")
	}
}

// Events are not replayed, so after a break in the stream an expired reading no longer answers for
// live input, however pending the read that follows the reconnect is; the serve's generation stays.
// A reading taken on the new stream answers again.
func TestABrokenEventStreamEndsTheHeldReadingForLiveInput(t *testing.T) {
	heldFixture(t, "")
	named := session.Meta{Kind: session.KindOpencode, Driver: session.DriverManaged, Model: "opencode/x"}
	live := func() routes.Launch { return (agentImpl{}).ResolveLiveLaunch(named, freeLaunch) }
	oauthStatus()
	gen := credentialGen()

	release, asked := make(chan struct{}), make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/integration/opencode" {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-release
			_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":[]}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	oauthProbe = func() (string, bool) { return srv.URL, true } // newFakeDaemon restores it
	s := &Supervisor{}
	ended := make(chan struct{})
	go func() { defer close(ended); _ = s.streamEvents(srv.URL, s.Generation()) }()
	<-asked // the new stream is up, and its account read hangs
	if live() != freeLaunch {
		t.Error("a reading still within its lifetime was refused")
	}
	ageAccountView()
	for range 2 {
		if l := live(); l != (routes.Launch{}) {
			t.Errorf("an expired reading from before the break answers: %+v", l)
		}
	}
	if credentialGen() != gen {
		t.Error("a break in the stream made the serve look stale")
	}
	close(release)
	heldNow := func() (uint64, uint64) { heldMu.Lock(); defer heldMu.Unlock(); return heldSeen, heldStream }
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if seen, stream := heldNow(); seen == stream {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the reading of the new stream never landed")
		}
	}
	ageAccountView()
	if live() != freeLaunch {
		t.Error("an expired reading taken on the connected stream does not answer")
	}
	srv.CloseClientConnections()
	<-ended
	if live() != (routes.Launch{}) {
		t.Error("an expired reading answers while no stream is connected")
	}
	reconcileInflight.Wait()
}
