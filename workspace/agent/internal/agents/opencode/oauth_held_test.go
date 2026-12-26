package opencode

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	return d, refreshes
}

// ageAccountView makes the last reading older than its TTL, as a pause between two messages does.
func ageAccountView() {
	oauthMu.Lock()
	oauthAt = time.Now().Add(-oauthStatusTTL - time.Second)
	oauthMu.Unlock()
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

// The same start after an idle stop: the account was read by the daemon before, nobody can read it
// again while none runs, and the pin is built on that reading. The daemon is published and stays
// admitted once its own first reading says the same.
func TestAServeStartedOnAnExpiredReadingIsNotReplaced(t *testing.T) {
	d, _ := heldFixture(t, "oc-key")
	if err := secrets.Update(func(s *secrets.Data) error { // the start's gate reads the store itself
		s.Opencode = map[string]string{opencodeKeyEnv: "oc-key"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	useMajor(t, 2)
	t.Setenv(standaloneEnv, "")
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
	oauthStatus()
	ageAccountView()
	probe := oauthProbe
	t.Cleanup(func() { oauthProbe = probe })
	oauthProbe = func() (string, bool) { return "", false }

	started := filepath.Join(home, "spawned")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\n: > "+started+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(started); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.0.28"}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(serveAddrEnv, srv.URL)

	s := &Supervisor{firstReading: func() {}}
	t.Cleanup(s.Shutdown)
	if _, _, err := s.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	oauthProbe = probe
	oauthStatus()
	if _, _, err := s.Ensure(); err != nil {
		t.Errorf("the daemon was refused once the unchanged account was read: %v", err)
	}
	d.setConns(signedInConns)
	invalidateOAuthStatus()
	oauthStatus()
	if s.credGen == credentialGen() {
		t.Error("control: a signed-in account left the daemon's generation current")
	}
}

// The serve's own events report a sign-in or sign-out made past the Agent: the held account is
// dropped on the spot and read again. Another integration's credential is not it.
func TestCredentialEventDropsTheHeldAccount(t *testing.T) {
	d, _ := heldFixture(t, "")
	oauthStatus()
	d.setConns(signedInConns)
	epoch := heldAccountEpoch()
	handleServeEvent([]byte(`{"type":"credential.updated","data":{"integrationID":"github","credentialID":"c"}}`))
	if heldAccountEpoch() != epoch {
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

// A reading that began before the account changed must not bring the old account back.
func TestAReadingFromBeforeAChangeIsNotHeld(t *testing.T) {
	heldFixture(t, "")
	epoch := heldAccountEpoch()
	dropHeldAccount()
	holdAccount(oauthState{known: true}, epoch)
	if oauthHeld().known {
		t.Error("a reading from before the change is held")
	}
}

// Events are not replayed, so a stream that comes back reads the account again: a credential
// event may have been missed.
func TestAResumedEventStreamReadsTheAccountAgain(t *testing.T) {
	d, _ := heldFixture(t, "")
	oauthStatus()
	d.setConns(signedInConns)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	t.Cleanup(srv.Close)
	s := &Supervisor{}
	_ = s.streamEvents(srv.URL, s.Generation(), true)
	waitHeld(t, "a resumed stream", func(st oauthState) bool { return st.connected })
}
