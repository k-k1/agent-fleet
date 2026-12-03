package tmuxx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestActivePaneFactsWithTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	t.Setenv("AF_TMUX_SOCKET", "af-pane-facts-"+strconv.Itoa(os.Getpid()))
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	const literal = "日本語🚀},##{session_name}"
	dir := filepath.Join(t.TempDir(), literal+"|tab\tnewline\n")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		if out, err := CombinedOutput(args...); err != nil {
			t.Fatalf("tmux %s: %v: %s", args[0], err, out)
		}
	}
	run("-f", "/dev/null", "new-session", "-d", "-s", "claude_probe", "/bin/sh", "-c",
		`cd "$1" || exit; printf '\033]2;%s|tab\tnewline\nend\007' "$2"; exec sleep 60`, "sh", dir, literal)
	t.Cleanup(func() { _ = Cmd("kill-server").Run() })
	run("split-window", "-d", "-t", "claude_probe", "sleep 60")
	run("new-window", "-d", "-t", "claude_probe", "sleep 60")
	run("new-session", "-d", "-s", "claude_extra", "sleep 60")

	t.Setenv("LC_ALL", "C")
	deadline := time.Now().Add(3 * time.Second)
	for {
		facts := ActivePaneFacts(context.Background(), map[string]bool{"probe": true})
		p := facts["probe"]
		if len(facts) == 1 && p.Title == literal+"|tabnewlineend" && p.Command == "sleep" {
			if p.Path != filepath.Join(filepath.Dir(dir), literal+"|tabnewline") ||
				p.Host == "" || p.HostShort == "" || p.Activity == "" || p.WindowActivity == "" {
				t.Fatalf("unexpected pane facts: %+v", p)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("active pane never showed the OSC title: %+v", facts)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
