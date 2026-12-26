package opencode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var zenOnlyPolicy = routepolicy.Policy{Revision: 5, Restricted: true, Allowed: []string{routes.RouteOpencodeZen}}

// coldServe is a serve that is down until prepareServe starts it. nullReads is how many account
// reads answer data:null first, as a serve whose integrations are not registered yet does.
type coldServe struct {
	dir       *fakeDirServe
	nullReads int32
	starts    atomic.Int32
	reads     atomic.Int32
	// readBeforeSettled: the account was asked for while the directory's plugins were loading.
	readBeforeSettled atomic.Bool
	err               error
}

// useColdServe forgets the account view and points the Agent at an address nobody answers on
// until the serve is started.
func useColdServe(t *testing.T, c *coldServe) {
	t.Helper()
	if c.dir == nil {
		c.dir = &fakeDirServe{providers: onlyOpencode, def: freeDefault}
	}
	c.dir.plugins, c.dir.partial = activePlugins, "[]"
	dirs := c.dir.handler()
	up := new(atomic.Bool)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json") // the health probe takes nothing else
		if r.URL.Path == "/api/integration/"+oauthIntegrationID {
			if c.dir.calls.Load() <= c.dir.settleAfter {
				c.readBeforeSettled.Store(true)
			}
			if c.reads.Add(1) <= c.nullReads {
				_, _ = w.Write([]byte(`{"data":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"id":"opencode","connections":[]}}`))
			return
		}
		dirs.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(serveAddrEnv, srv.URL)

	resetAccountView(t)
	oldStart, oldPoll, oldRefresh := prepareServe, accountPoll, refreshOAuthAsync
	t.Cleanup(func() { prepareServe, accountPoll, refreshOAuthAsync = oldStart, oldPoll, oldRefresh })
	accountPoll = time.Millisecond
	refreshOAuthAsync = func() {}
	prepareServe = func(context.Context) (string, error) {
		c.starts.Add(1)
		if c.err != nil {
			return "", c.err
		}
		up.Store(true)
		return srv.URL, nil
	}
}

// resetAccountView makes the account state unknown, as in an Agent that has just started.
func resetAccountView(t *testing.T) {
	t.Helper()
	set := func(st oauthState, at time.Time) {
		oauthMu.Lock()
		oauthCache, oauthAt = st, at
		oauthEpoch = startReading().epoch
		oauthMu.Unlock()
	}
	oauthMu.Lock()
	st, at := oauthCache, oauthAt
	oauthMu.Unlock()
	set(oauthState{}, time.Time{})
	dropHeldAccount()
	t.Cleanup(func() {
		set(st, at)
		dropHeldAccount()
	})
}

func freeMember(t *testing.T) {
	t.Helper()
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	stubUsagePref(t, UsageFree)
	useIsolationPolicy(t, zenOnlyPolicy)
}

// #7049: with no serve running, neither a named free model nor the folder's default resolves, and
// nothing starts the serve that would tell. Preparing the launch does, and both resolve to Zen's
// free route afterwards, also when the serve's first account answers are empty and its directory
// is slower to settle than the launch budget.
func TestPrepareLaunchEvidenceMakesTheFreeRouteResolvable(t *testing.T) {
	freeMember(t)
	c := &coldServe{nullReads: 3, dir: &fakeDirServe{providers: onlyOpencode, def: freeDefault, settleAfter: 40}}
	useColdServe(t, c)
	managed := session.Meta{Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: realTemp(t)}
	named := managed
	named.Model = "opencode/big-pickle"

	if l := (agentImpl{}).ResolveLaunch(named); l != (routes.Launch{}) {
		t.Fatalf("control: resolved with no serve: %+v", l)
	}
	if l := resolveDefault(managed); l != (routes.Launch{}) {
		t.Fatalf("control: the default resolved with no serve: %+v", l)
	}
	held := launchHolding()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := (agentImpl{}).PrepareLaunchEvidence(ctx, managed); err != nil {
		t.Fatal(err)
	}
	if l := (agentImpl{}).ResolveLaunch(named); l != freeLaunch {
		t.Errorf("the named free model resolves to %+v, want %+v", l, freeLaunch)
	}
	if n := launchHolding(); n != held {
		t.Errorf("%d launch holds are left by the preparation, want %d", n, held)
	}
	l, check := (agentImpl{}).ResolveDefaultLaunch(managed, time.Now())
	if l != freeLaunch || check == nil {
		t.Fatalf("the default model resolves to %+v, want %+v with its check", l, freeLaunch)
	}
	check() // releases the record's hold, which would count as demand in a later test
}

// A serve is started only when its answer could matter: not for a billing choice that keeps
// opencode.ai out, another provider's model, a policy that allows none of opencode.ai's routes, or
// a state already known.
func TestPrepareLaunchEvidenceStartsAServeOnlyWhenItCouldTell(t *testing.T) {
	goOnly := routepolicy.Policy{Revision: 5, Restricted: true, Allowed: []string{routes.RouteOpencodeGo}}
	open := routepolicy.Policy{Revision: 5, Allowed: []string{}}
	noZen := routepolicy.Policy{Revision: 5, Restricted: true, Allowed: []string{routes.RouteAnthropicAPI}}
	for name, tc := range map[string]struct {
		pref   string
		policy routepolicy.Policy
		m      session.Meta
		known  bool
		starts int32
	}{
		"a named free model":              {UsageFree, zenOnlyPolicy, session.Meta{Model: "opencode/x"}, false, 1},
		"the model menu":                  {UsageFree, zenOnlyPolicy, session.Meta{}, false, 1},
		"the account state is known":      {UsageFree, zenOnlyPolicy, session.Meta{Model: "opencode/x"}, true, 0},
		"a billing choice of off":         {UsageOff, zenOnlyPolicy, session.Meta{Model: "opencode/x"}, false, 0},
		"a billing choice of own keys":    {UsageOwn, zenOnlyPolicy, session.Meta{Model: "opencode/x"}, false, 0},
		"a Go model under a Zen policy":   {UsageZen, zenOnlyPolicy, session.Meta{Model: "opencode-go/x"}, false, 0},
		"a Go model, Go allowed":          {UsageZen, goOnly, session.Meta{Model: "opencode-go/x"}, false, 1},
		"a Go model on the free choice":   {UsageFree, goOnly, session.Meta{Model: "opencode-go/x"}, false, 0},
		"no restriction":                  {UsageFree, open, session.Meta{Model: "opencode/x"}, false, 0},
		"another provider's model":        {UsageFree, zenOnlyPolicy, session.Meta{Model: "anthropic/x"}, false, 0},
		"a policy without opencode.ai":    {UsageFree, noZen, session.Meta{Model: "opencode/x"}, false, 0},
		"a policy without it, no model":   {UsageFree, noZen, session.Meta{}, false, 0},
		"a Terminal naming no model":      {UsageFree, zenOnlyPolicy, session.Meta{Dir: "/nowhere"}, false, 1},
		"a known state, a Terminal's dir": {UsageFree, zenOnlyPolicy, session.Meta{Dir: "/nowhere"}, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			freeMember(t)
			stubUsagePref(t, tc.pref)
			useIsolationPolicy(t, tc.policy)
			c := &coldServe{}
			useColdServe(t, c)
			if tc.known {
				oauthMu.Lock()
				oauthCache, oauthAt = oauthState{known: true}, time.Now()
				oauthEpoch = startReading().epoch
				oauthMu.Unlock()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := (agentImpl{}).PrepareLaunchEvidence(ctx, tc.m); err != nil {
				t.Fatal(err)
			}
			if got := c.starts.Load(); got != tc.starts {
				t.Errorf("the serve was started %d times, want %d", got, tc.starts)
			}
		})
	}
}

// A serve that cannot start, one that never reports the account, and a folder that is gone are
// errors that say so, and leave no hold on the serve.
func TestPrepareLaunchEvidenceSaysWhyItCouldNot(t *testing.T) {
	down := errors.New("no opencode here")
	for name, tc := range map[string]struct {
		c    *coldServe
		m    session.Meta
		want string
	}{
		"the serve does not start":   {&coldServe{err: down}, session.Meta{}, down.Error()},
		"the account is never read":  {&coldServe{nullReads: 1 << 30}, session.Meta{}, errAccountUnread.Error()},
		"the working folder is gone": {&coldServe{}, session.Meta{Driver: session.DriverManaged, Dir: "/nowhere/at/all"}, "/nowhere/at/all"},
		"the folder does not settle": {&coldServe{dir: &fakeDirServe{settleAfter: 1 << 30}}, session.Meta{Driver: session.DriverManaged, Dir: "/"}, "settled"},
	} {
		t.Run(name, func(t *testing.T) {
			freeMember(t)
			useColdServe(t, tc.c)
			before := launchHolding()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			err := (agentImpl{}).PrepareLaunchEvidence(ctx, tc.m)
			if err == nil || !strings.Contains(err.Error(), tc.want) && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want one about %q", err, tc.want)
			}
			if n := launchHolding(); n != before {
				t.Errorf("%d launch holds are left, want %d", n, before)
			}
		})
	}
}

// The judgement that follows a preparation must find the account view current, and other sessions
// must not lose a view that is still valid: one with life left is used as it is, and one about to
// expire is read again only once it has expired, after the folder settled.
func TestPrepareLaunchEvidenceLeavesAFreshAccountReading(t *testing.T) {
	freeMember(t)
	c := &coldServe{dir: &fakeDirServe{providers: onlyOpencode, def: freeDefault, settleAfter: 3}}
	useColdServe(t, c)
	readAt := func() time.Time {
		oauthMu.Lock()
		defer oauthMu.Unlock()
		return oauthAt
	}
	aged := func(age time.Duration) time.Time {
		at := time.Now().Add(-age)
		oauthMu.Lock()
		oauthCache, oauthAt = oauthState{known: true}, at
		oauthEpoch = startReading().epoch
		oauthMu.Unlock()
		return at
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m := session.Meta{Driver: session.DriverManaged, Dir: realTemp(t)}

	at := aged(oauthStatusTTL / 2)
	if err := (agentImpl{}).PrepareLaunchEvidence(ctx, m); err != nil {
		t.Fatal(err)
	}
	if n := c.reads.Load(); n != 0 || !readAt().Equal(at) {
		t.Errorf("a view with life left: %d reads, read at %v, want the one of %v kept", n, readAt(), at)
	}

	gone, stop := context.WithCancel(context.Background())
	stop()
	aged(2 * oauthStatusTTL)
	if err := waitAccountRead(gone); err == nil || c.reads.Load() != 0 {
		t.Errorf("a wait that is over: err=%v, %d reads, want none", err, c.reads.Load())
	}
	at = aged(oauthStatusTTL - 300*time.Millisecond)
	if err := waitAccountRead(gone); err == nil || !readAt().Equal(at) {
		t.Errorf("a wait that is over: err=%v, read at %v, want the view of %v kept", err, readAt(), at)
	}
	c.dir.calls.Store(0) // the folder loads its plugins again
	if err := (agentImpl{}).PrepareLaunchEvidence(ctx, m); err != nil {
		t.Fatal(err)
	}
	if n := c.reads.Load(); n != 1 || readAt().Before(at.Add(oauthStatusTTL)) {
		t.Errorf("a view about to expire: %d reads, the last %v after it, want one once it expired", n, readAt().Sub(at))
	}
	if c.readBeforeSettled.Load() {
		t.Error("the account was read before the folder settled, so its reading aged while waiting")
	}

	starts := c.starts.Load()
	m.Dir = "/nowhere/at/all"
	if err := (agentImpl{}).PrepareLaunchEvidence(ctx, m); err == nil || c.starts.Load() != starts {
		t.Errorf("a folder that is gone: err=%v, %d more starts", err, c.starts.Load()-starts)
	}
}

// The start of a serve drops the account view in the background; a caller that read the account
// before that would lose its reading, so the wait ends only after the drop.
func TestWaitAccountDroppedWaitsForTheDrop(t *testing.T) {
	s := &Supervisor{}
	if err := s.waitAccountDropped(context.Background()); err != nil {
		t.Fatalf("no daemon started yet: %v", err)
	}
	s.accountDropped = make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.waitAccountDropped(ctx); !errors.Is(err, errAccountUnread) {
		t.Errorf("before the drop: %v, want %v", err, errAccountUnread)
	}
	close(s.accountDropped)
	if err := s.waitAccountDropped(context.Background()); err != nil {
		t.Errorf("after the drop: %v", err)
	}
}
