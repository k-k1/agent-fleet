package chatx

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// refreshingClaude is a claude that a stop finds in the middle of its own token refresh. Until
// "answered" is there it waits for the token, printing more than a pipe holds; then it saves, lets
// the lock go in the real one's order, and a while later reaches the model. With a file "probe"
// there it answers one deny-all probe first.
//
// The removals repeat until the file is gone. They are external commands, children of this shell,
// and a stop that holds the run ends its children on sight, so one can be ended before it removed
// anything. The real claude does this in its own process.
const refreshingClaude = `#!/bin/sh
cd "$CLAUDE_CONFIG_DIR"
if [ -e probe ]; then cat probe; rm probe; exit 0; fi
trap 'touch broken-pipe; exit 1' PIPE
set -- $(cat /proc/$$/stat)
mkdir .oauth_refresh.lock
echo "{\"pid\":$$,\"procStart\":\"${22}\"}" > .oauth_refresh.lock.owner
echo $$ > pid
touch ready
while [ ! -e stopped ]; do sleep 0.02; done
n=0
while [ $n -lt 2000 ]; do
  echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"LATE"}}}'
  n=$((n+1))
done
while [ ! -e answered ]; do sleep 0.02; done
echo rotated > saved
while [ -e .oauth_refresh.lock.owner ]; do rm -f .oauth_refresh.lock.owner; done
while [ -e .oauth_refresh.lock ]; do rmdir .oauth_refresh.lock; done
` + laterRequest + `exec sleep 60
`

// laterRequest is the fake's model request, 5 s after the release. The shell keeps the time itself,
// read with builtins, so a sleep the stop ends neither brings the request on nor puts it off.
const laterRequest = `read up _ < /proc/uptime
end=$((${up%.*}${up#*.} + 500))
while read up _ < /proc/uptime; [ ${up%.*}${up#*.} -lt $end ]; do sleep 0.05; done
: > called
`

// slowFirstRelease puts an rm and an rmdir in bin whose first removal of the refresh lock or its
// owner record takes longer than a sweep of the held process's children. The real claude removes
// the lock inside its own process, but the fake does it with these external commands, which are
// children the stop's sweep may end while they are still starting. Without the wrappers that
// happens only when a sweep lands in the few milliseconds the command lives, so the fake's retry
// would go untested on all but a loaded host. Call it before bin goes on PATH.
func slowFirstRelease(t *testing.T, bin string) {
	t.Helper()
	for _, name := range []string{"rm", "rmdir"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\n" +
			"case \"$*\" in *oauth_refresh*)\n" +
			"  if [ ! -e \"$CLAUDE_CONFIG_DIR/slow-" + name + "\" ]; then\n" +
			"    : > \"$CLAUDE_CONFIG_DIR/slow-" + name + "\"\n" +
			"    sleep 0.5\n" +
			"  fi;;\n" +
			"esac\n" +
			"exec " + real + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAStopDuringTheRunsOwnTokenRefresh(t *testing.T) {
	for name, run := range map[string]func(ctx context.Context, emit func(string)) (string, error){
		"chat turn": func(ctx context.Context, _ func(string)) (string, error) {
			return (ClaudeChat{}).Send(ctx, &ChatConversation{ID: "0c1d2e3f-4a5b-4c6d-8e9f-0a1b2c3d4e5f"}, "hi")
		},
		"streamed chat turn": func(ctx context.Context, emit func(string)) (string, error) {
			reply, _, err := (ClaudeChat{}).SendStream(ctx, &ChatConversation{ID: "0c1d2e3f-4a5b-4c6d-8e9f-0a1b2c3d4e5f"}, "hi",
				func(ev ChatStreamEvent) { emit(ev.Delta) })
			return reply, err
		},
		"one-shot": func(ctx context.Context, _ func(string)) (string, error) {
			reply, _, _, err := oneShotRunOn(ctx, session.KindClaude, "title", OneShotShort, "", "hi", "haiku")
			return reply, err
		},
		"deny-all one-shot": func(ctx context.Context, _ func(string)) (string, error) {
			return OneShotDenyAll(ctx, usagex.FeatureMemoryReview, OneShotShort, "persona", secretPrompt)
		},
	} {
		t.Run(name, func(t *testing.T) {
			denyAllEnv(t)
			t.Setenv("AF_USAGE_DIR", t.TempDir())
			dir, bin := os.Getenv("CLAUDE_CONFIG_DIR"), t.TempDir()
			in := func(f string) string { return filepath.Join(dir, f) }
			exists := func(f string) bool { _, err := os.Stat(in(f)); return err == nil }
			write := func(path, body string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			until := func(what string, ok func() bool) {
				t.Helper()
				for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal(what)
					}
				}
			}
			write(filepath.Join(bin, "claude"), refreshingClaude, 0o755)
			slowFirstRelease(t, bin)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			denyAll := strings.HasPrefix(name, "deny-all")
			if denyAll {
				write(in("probe"), lines(initClean, probeResult), 0o644)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type answer struct {
				reply string
				err   error
			}
			ch, emitted := make(chan answer, 1), make(chan string, 4096)
			go func() {
				reply, err := run(ctx, func(s string) { emitted <- s })
				ch <- answer{reply, err}
			}()
			until("the run never started", func() bool { return exists("ready") })
			b, _ := os.ReadFile(in("pid"))
			proc := "/proc/" + strings.TrimSpace(string(b))

			cancel()
			select {
			case a := <-ch: // with the token still on its way
				if a.err == nil || a.reply != "" {
					t.Errorf("the stopped run answered %q, %v", a.reply, a.err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the stop waited for the token refresh")
			}
			if denyAll && len(denyAllProbeSlot) != 1 {
				t.Error("the next call may start a second CLI beside the one still alive")
			}
			write(in("stopped"), "", 0o644)
			time.Sleep(300 * time.Millisecond) // what it prints now must neither block nor end it
			write(in("answered"), "", 0o644)
			t.Cleanup(func() { // told apart: left running, or ended and not yet reaped
				if !t.Failed() {
					return
				}
				var state []string
				st, _ := os.ReadFile(proc + "/status")
				for _, l := range strings.Split(string(st), "\n") {
					if strings.HasPrefix(l, "Name:") || strings.HasPrefix(l, "State:") {
						state = append(state, l)
					}
				}
				t.Logf("%s: %q; lock present: %v, owner record present: %v", proc, state, exists(".oauth_refresh.lock"), exists(".oauth_refresh.lock.owner"))
			})
			until("the process was not killed after the refresh", func() bool {
				_, err := os.Stat(proc)
				return errors.Is(err, os.ErrNotExist)
			})
			if !exists("saved") {
				t.Error("the process was gone before the rotated token was saved")
			}
			if exists("broken-pipe") {
				t.Error("the process lost its stdout while it was saving the login")
			}
			if exists("called") {
				t.Error("the process went on to the model after the refresh")
			}
			until("the probe slot was not given back", func() bool { return len(denyAllProbeSlot) == 0 })
			close(emitted)
			for s := range emitted {
				if strings.Contains(s, "LATE") {
					t.Error("what the stopped run printed was still shown")
					break
				}
			}
		})
	}
}

// A run that fails to start says so, and a normal end carries the whole output and stderr.
func TestClaudeStdoutWithoutAStop(t *testing.T) {
	denyAllEnv(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if _, _, err := (ClaudeChat{}).SendStream(context.Background(), &ChatConversation{}, "hi", func(ChatStreamEvent) {}); err == nil || !strings.Contains(err.Error(), "failed to start claude") {
		t.Errorf("no claude: err = %v", err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	script := "#!/bin/sh\n" + `n=0; while [ $n -lt 2000 ]; do
echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"x"}}}'; n=$((n+1)); done
if [ -e "$CLAUDE_CONFIG_DIR/fail" ]; then echo 'no such model' >&2; exit 3; fi
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	reply, _, err := (ClaudeChat{}).SendStream(context.Background(), &ChatConversation{}, "hi", func(ChatStreamEvent) {})
	if err != nil || reply != strings.Repeat("x", 2000) {
		t.Errorf("reply of %d bytes, %v; want all 2000", len(reply), err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (ClaudeChat{}).SendStream(context.Background(), &ChatConversation{}, "hi", func(ChatStreamEvent) {}); err == nil || !strings.Contains(err.Error(), "no such model") {
		t.Errorf("a failed run: err = %v, want its stderr", err)
	}
}

// A process that ends by itself while a stop holds it, with a clean exit even, is still a stopped
// run: its cut-off output must not pass for an answer.
func TestAHeldRunThatEndsByItselfIsStopped(t *testing.T) {
	denyAllEnv(t)
	dir, bin := os.Getenv("CLAUDE_CONFIG_DIR"), t.TempDir()
	script := strings.Replace(refreshingClaude, laterRequest, "exit 0\n", 1)
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdout, wait, err := claudeStdout(chatClaudeCmd(ctx, "-p"))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run never started")
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "pid"))
	cancel()
	if _, err := io.ReadAll(stdout); err == nil {
		t.Fatal("the output of a stopped run ended like a whole one")
	}
	for _, f := range []string{"stopped", "answered"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat("/proc/" + strings.TrimSpace(string(b))); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the process never ended")
		}
	}
	time.Sleep(200 * time.Millisecond) // for its result to be there too, beside the stop
	for range 20 {                     // select picks at random among what is ready
		if _, err := wait(); !errors.Is(err, errClaudeStopped) {
			t.Fatalf("the run answered %v, want a stop", err)
		}
	}
}
