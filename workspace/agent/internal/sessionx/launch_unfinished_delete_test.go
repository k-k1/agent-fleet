package sessionx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// leaveUnsettled ends a delete of <home>/gone whose shelf write of m fails: m stays stopped and off
// the shelf, and its Subdir lay in the folder that is gone. It answers m and tmux's log.
func leaveUnsettled(t *testing.T, home string, m session.Meta) (session.Meta, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("a read-only directory does not stop root")
	}
	log := tmuxWithoutExistingSessions(t)
	m.Dir, m.Subdir = home, "gone/sub"
	session.WriteMeta(m)
	if err := os.Chmod(session.MetaDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(session.MetaDir(), 0o700) })
	err := gitx.ShelveSessionsUnder(filepath.Join(home, "gone"), []session.Meta{m}, true)
	if err == nil {
		t.Fatal("fixture: the shelf write did not fail")
	}
	if err := os.Chmod(session.MetaDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return m, log
}

// Every launch derived from the session is refused too, before the session itself is touched: each
// inherits the Dir and Subdir that would fall back to home.
func TestLaunchesDerivedFromAnUnsettledSessionAreRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		driver string
		launch func(t *testing.T, name string) *httptest.ResponseRecorder
	}{
		{"start", "", func(t *testing.T, name string) *httptest.ResponseRecorder {
			return callHandler(HandleStartSession, http.MethodPost, name, "")
		}},
		{"fork", "", func(t *testing.T, name string) *httptest.ResponseRecorder { return forkReq(t, name, "{}") }},
		{"recreate", "", func(t *testing.T, name string) *httptest.ResponseRecorder {
			return callHandler(HandleRecreateSession, http.MethodPost, name, "")
		}},
		{"driver switch", session.DriverManaged, func(t *testing.T, name string) *httptest.ResponseRecorder {
			return callHandler(HandleSessionDriver, http.MethodPost, name, `{"driver":"tui"}`)
		}},
	} {
		for _, owned := range []bool{false, true} { // true: a child in its own folder of a space
			t.Run(fmt.Sprintf("%s/owned=%v", tc.name, owned), func(t *testing.T) {
				p := newCreateProbe(t)
				kind := session.KindClaude
				if tc.driver != "" {
					kind = session.KindOpencode
				} else {
					t.Cleanup(agentreg.SwapForTest(kind, failingForkMetaAgent{Agent: AgentOf(kind)}))
				}
				m, log := leaveUnsettled(t, p.home, session.Meta{Name: "unsettled1", Kind: kind, Driver: tc.driver, SubdirOwned: owned})
				rec := tc.launch(t, m.Name)
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errCodeDeleteUnfinished) {
					t.Fatalf("answer = %d %s, want 409 %s", rec.Code, rec.Body, errCodeDeleteUnfinished)
				}
				if b, _ := os.ReadFile(log); strings.Contains(string(b), "new-session") {
					t.Fatalf("a pane was opened: %s", b)
				}
				if cur, ok := session.ReadMeta(m.Name); !ok || cur.Archived || cur.Driver != m.Driver {
					t.Fatalf("the refused launch changed the session: %+v", cur)
				}
			})
		}
	}
}

// A route switch starts the session itself, so it is refused as well, before the booking is
// cancelled or the route stored; and a switch rolled back after a restart does not start it again.
func TestRouteSwitchOfAnUnsettledSessionIsRefused(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run(fmt.Sprintf("owned=%v", owned), func(t *testing.T) {
			e := newSwitchEnv(t, subscriptionRoute)
			e.alive, e.state = false, "stopped"
			src := e.meta()
			src.SubdirOwned = owned
			m, _ := leaveUnsettled(t, homeDir(), src)
			setAnthropicKey(t, "sk-ant-api03-switch-test") // the tmux fixture moved the state directory
			if _, err := e.run(); e.code(err) != errCodeDeleteUnfinished {
				t.Fatalf("switch = %v, want %s", err, errCodeDeleteUnfinished)
			}
			if len(e.launches) != 0 || len(e.events) != 0 || e.meta().Route.Route != m.Route.Route {
				t.Fatalf("the refused switch changed something: events %v, route %+v", e.events, e.meta().Route)
			}
			relaunch, rollback := rollbackRouteSwitch(e.name, routeSwitchRecord{Session: e.name, From: m.Route, WasAlive: true})
			if relaunch == nil || rollback != nil || len(e.launches) != 0 {
				t.Fatalf("rollback = %v, %v with launches %v; want it left stopped", relaunch, rollback, e.launches)
			}
		})
	}
}

// A person who takes the session off the shelf while the retry is about to shelve it keeps it: the
// retry asks again under the lock the restore writes under, and does not write the session down as
// unsettled once more.
func TestRetryLeavesASessionReleasedMeanwhile(t *testing.T) {
	home := writebackEnv(t)
	m, _ := leaveUnsettled(t, home, session.Meta{Name: "released1", Kind: session.KindCodex})
	asked := false
	beforeArchiveMark = func(name string) {
		asked = true
		gitx.ReleaseFromDelete(name) // what restoreSessionLocked does under the meta lock
	}
	t.Cleanup(func() { beforeArchiveMark = nil })
	gitx.RetryUnfinishedDeletes()
	if !asked {
		t.Fatal("fixture: the retry never reached the shelf mark")
	}
	if cur, _ := session.ReadMeta(m.Name); cur.Archived {
		t.Fatal("the retry shelved a session released meanwhile")
	}
	if gitx.LaunchHeldByDelete(m.Name, m) {
		t.Fatal("the released session is held again")
	}
}
