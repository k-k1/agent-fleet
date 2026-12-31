package opencode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	stream := accountStreamUp(0)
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
// cautious pin. A card read that overtakes the start's own is the reading the start goes by (#7099),
// and one refused because the account changed under it is taken again.
func TestAServeStartedOnAnExpiredReadingReadsTheAccountFirst(t *testing.T) {
	const signedIn = `[{"type":"credential","id":"cred_1"}]`
	for name, tc := range map[string]struct {
		conns  string // what the new daemon reports; "" for an account it never tells
		spawns int
		opened bool // the published pin opens the opencode provider
		slow   bool // each process needs more than half of the start's time
		// during runs while the start's first read is unanswered, and first is that read's answer,
		// "" for none; the one after it is answered with second, if set, and every later one with conns.
		during func()
		first  string
		second string
	}{
		"unchanged":                           {conns: "[]", spawns: 2, opened: true},
		"signed in while stopped":             {conns: signedIn, spawns: 1},
		"the request hangs":                   {spawns: 1},
		"no time for a second":                {conns: "[]", spawns: 1, slow: true},
		"overtaken by the card's read":        {conns: "[]", spawns: 2, opened: true, during: func() { oauthStatus() }, first: signedIn},
		"the card reads, the request hangs":   {conns: "[]", spawns: 2, opened: true, during: func() { oauthStatus() }},
		"overtaken by a signed-in reading":    {conns: signedIn, spawns: 1, during: func() { oauthStatus() }, first: "[]"},
		"the account changed meanwhile":       {conns: "[]", spawns: 2, opened: true, during: dropHeldAccount, first: signedIn},
		"overtaken by a reading that expired": {conns: "[]", spawns: 2, opened: true, during: func() { oauthStatus(); expireOAuthStatus() }, first: "[]", second: signedIn},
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
			if tc.conns == "" || tc.during != nil && tc.first == "" {
				startAccountWait = 300 * time.Millisecond
			}
			boot := ""
			if tc.slow {
				oldTimeout := serveStartTimeout
				t.Cleanup(func() { serveStartTimeout = oldTimeout })
				serveStartTimeout, boot = 3*time.Second, "sleep 1.6\n"
			}
			oauthStatus()
			ageAccountView()

			dir := t.TempDir()
			pins, running := filepath.Join(dir, "pins"), filepath.Join(dir, "running")
			bin := t.TempDir()
			script := "#!/bin/sh\necho \"$" + routeConfigKey + "\" >> " + pins + "\n" + boot + ": > " + running + "\nexec sleep 30\n"
			if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			release := make(chan struct{})
			var reads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nth := int32(0) // of the account reads
				if r.URL.Path == "/api/integration/opencode" {
					nth = reads.Add(1)
				}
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
				case tc.during != nil && nth == 1:
					tc.during()
					if tc.first == "" {
						_ = os.Remove(running)
						<-release
						return
					}
					_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":` + tc.first + `}}`))
				case tc.second != "" && nth == 2:
					_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":` + tc.second + `}}`))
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
			defer StopServeLoopsForTest()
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
			// With no time for the replacement it is left to the next Ensure.
			if stale := s.credGen != credentialGen(); stale != tc.slow {
				t.Errorf("the published daemon is stale = %v, want %v", stale, tc.slow)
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
	go func() { defer close(ended); _ = s.streamEvents(context.Background(), srv.URL, s.Generation()) }()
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

// blockedAccount serves the account reads of the test one by one: each read reports on asked and is
// answered with what the test sends to the channel it got.
func blockedAccount(t *testing.T) (asked chan chan string) {
	t.Helper()
	asked = make(chan chan string, 4)
	quit := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := make(chan string, 1)
		asked <- answer
		select {
		case conns := <-answer:
			_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":` + conns + `}}`))
		case <-quit:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(quit) })                           // a failed test leaves reads unanswered; Close would wait for them
	oauthProbe = func() (string, bool) { return srv.URL, true } // newFakeDaemon restores it
	return asked
}

// Two reads can be in flight at once. The one that began later decides, whichever lands last, and
// what the read of a new event stream found counts for a launch as well.
func TestTheAccountReadingThatBeganLastDecides(t *testing.T) {
	const out, in = `[]`, `[{"type":"credential","id":"cred_1"}]`
	heldFixture(t, "")
	oauthStatus() // signed out
	asked := blockedAccount(t)

	a := accountStreamUp(0)
	coverAccount(a)
	defer accountStreamDown(a)
	first := <-asked
	expireOAuthStatus()
	done := make(chan struct{})
	go func() { defer close(done); oauthStatus() }()
	second := <-asked
	second <- in
	<-done
	first <- out
	reconcileInflight.Wait()
	if st := oauthHeld(); !st.connected {
		t.Errorf("an overtaken read took the held account back: %+v", st)
	}
	if st := oauthCached(); !st.connected {
		t.Errorf("an overtaken read took the current account back: %+v", st)
	}

	// The later one also counts when the earlier one, landing first, showed another account.
	expireOAuthStatus()
	c := accountStreamUp(0)
	defer accountStreamDown(c)
	done = make(chan struct{})
	go func() { defer close(done); oauthStatus() }()
	first = <-asked
	coverAccount(c)
	second = <-asked
	first <- out
	<-done
	second <- in
	reconcileInflight.Wait()
	if held, cur := oauthHeld(), oauthCached(); !held.connected || !cur.connected {
		t.Errorf("the later read was dropped: held %+v, current %+v", held, cur)
	}
	if st := oauthStatus(); !st.connected {
		t.Errorf("the card still shows the earlier read: %+v", st)
	}
}

// A read of a stream that ended may answer from before a change in the gap, which nobody was told of.
// Landing while the read of the new stream is pending, it must not renew the account for anyone.
func TestAReadingOfAnEndedStreamRenewsNothing(t *testing.T) {
	heldFixture(t, "")
	oauthStatus() // signed out
	ageAccountView()
	asked := blockedAccount(t)
	a := accountStreamUp(0)
	coverAccount(a)
	first := <-asked
	accountStreamDown(a)
	b := accountStreamUp(0)
	defer accountStreamDown(b)
	coverAccount(b)
	second := <-asked
	first <- `[]`
	// The worker of the ended stream is done once only the other one is left to wait for; give a
	// wrong renewal the time to show.
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if st := oauthCached(); st.known {
			t.Fatalf("a launch counts the ended stream's reading: %+v", st)
		}
		if st := oauthHeldLive(); st.known {
			t.Fatalf("live input counts the ended stream's reading: %+v", st)
		}
	}
	second <- `[{"type":"credential","id":"cred_1"}]`
	reconcileInflight.Wait()
	if !oauthCached().connected || !oauthHeldLive().connected {
		t.Error("the new stream's reading does not count")
	}
}

// The worker of a stream may run on only after the stream ended. It then takes no reading at all:
// one tied to no stream would be held like any other.
func TestAnEndedStreamTakesNoReading(t *testing.T) {
	heldFixture(t, "")
	a := accountStreamUp(0)
	begun, ok := startCover(a)
	if !ok || begun.stream != a {
		t.Fatalf("a connected stream's reading = %+v, %v, want one tied to stream %d", begun, ok, a)
	}
	accountStreamDown(a)
	if begun, ok := startCover(a); ok {
		t.Errorf("an ended stream began the reading %+v", begun)
	}
	asked := blockedAccount(t)
	coverAccount(a)
	reconcileInflight.Wait()
	if len(asked) != 0 {
		t.Error("the worker of an ended stream asked the daemon")
	}
	b := accountStreamUp(0)
	defer accountStreamDown(b)
	if _, ok := startCover(a); ok {
		t.Error("an ended stream began a reading once the next one was up")
	}
}

// A superseded monitor whose connect is answered late must not take the place of the stream of the
// daemon now up: that one is recorded once, when it connects.
func TestAStreamOfAnOlderServeIsNotRecorded(t *testing.T) {
	heldFixture(t, "")
	n := accountStreamUp(2)
	oauthStatus()
	ageAccountView()
	if late := accountStreamUp(1); late != 0 {
		t.Errorf("the late stream was recorded as %d", late)
		accountStreamDown(late)
	}
	if !oauthHeldLive().known {
		t.Error("the late stream of an older serve ended the held reading")
	}
	accountStreamDown(n)
}

// A daemon that is starting may never be published. What it reported is no evidence about the life
// of the last published one, also when the answer lands after the start was given up.
func TestAReadingOfAnUnpublishedServeIsNoLedgerEvidence(t *testing.T) {
	for name, step := range map[string]struct{ before, during func() }{
		"begun while it started": {func() { serveStarting.Store(true); serveSpawns.Add(1) }, func() { serveStarting.Store(false) }},
		"spawned meanwhile":      {func() {}, func() { serveSpawns.Add(1) }},
	} {
		t.Run(name, func(t *testing.T) {
			heldFixture(t, "")
			t.Cleanup(func() { serveStarting.Store(false) })
			asked := blockedAccount(t)
			step.before()
			done := make(chan struct{})
			go func() { defer close(done); oauthStatus() }()
			answer := <-asked
			step.during()
			answer <- `[{"type":"credential","id":"cred_1"}]`
			<-done
			if !oauthCached().connected {
				t.Error("the reading does not count for a launch")
			}
			if n := accountEvents(); n != 0 {
				t.Errorf("%d account events were recorded", n)
			}
		})
	}
}

// Asking for a new reading without a change (a daemon was just published) ends what a launch may
// count at once, however young the reading is, and leaves the running sessions their view.
func TestAnExpiredReadingIsNoLaunchEvidence(t *testing.T) {
	heldFixture(t, "")
	oauthStatus()
	if !oauthCached().known {
		t.Fatal("a reading that just landed is not current")
	}
	expireOAuthStatus()
	if st := oauthCached(); st.known {
		t.Errorf("a launch still counts the expired reading: %+v", st)
	}
	if !oauthHeldLive().known {
		t.Error("the expired reading no longer answers for a live session")
	}
}

// A published daemon expires the view while an earlier read may be in flight, holding oauthMu. That
// read keeps answering for the running sessions, but a launch waits for one begun after the expiry.
func TestAReadingFromBeforeTheExpiryIsNoLaunchEvidence(t *testing.T) {
	heldFixture(t, "")
	asked := blockedAccount(t)
	read := make(chan struct{})
	go func() { defer close(read); oauthStatus() }()
	answer := <-asked
	expired := make(chan struct{})
	go func() { defer close(expired); expireOAuthStatus() }()
	stale := func() bool { heldMu.Lock(); defer heldMu.Unlock(); return heldStale == heldReads }
	for deadline := time.Now().Add(5 * time.Second); !stale(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the expiry waits for the read")
		}
	}
	answer <- `[]`
	<-read
	<-expired
	if accountFresh() || oauthCached().known {
		t.Error("a launch counts a reading begun before the expiry")
	}
	if !oauthHeldLive().known {
		t.Error("the reading does not answer for a live session")
	}
	go func() { (<-asked) <- `[]` }()
	oauthStatus()
	if !accountFresh() {
		t.Error("the reading after the expiry does not count")
	}
}

// The second process of a start gets what is left of the start's time, not a new allowance: a
// caller gives up after about one serveStartTimeout, and nothing may be published after that, a
// probe answered late included. Restoring the environments is a warm-up, so it is cut short.
func TestTheSecondProcessOfAStartSharesItsDeadline(t *testing.T) {
	heldFixture(t, "oc-key")
	defer StopServeLoopsForTest()
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Opencode = map[string]string{opencodeKeyEnv: "oc-key"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	useMajor(t, 2)
	t.Setenv(standaloneEnv, "")
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
	running := filepath.Join(t.TempDir(), "running")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\n: > "+running+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var puts atomic.Int64
	var probe atomic.Int64 // how long the daemon takes to answer its probe
	quit := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(running); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == eventURL("") {
			w.WriteHeader(http.StatusNotFound) // no stream, so no reads of its own beside the test
			return
		}
		if strings.HasSuffix(r.URL.Path, "/environment") {
			puts.Add(1)
			<-quit // the restore hangs
			return
		}
		time.Sleep(time.Duration(probe.Load()))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.0.28"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(quit) })
	t.Setenv(serveAddrEnv, srv.URL)
	slot := terminalMeta(t, "slot")
	sids.Write(session.UUID(slot.Dir, slot.Name), "ses_slot")
	t.Cleanup(func() { sids.Remove(session.UUID(slot.Dir, slot.Name)) })
	// A tmux call hangs until the test closes the channel stored for it; nil answers at once.
	var listHangs, paneHangs atomic.Pointer[chan struct{}]
	wait := func(p *atomic.Pointer[chan struct{}]) {
		if c := p.Load(); c != nil {
			<-*c
		}
	}
	stubTerminalSlots(t, func() []session.Meta { wait(&listHangs); return []session.Meta{slot} })
	oldEnv, oldBefore, oldLeast := paneEnv, serveBeforeView, restoreLeast
	paneEnv = func(name string) (map[string]string, bool) {
		wait(&paneHangs)
		return map[string]string{"AF_SESSION_NAME": name}, true
	}
	t.Cleanup(func() {
		restoreInflight.Wait()
		paneEnv, serveBeforeView, restoreLeast = oldEnv, oldBefore, oldLeast
	})
	oauthStatus()

	var s *Supervisor
	// attempt is one process of a start: the second, with left still to go, or the first (0).
	attempt := func(left time.Duration) (spawned int64, err error) {
		t.Helper()
		_ = os.Remove(running)
		s = &Supervisor{firstReading: func() {}}
		t.Cleanup(s.Shutdown)
		before, begun := serveSpawns.Load(), time.Now()
		start := serveStart{shared: true}
		if left > 0 {
			start.by = begun.Add(left)
		}
		_, _, err = s.ensureOnce(false, &start)
		if d := time.Since(begun); d > 10*time.Second { // half of the real serveStartTimeout
			t.Errorf("the process was given %v", d)
		}
		return serveSpawns.Load() - before, err
	}

	serveBeforeView = func() { time.Sleep(400 * time.Millisecond) } // the time runs out during the preparation
	if n, err := attempt(300 * time.Millisecond); err == nil || n != 0 {
		t.Errorf("no time left: %d processes started, err %v", n, err)
	}
	serveBeforeView = nil
	probe.Store(int64(1500 * time.Millisecond))
	if n, err := attempt(time.Second); err == nil || s.up || n != 1 {
		t.Errorf("a probe answered after the deadline: published %v, %d processes started, err %v", s.up, n, err)
	}
	probe.Store(0)
	if n, err := attempt(1500 * time.Millisecond); err != nil || !s.up || n != 1 || puts.Load() == 0 {
		t.Errorf("a restore whose PUT hangs: published %v, %d processes started, %d PUTs, err %v", s.up, n, puts.Load(), err)
	}
	s.Shutdown()

	oldTimeout := serveStartTimeout
	t.Cleanup(func() { serveStartTimeout = oldTimeout })
	serveStartTimeout = 1500 * time.Millisecond
	for name, hangs := range map[string]*atomic.Pointer[chan struct{}]{"listing the sessions": &listHangs, "reading the pane": &paneHangs} {
		for _, left := range []time.Duration{1500 * time.Millisecond, 0} {
			restoreLeast = time.Second
			if left > 0 {
				restoreLeast = 8 * time.Second // not for the second process
			}
			answer := make(chan struct{})
			hangs.Store(&answer)
			release := sync.OnceFunc(func() {
				hangs.Store(nil)
				close(answer)
			})
			sent, begun := puts.Load(), time.Now()
			n, err := attemptWithin(attempt, left, 5*time.Second, release)
			if err != nil || n != 1 {
				t.Errorf("%s hangs, %v left: %d processes started, err %v after %v", name, left, n, err, time.Since(begun))
			}
			release()
			restoreInflight.Wait()
			if puts.Load() != sent {
				t.Errorf("%s hangs, %v left: an environment was PUT after the deadline", name, left)
			}
			s.Shutdown()
		}
	}

	// A first process that answers just in time still gets restoreLeast for the restore.
	restoreLeast = 2 * time.Second
	probe.Store(int64(time.Second))
	slow := make(chan struct{})
	paneHangs.Store(&slow)
	time.AfterFunc(1900*time.Millisecond, func() { close(slow) })
	sent := puts.Load()
	if n, err := attempt(0); err != nil || n != 1 || puts.Load() == sent {
		t.Errorf("a late first process: %d processes started, %d PUTs, err %v", n, puts.Load()-sent, err)
	}
}

// attemptWithin fails an attempt that does not return in time, as one waiting on tmux would. It
// then calls release to end that wait and returns only once the attempt is over, so a late one
// cannot run into the next case.
func attemptWithin(attempt func(time.Duration) (int64, error), left, limit time.Duration, release func()) (int64, error) {
	type result struct {
		n   int64
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := attempt(left)
		done <- result{n, err}
	}()
	select {
	case r := <-done:
		return r.n, r.err
	case <-time.After(limit):
		release()
		<-done
		return 0, errors.New("the start still waits")
	}
}

func TestALateAttemptIsReleasedAndWaitedFor(t *testing.T) {
	hang := make(chan struct{})
	var over atomic.Bool
	_, err := attemptWithin(func(time.Duration) (int64, error) {
		<-hang
		time.Sleep(50 * time.Millisecond) // work left after the hung call answers
		over.Store(true)
		return 1, nil
	}, 0, time.Millisecond, func() { close(hang) })
	if err == nil || !over.Load() {
		t.Errorf("err %v, attempt over %v", err, over.Load())
	}
}

// A second process takes over how the first one was to start: asking tmux again could hang.
func TestTheSecondProcessDoesNotAskTmuxAgain(t *testing.T) {
	heldFixture(t, "oc-key")
	useMajor(t, 2)
	t.Setenv(standaloneEnv, "1") // only live panes can ask for the shared way then
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
	t.Setenv(serveAddrEnv, "http://127.0.0.1:"+freePortForTest(t))
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Opencode = map[string]string{opencodeKeyEnv: "oc-key"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	stubTerminalSlots(t, func() []session.Meta { asked.Add(1); return nil })
	oldBefore := serveBeforeView
	t.Cleanup(func() { serveBeforeView = oldBefore })
	reached := false
	serveBeforeView = func() { reached = true }
	start := serveStart{by: time.Now().Add(-time.Second)} // ends before the spawn
	if _, _, err := (&Supervisor{}).ensureOnce(false, &start); err == nil || !reached {
		t.Fatalf("the preparation was not reached (err %v)", err)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("tmux was asked %d times", n)
	}
}
