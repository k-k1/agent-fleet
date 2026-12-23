package sessionx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// answer is one create's outcome; code 0 is a request that failed, with its error as raw.
type answer struct {
	code int
	raw  []byte
}

// createAsync POSTs one create from a goroutine of its own and always sends an answer.
func (e *spawnEnv) createAsync(body map[string]any) <-chan answer {
	ch := make(chan answer, 1)
	go func() {
		code, raw, err := request(e.srv, "POST", "/sessions", body)
		if err != nil {
			raw = []byte(err.Error())
		}
		ch <- answer{code, raw}
	}()
	return ch
}

// A create whose connection fails still answers, so a test that waits for it fails instead of
// hanging.
func TestCreateAsyncAnswersAFailedConnection(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	select {
	case a := <-(&spawnEnv{srv: srv, t: t}).createAsync(nil):
		if a.code != 0 || len(a.raw) == 0 {
			t.Fatalf("= %d %q, want code 0 and the error", a.code, a.raw)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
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
	t.Run("started through a link re-pointed since", func(t *testing.T) {
		for name, tc := range map[string]struct{ first, then string }{
			"away": {"free", "other"}, // its process runs in free
			"here": {"other", "free"}, // its process runs elsewhere
		} {
			t.Run(name, func(t *testing.T) {
				env, dir, whileChecking := free(t)
				repos, link := filepath.Dir(dir), filepath.Join(env.home, "alias")
				before := len(session.ListMetas())
				*whileChecking = func() {
					_ = os.Symlink(filepath.Join(repos, tc.first), link)
					startsNow(t, session.Meta{Name: "console1", Kind: session.KindClaude, Dir: link})()
					_ = os.Remove(link)
					_ = os.Symlink(filepath.Join(repos, tc.then), link)
				}
				code, raw := env.create(body(dir, name))
				if tc.first == "free" {
					wantLaunchingRefusal(t, code, raw, before)
				} else if code != http.StatusCreated {
					t.Fatalf("= %d %s, want 201: nobody runs in %s", code, raw, dir)
				}
			})
		}
	})
	t.Run("starting behind a link and ..", func(t *testing.T) {
		env, dir, _ := free(t)
		repos, sub := filepath.Dir(dir), filepath.Join(dir, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		jump := filepath.Join(repos, "app", "jump")
		if err := os.Symlink(sub, jump); err != nil {
			t.Fatal(err)
		}
		before := len(session.ListMetas())
		// Its process runs in free, the parent of jump's target; a lexical clean says app.
		startsNow(t, session.Meta{Name: "console1", Kind: session.KindClaude, Dir: jump + "/.."})
		code, raw := env.create(body(dir, "behind"))
		wantLaunchingRefusal(t, code, raw, before)
	})
	t.Run("many starts elsewhere", func(t *testing.T) {
		env, dir, whileChecking := free(t)
		*whileChecking = func() {
			for i := 0; i < 300; i++ { // more than a delete looks back over (gitx.recentReleases)
				startsNow(t, session.Meta{Name: "console1", Dir: filepath.Dir(dir)})()
			}
		}
		if code, raw := env.create(body(dir, "many")); code != http.StatusCreated {
			t.Fatalf("= %d %s, want 201", code, raw)
		}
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
		before := len(session.ListMetas())
		first := env.createAsync(body(dir, "first"))
		select {
		case <-starting:
		case a := <-first:
			t.Fatalf("first = %d %s, want it held in its launch", a.code, a.raw)
		}
		code, raw := env.create(body(dir, "second"))
		wantLaunchingRefusal(t, code, raw, before)
		// A person may enter an occupied copy, so also one whose session is still starting.
		if code, raw := env.create(map[string]any{"kind": "claude", "dir": dir}); code != http.StatusCreated {
			t.Fatalf("a person's create = %d %s, want 201", code, raw)
		}
		end()
		if a := <-first; a.code != http.StatusCreated {
			t.Fatalf("first = %d %s, want 201", a.code, a.raw)
		}
	})
}

// The worktree a spawn makes is reachable by its path before the spawn starts in it. A session that
// got there first keeps it: the spawn is refused and the worktree stays. The first create is held
// in git's post-checkout hook, when its worktree exists and it has reserved nothing.
func TestSpawnIntoItsNewWorktreeSeesALaunchInFlight(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rival, starting bool // a rival enters the worktree; its start is still running when the first goes on
	}{{"rival still starting", true, true}, {"rival started", true, false}, {"nobody", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			env, repo, _, _ := sharedCopyEnv(t)
			gitInit(t, repo)
			for _, args := range [][]string{{"config", "user.email", "t@example.com"}, {"config", "user.name", "t"},
				{"commit", "-q", "--allow-empty", "-m", "x"}} {
				if out, err := gitx.CmdContext(t.Context(), repo, args...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			made, goOn := filepath.Join(env.home, "made"), filepath.Join(env.home, "go-on")
			// Bounded, and a failure then: the first create must not go on before the rival is in.
			hook := "#!/bin/sh\n: > '" + made + "'\ni=0\nwhile [ ! -e '" + goOn + "' ] && [ $i -lt 1200 ]; do sleep 0.05; i=$((i+1)); done\n[ -e '" + goOn + "' ]\n"
			if err := os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(filepath.Dir(repo), "app@task")
			prev := launchTmuxFn
			t.Cleanup(func() { launchTmuxFn = prev })
			inLaunch, finish := make(chan struct{}, 4), make(chan struct{})
			end := sync.OnceFunc(func() { close(finish) })
			t.Cleanup(end)
			launchTmuxFn = func(m session.Meta, _ bool) error {
				if m.Title == "rival" && tc.starting {
					inLaunch <- struct{}{}
					<-finish
				}
				return nil
			}
			// Whatever fails below, both creates have ended before the environment is taken down.
			var creates sync.WaitGroup
			t.Cleanup(func() {
				_ = os.WriteFile(goOn, nil, 0o600)
				end()
				creates.Wait()
			})
			post := func(body map[string]any) <-chan answer {
				ch := make(chan answer, 1)
				creates.Add(1)
				go func() {
					defer creates.Done()
					ch <- <-env.createAsync(body)
				}()
				return ch
			}
			first := post(spawnBody(map[string]any{"dir": repo, "worktree": true, "new_branch": "task", "idempotency_key": "first"}))
			for i := 0; ; i++ {
				if _, err := os.Stat(made); err == nil {
					break
				}
				select {
				case a := <-first:
					t.Fatalf("first = %d %s, want it held in the post-checkout hook", a.code, a.raw)
				case <-time.After(10 * time.Millisecond):
				}
				if i > 6000 {
					t.Fatal("git never ran the post-checkout hook")
				}
			}
			var rival <-chan answer
			if tc.rival {
				rival = post(spawnBody(map[string]any{"dir": wt, "worktree": false, "title": "rival", "idempotency_key": "rival"}))
				if tc.starting {
					select {
					case <-inLaunch:
					case a := <-rival:
						t.Fatalf("rival = %d %s, want it held in its launch", a.code, a.raw)
					}
				} else if a := <-rival; a.code != http.StatusCreated {
					t.Fatalf("rival = %d %s, want 201", a.code, a.raw)
				}
			}
			before := len(session.ListMetas())
			if err := os.WriteFile(goOn, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			a := <-first
			if !tc.rival {
				if a.code != http.StatusCreated {
					t.Fatalf("= %d %s, want 201", a.code, a.raw)
				}
				return
			}
			wantLaunchingRefusal(t, a.code, a.raw, before)
			if !session.DirExists(wt) {
				t.Fatal("the refused spawn removed the worktree the other session is in")
			}
			end()
			if tc.starting {
				if a := <-rival; a.code != http.StatusCreated {
					t.Fatalf("rival = %d %s, want 201", a.code, a.raw)
				}
			}
		})
	}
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
	var held []gitx.Launch
	launchTmuxFn = func(session.Meta, bool) error {
		w := gitx.WatchLaunches()
		defer w.Close()
		held = w.Launches()
		return nil
	}
	if code, raw := roundtrip(t, env.srv, "POST", "/sessions/impl/recreate", nil); code >= 300 {
		t.Fatalf("recreate = %d %s", code, raw)
	}
	if len(held) != 1 || held[0].Roots()[0] != wt || held[0].Name != "" {
		t.Fatalf("held during the recreate = %+v, want one nameless launch in %s", held, wt)
	}
}
