package opencode

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func serveOK() bool {
	ok, _, _ := serveGate()
	return ok
}

func storeCustom(t *testing.T, c *secrets.CustomAPIConn) {
	t.Helper()
	if err := secrets.Update(func(s *secrets.Data) error { s.CustomAPI = c; return nil }); err != nil {
		t.Fatal(err)
	}
}

// On "own" a workspace whose only provider is the approved custom endpoint may start the shared
// serve and the kind is launchable: the serve's pin gives it that endpoint. Not approved (host off
// the list, no restriction, no connection) it is not, and "off" wins over all of it. Connected,
// which the assistant's headless runs ask, never counts the custom endpoint: those runs carry no pin.
func TestServeConnectedOnOwnCountsTheApprovedCustomEndpoint(t *testing.T) {
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "") // an inherited switch would hide the cases below
	_ = newFakeDaemon(t)                      // isolate from a developer's real Console login
	stubUsagePref(t, UsageOwn)
	read := func() map[string]any {
		s, err := secrets.Load()
		if err != nil {
			t.Fatal(err)
		}
		return Status(s)
	}
	status := func() bool { return read()["connected"] == true }
	// custom_servable is what the Console's pill reads, so it has to follow the endpoint alone.
	viaCustom := func() bool { return read()["custom_servable"] == true }

	useIsolationPolicy(t, approvedCustom())
	if serveOK() || status() || viaCustom() {
		t.Fatal("connected on own with no connection stored at all")
	}
	storeCustom(t, selfHosted)
	if !serveOK() || !status() || !viaCustom() {
		t.Fatal("not connected on own although the approved custom endpoint is stored")
	}
	if Connected() {
		t.Error("Connected() counts the custom endpoint: a headless run has no pin to hold it to")
	}

	storeCustom(t, &secrets.CustomAPIConn{Provider: "mine", URL: "https://evil.example/v1", APIKey: "k"})
	if serveOK() || status() || viaCustom() {
		t.Error("connected for a custom endpoint whose host the policy does not approve")
	}
	storeCustom(t, &secrets.CustomAPIConn{Provider: "anthropic", URL: selfHosted.URL, APIKey: "k"})
	if serveOK() || status() || viaCustom() {
		t.Error("connected for a connection naming a provider another route owns")
	}

	storeCustom(t, selfHosted)
	useIsolationPolicy(t, routepolicy.Policy{Revision: 1, Allowed: []string{}})
	if serveOK() || status() || viaCustom() {
		t.Error("connected with no restriction held: nothing pins the custom provider then")
	}

	// The custom endpoint is only ever served by the shared serve, so a disabled serve takes it away.
	useIsolationPolicy(t, approvedCustom())
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "1")
	if serveOK() || status() || viaCustom() {
		t.Error("connected on the custom endpoint while the shared serve is disabled")
	}
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")

	useIsolationPolicy(t, approvedCustom())
	stubUsagePref(t, UsageZen)
	if serveOK() || viaCustom() {
		t.Error("the custom endpoint counted on a route other than own")
	}
	stubUsagePref(t, UsageOff)
	if serveOK() || status() || viaCustom() {
		t.Error("connected under an explicit off")
	}

	// A direct key beside the endpoint: both make "own" usable, and the endpoint is still reported,
	// since the page may be hiding the key.
	stubUsagePref(t, UsageOwn)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Opencode = map[string]string{"ANTHROPIC_API_KEY": "k"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !status() || !viaCustom() {
		t.Error("the endpoint is not reported beside a stored direct key")
	}
	storeCustom(t, nil)
	if !status() || viaCustom() {
		t.Error("a direct key alone was reported as the custom endpoint")
	}
}

// The reported failure: with the approved custom endpoint as the only provider on "own", the
// shared serve starts (it used to answer ErrNotConnected) and is pinned to that provider.
func TestSharedServeStartsForACustomOnlyWorkspaceOnOwn(t *testing.T) {
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	_ = newFakeDaemon(t)
	useMajor(t, 2)
	stubUsagePref(t, UsageOwn)
	t.Setenv(standaloneEnv, "")
	// An inherited disable switch would refuse before the connection gate this test measures.
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
	storeCustom(t, selfHosted)
	useIsolationPolicy(t, approvedCustom())

	// The fake opencode never answers its health check, so Ensure ends in a start timeout either
	// way; what is measured is the gate: not ErrNotConnected, and the process was spawned.
	env, err := startServeForEnv(t)
	if errors.Is(err, ErrNotConnected) {
		t.Fatalf("Ensure = %v, want the connection gate passed", err)
	}
	if env == "" {
		t.Fatalf("the serve was not spawned (Ensure = %v)", err)
	}
	var pin struct {
		Enabled []string `json:"enabled_providers"`
	}
	for _, line := range strings.Split(env, "\n") {
		if v, ok := strings.CutPrefix(line, routeConfigKey+"="); ok {
			_ = json.Unmarshal([]byte(v), &pin)
		}
	}
	if !slices.Equal(pin.Enabled, []string{"mine"}) {
		t.Errorf("enabled_providers = %v, want only the custom provider", pin.Enabled)
	}
}

// The connection gate and the pin are two readings. A restriction lifted, or the route switched to
// "off", between them must not start a custom-only serve: unrestricted there is no pin, and "off"
// is a hard lock. Judged again against the policy view the pin is built from, the spawn is refused.
func TestSharedServeIsNotSpawnedWhenTheSettingMovesAfterTheGate(t *testing.T) {
	for name, move := range map[string]func(t *testing.T){
		"restriction lifted": func(t *testing.T) {
			lifted := routepolicy.Open(filepath.Join(t.TempDir(), "rp-lifted.json"), "")
			if _, err := lifted.Accept(routepolicy.Policy{Revision: 6, Allowed: []string{}}); err != nil {
				t.Fatal(err)
			}
			routepolicy.WaitListeners()
			routepolicy.Active = func() *routepolicy.Store { return lifted }
		},
		"route switched to off": func(t *testing.T) { UsagePref = func() string { return UsageOff } },
	} {
		t.Run(name, func(t *testing.T) {
			isolatedHome(t)
			t.Setenv("AF_SECRET_KEY", "")
			_ = newFakeDaemon(t)
			useMajor(t, 2)
			stubUsagePref(t, UsageOwn)
			t.Setenv(standaloneEnv, "")
			t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
			storeCustom(t, selfHosted)
			useIsolationPolicy(t, approvedCustom())

			held, prefHeld := routepolicy.Active, UsagePref
			serveBeforeView = func() { move(t) }
			t.Cleanup(func() { serveBeforeView = nil; routepolicy.Active = held; UsagePref = prefHeld })

			env, err := startServeForEnv(t)
			if !errors.Is(err, ErrNotConnected) {
				t.Fatalf("Ensure = %v, want ErrNotConnected", err)
			}
			if env != "" {
				t.Errorf("a serve was spawned:\n%s", env)
			}
		})
	}
}

// The third reading of the same condition: "off" saved after the pin was built, while the daemon is
// still coming up. The pin and the generation are the same on "own" and "off" for a custom-only
// workspace, and no daemon is up for a restart to replace, so the start itself has to notice before
// it publishes the daemon. The control publishes the same start when nothing moves, so the refusal
// is the route change and not the fake serve.
func TestCustomOnlyServeStartedBeforeOffIsNotPublished(t *testing.T) {
	for name, tc := range map[string]struct{ off bool }{"off saved before the first healthy answer": {true}, "control: nothing moves": {false}} {
		t.Run(name, func(t *testing.T) {
			home := isolatedHome(t)
			t.Setenv("AF_SECRET_KEY", "")
			_ = newFakeDaemon(t)
			useMajor(t, 2)
			t.Setenv(standaloneEnv, "")
			t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
			storeCustom(t, selfHosted)
			useIsolationPolicy(t, approvedCustom())

			var pref atomic.Value
			pref.Store(UsageOwn)
			prev := UsagePref
			UsagePref = func() string { return pref.Load().(string) }
			t.Cleanup(func() { UsagePref = prev })

			bin := t.TempDir()
			started := filepath.Join(home, "spawned")
			script := "#!/bin/sh\n: > " + started + "\nexec sleep 30\n"
			if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			// The listener is held from the start (port 0, no reuse race). It answers 503 until the
			// fake opencode was spawned, so the first healthy answer is the one after the spawn, and
			// that first answer is the moment the member saves "off".
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := os.Stat(started); err != nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if tc.off {
					pref.Store(UsageOff)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"version":"2.0.28"}`))
			}))
			t.Cleanup(srv.Close)
			t.Setenv(serveAddrEnv, srv.URL)

			// A published serve starts one account reading in the background. This Supervisor's own
			// hook stands in for it and signals when it ran, so the shared refreshOAuthAsync is not
			// swapped: a reading from anywhere else (the policy view asks for one when the cached
			// account is stale) cannot reach the signal, however long the test is paused. The cache
			// is still made current, so the policy view does not start real readings meanwhile; one
			// that starts anyway (the test was paused past oauthStatusTTL) is waited out at cleanup,
			// before the fake daemon's hooks are put back under it.
			oauthMu.Lock()
			oauthAt = time.Now()
			oauthEpoch = startReading().epoch
			oauthMu.Unlock()
			t.Cleanup(invalidateOAuthStatus)
			t.Cleanup(func() {
				// The flag is set before the worker starts and cleared when it ends, so it covers a
				// worker that has not yet taken oauthMu.
				for end := time.Now().Add(30 * time.Second); oauthRefreshing.Load() && time.Now().Before(end); {
					time.Sleep(10 * time.Millisecond)
				}
			})
			refreshed := make(chan struct{}, 1)

			s := &Supervisor{firstReading: func() { refreshed <- struct{}{} }}
			t.Cleanup(s.Shutdown)
			addr, _, err := s.Ensure()
			// Whenever Ensure published, the reading goroutine was started before it returned. The
			// signal is sent by the hook itself and the hook touches no shared state, so receiving it
			// means the goroutine reached the hook.
			awaitReading := func() bool {
				select {
				case <-refreshed:
					return true
				case <-time.After(10 * time.Second):
					return false
				}
			}
			if tc.off {
				if !errors.Is(err, ErrServePolicyMoved) {
					t.Errorf("Ensure = %q, %v; want ErrServePolicyMoved", addr, err)
				}
				if s.Running() {
					t.Error("a serve pinned to the custom endpoint was published after off was saved")
				}
				// Published (a regression): the reading is on its way, wait for it. Not published: it
				// must not have fired, and a signal already delivered is caught without waiting.
				if err == nil && awaitReading() {
					t.Error("the post-publish account reading ran after off was saved")
				}
				select {
				case <-refreshed:
					t.Error("the post-publish account reading ran after off was saved")
				default:
				}
				return
			}
			if err != nil || !s.Running() {
				t.Errorf("control: Ensure = %q, %v (running %v); want the start published", addr, err, s.Running())
			}
			if !awaitReading() {
				t.Error("control: the published serve never started its account reading")
			}
		})
	}
}
