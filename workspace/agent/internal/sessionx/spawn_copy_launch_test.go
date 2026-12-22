package sessionx

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// startsNow reserves m's folder as its start does, and returns the end of that start.
func startsNow(t *testing.T, m session.Meta) (published func()) {
	t.Helper()
	release, ref := reserveLaunch(m, nil)
	if ref != nil {
		t.Fatalf("%s: %+v", m.Name, ref)
	}
	t.Cleanup(release)
	return release
}

// wantLaunchingRefusal fails unless the spawn was refused for a launch in flight, with nothing
// started: the message is the one that allows one more try, not the guard's own.
func wantLaunchingRefusal(t *testing.T, code int, raw []byte, before int) {
	t.Helper()
	if code != http.StatusConflict || !strings.Contains(string(raw), "spawn_working_copy_busy") ||
		!strings.Contains(string(raw), "起動中") {
		t.Fatalf("= %d %s, want 409 spawn_working_copy_busy for a launch in flight", code, raw)
	}
	if n := len(session.ListMetas()); n != before {
		t.Fatalf("sessions = %d, want %d: the refused spawn left one behind", n, before)
	}
}

// A spawn into a directory nobody runs in yet, without the sharing flag.
func TestSpawnSeesALaunchInFlight(t *testing.T) {
	// free is a directory whose only session is stopped, so the guard lets a spawn in and asks
	// that session's liveness on the way (whileChecking).
	free := func(t *testing.T) (env *spawnEnv, dir string, whileChecking *func()) {
		env, _, _, _ = sharedCopyEnv(t)
		dir = filepath.Join(env.home, "repos", "free")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		env.fixture(session.Meta{Name: "idle1", Kind: session.KindClaude, Dir: dir, Origin: session.OriginUser})
		whileChecking = new(func())
		sessionAliveFn = func(m session.Meta) bool {
			if f := *whileChecking; m.Name == "idle1" && f != nil {
				*whileChecking = nil
				f()
			}
			return m.Name == "parent1" || m.Name == "stranger"
		}
		return env, dir, whileChecking
	}
	body := func(dir, key string) map[string]any {
		return spawnBody(map[string]any{"dir": dir, "worktree": false, "idempotency_key": key})
	}

	t.Run("still starting", func(t *testing.T) {
		env, dir, _ := free(t)
		link := filepath.Join(env.home, "alias")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		before := len(session.ListMetas())
		published := startsNow(t, session.Meta{Name: "console1", Kind: session.KindClaude, Dir: link})
		code, raw := env.create(body(dir, "inflight"))
		wantLaunchingRefusal(t, code, raw, before)
		// The start came to nothing: the same call goes through, also under the same key.
		published()
		if code, raw := env.create(body(dir, "inflight")); code != http.StatusCreated {
			t.Fatalf("retry = %d %s, want 201", code, raw)
		}
	})
	t.Run("started while the guard was reading", func(t *testing.T) {
		env, dir, whileChecking := free(t)
		before := len(session.ListMetas())
		*whileChecking = func() {
			startsNow(t, session.Meta{Name: "idle1", Kind: session.KindClaude, Dir: dir})()
		}
		code, raw := env.create(body(dir, "since"))
		wantLaunchingRefusal(t, code, raw, before)
	})
	t.Run("starting elsewhere", func(t *testing.T) {
		env, dir, _ := free(t)
		startsNow(t, session.Meta{Name: "console1", Kind: session.KindClaude, Dir: filepath.Dir(dir)})
		if code, raw := env.create(body(dir, "elsewhere")); code != http.StatusCreated {
			t.Fatalf("= %d %s, want 201", code, raw)
		}
	})
	t.Run("two spawns at once", func(t *testing.T) {
		env, dir, _ := free(t)
		prev := launchTmuxFn
		t.Cleanup(func() { launchTmuxFn = prev })
		starting, finish := make(chan struct{}), make(chan struct{})
		end := sync.OnceFunc(func() { close(finish) })
		t.Cleanup(end)
		var launches atomic.Int32
		launchTmuxFn = func(session.Meta, bool) error {
			if launches.Add(1) == 1 { // only the first is held, so a guard that lets both in fails, not hangs
				close(starting)
				<-finish
			}
			return nil
		}
		type answer struct {
			code int
			raw  []byte
		}
		first := make(chan answer, 1)
		before := len(session.ListMetas())
		go func() {
			code, raw := env.create(body(dir, "first"))
			first <- answer{code, raw}
		}()
		<-starting
		code, raw := env.create(body(dir, "second"))
		end()
		if a := <-first; a.code != http.StatusCreated {
			t.Fatalf("first = %d %s, want 201", a.code, a.raw)
		}
		wantLaunchingRefusal(t, code, raw, before+1)
	})
}

// A spawn let into the working copy of the parent's own child: the sessions it is told about may
// start meanwhile, nobody else.
func TestSharedChildCopySeesALaunchInFlight(t *testing.T) {
	for _, tc := range []struct {
		name    string
		m       func(wt string) session.Meta
		refused bool
	}{
		{"the sibling itself", func(wt string) session.Meta { return session.Meta{Name: "impl", Dir: wt} }, false},
		{"a stranger at the root", func(wt string) session.Meta { return session.Meta{Name: "console1", Dir: wt} }, true},
		{"a stranger below", func(wt string) session.Meta {
			return session.Meta{Name: "console1", Dir: filepath.Dir(wt), Subdir: filepath.Base(wt) + "/console"}
		}, true},
		{"the successor of a recreated sibling", func(wt string) session.Meta { return session.Meta{Dir: wt} }, true},
	} {
		check := func(t *testing.T, code int, raw []byte, before int) {
			t.Helper()
			if tc.refused {
				wantLaunchingRefusal(t, code, raw, before)
				if keys := noticeKeys(t); len(keys) != 0 {
					t.Fatalf("a refused spawn queued a notice: %v", keys)
				}
			} else if code != http.StatusCreated {
				t.Fatalf("= %d %s, want 201", code, raw)
			}
		}
		t.Run(tc.name+", still starting", func(t *testing.T) {
			env, wt, _, _, _ := childCopyEnv(t)
			before := len(session.ListMetas())
			startsNow(t, tc.m(wt))
			code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "inflight"}))
			check(t, code, raw, before)
		})
		t.Run(tc.name+", started while the guard was reading", func(t *testing.T) {
			env, wt, _, _, _ := childCopyEnv(t)
			prev := workingCopyRootFn
			t.Cleanup(func() { workingCopyRootFn = prev })
			before := len(session.ListMetas())
			workingCopyRootFn = func(dir string) (bool, error) {
				startsNow(t, tc.m(wt))() // after the guard listed the sessions
				return prev(dir)
			}
			code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "since"}))
			check(t, code, raw, before)
		})
	}
}

// The parent's own copy is shared whoever else runs there, so a launch in flight changes nothing.
func TestSharedOwnCopyIgnoresALaunchInFlight(t *testing.T) {
	env, repo, _, _ := sharedCopyEnv(t)
	startsNow(t, session.Meta{Name: "console1", Kind: session.KindClaude, Dir: repo})
	if code, raw := env.create(sharedBody(repo, map[string]any{"idempotency_key": "own"})); code != http.StatusCreated {
		t.Fatalf("= %d %s, want 201", code, raw)
	}
}

// A recreate holds its folder without the old slot's name: a spawn that was told about the old
// slot knows nothing of the successor that starts under the reservation.
func TestRecreateReservesWithoutTheOldName(t *testing.T) {
	env, wt, _, _, _ := childCopyEnv(t)
	prev := launchTmuxFn
	t.Cleanup(func() { launchTmuxFn = prev })
	var held []session.Meta
	launchTmuxFn = func(session.Meta, bool) error {
		held, _ = gitx.LaunchesSince(gitx.LaunchEpoch())
		return nil
	}
	if code, raw := roundtrip(t, env.srv, "POST", "/sessions/impl/recreate", nil); code >= 300 {
		t.Fatalf("recreate = %d %s", code, raw)
	}
	if len(held) != 1 || held[0].Dir != wt || held[0].Name != "" {
		t.Fatalf("held during the recreate = %+v, want one nameless launch in %s", held, wt)
	}
}
