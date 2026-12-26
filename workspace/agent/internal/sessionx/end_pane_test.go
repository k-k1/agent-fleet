package sessionx

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// refreshingPane starts session name with a claude in the middle of its own token refresh: it saves
// once cfg/answered is there, and sends a model request 5 s later. Hung up before the save, it goes
// without it, as the real one does.
func refreshingPane(t *testing.T, name, cfg string) session.Meta {
	t.Helper()
	// TERM is ignored, and so by rm and rmdir too: a held stop ends the claude's children, and one
	// of those two ended in time would leave the lock behind. The real one releases it itself.
	// A child that outlasts childGrace is killed all the same, so the shell keeps the request's time
	// itself, read with builtins: an ended sleep does not bring the request on.
	script := `#!/bin/sh
trap '' TERM
cd "` + cfg + `"
set -- $(cat /proc/$$/stat)
mkdir .oauth_refresh.lock
echo "{\"pid\":$$,\"procStart\":\"${22}\"}" > .oauth_refresh.lock.owner
touch ready
while [ ! -e answered ]; do sleep 0.02; done
echo rotated > saved
rm .oauth_refresh.lock.owner
rmdir .oauth_refresh.lock
read up _ < /proc/uptime
end=$((${up%.*}${up#*.} + 500))
while read up _ < /proc/uptime; [ ${up%.*}${up#*.} -lt $end ]; do sleep 0.05; done
: > called
exec sleep 60
`
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m := paneSession(t, name, bin)
	for deadline := time.Now().Add(30 * time.Second); !fileIn(cfg, "ready"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the fake claude never started")
		}
	}
	return m
}

func fileIn(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func paneSession(t *testing.T, name, program string) session.Meta {
	t.Helper()
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude, Driver: session.DriverTUI}
	session.WriteMeta(m)
	if out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", session.TmuxName(name), "sh", "-c", program+`; touch "$0"`, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "recorded-"+name)); err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	return m
}

// endPaneEnv isolates tmux and the session state, keeps the tmux server up, and returns the claude
// config dir.
func endPaneEnv(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	paneSession(t, "keeper", "sleep 600")
	return cfg
}

// A halt waits for the session's own claude to save a token refresh, and no other session's halt
// is held up by it.
func TestHaltLetsTheSessionsClaudeSaveItsLogin(t *testing.T) {
	cfg := endPaneEnv(t)
	other := paneSession(t, "other", "sleep 600")
	mine := refreshingPane(t, "mine", cfg)

	if _, err := haltSessionMeta(other); err != nil {
		t.Fatal(err)
	}
	if tmuxx.HasSession(session.TmuxName("other")) {
		t.Error("the other session is still there")
	}
	if !tmuxx.HasSession(session.TmuxName("mine")) || fileIn(cfg, "saved") {
		t.Fatal("the refreshing session did not stay as it was")
	}

	time.AfterFunc(time.Second, func() { _ = os.WriteFile(filepath.Join(cfg, "answered"), nil, 0o644) })
	if _, err := haltSessionMeta(mine); err != nil {
		t.Fatal(err)
	}
	if !fileIn(cfg, "saved") {
		t.Error("the session was ended before its claude saved the rotated token")
	}
	if tmuxx.HasSession(session.TmuxName("mine")) {
		t.Error("the session is still there after the halt")
	}
	if fileIn(cfg, "called") {
		t.Error("the session's claude went on to the model after the stop")
	}
	if fileIn(cfg, "recorded-mine") {
		t.Error("the stop was recorded as an end of its own")
	}
}

// A refresh that gets no answer holds a stop no longer than the caller allows, and a shutdown that
// has no time left does not wait at all.
func TestEndPaneWaitIsBounded(t *testing.T) {
	for _, limit := range []time.Duration{300 * time.Millisecond, 0, -time.Second} {
		cfg := endPaneEnv(t)
		refreshingPane(t, "mine", cfg)
		start := time.Now()
		if out, err := EndPane(session.TmuxName("mine"), limit); err != nil {
			t.Fatalf("limit %v: %v %s", limit, err, out)
		}
		if took := time.Since(start); took < limit || took >= paneRefreshCap {
			t.Errorf("limit %v: the stop took %v", limit, took)
		}
		if tmuxx.HasSession(session.TmuxName("mine")) {
			t.Errorf("limit %v: the session is still there", limit)
		}
		_ = tmuxx.Run("kill-session", "-t", session.ExactTarget(session.TmuxName("keeper")))
	}
}
