package tmuxx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The launch pane is found by the exit recorder in its start command, across windows, not by
// which pane is active: a split must not make the real claude's hooks look nested.
func TestLaunchPaneIn(t *testing.T) {
	launch := `"export PATH=x; claude --resume abc; __af_ec=$?; ` + session.ExitRecorder("s1") + ` \"$__af_ec\""`
	cases := []struct {
		name string
		out  string
		want int
		ok   bool
	}{
		{"single pane", "100 0 " + launch + "\n", 100, true},
		{"split off and active", "200 0 bash\n100 0 " + launch + "\n300 0 claude\n", 100, true},
		{"another session's recorder", "100 0 " + strings.Replace(launch, "'s1'", "'s12'", 1) + "\n", 0, false},
		{"two launch panes", "100 0 " + launch + "\n101 0 " + launch + "\n", 0, false},
		{"no launch pane", "200 0 bash\n", 0, false},
		// remain-on-exit keeps a dead pane listed with its old pid.
		{"launch pane dead", "100 1 " + launch + "\n", 0, false},
		{"dead launch pane beside a live one", "100 1 " + launch + "\n101 0 " + launch + "\n", 0, false},
		{"a split alive, the launch pane dead", "200 0 bash\n100 1 " + launch + "\n", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := LaunchPaneIn(c.out, "s1")
			if got != c.want || ok != c.ok {
				t.Fatalf("LaunchPaneIn = (%d, %v), want (%d, %v)", got, ok, c.want, c.ok)
			}
		})
	}
}

// The real lookup, against a tmux that answers like a server with remain-on-exit: the format
// asks for pane_dead, and a dead launch pane is no answer.
func TestLaunchPanePIDAsksForPaneDead(t *testing.T) {
	launch := `"claude; __af_ec=$?; ` + session.ExitRecorder("s1") + ` \"$__af_ec\""`
	for _, c := range []struct {
		dead string
		want int
		ok   bool
	}{{"0", 4242, true}, {"1", 0, false}} {
		bin := t.TempDir()
		script := "#!/bin/sh\ncase \"$*\" in *'#{pane_pid} #{pane_dead} #{pane_start_command}'*) printf '%s\\n' '4242 " + c.dead + " " +
			strings.ReplaceAll(launch, "'", `'"'"'`) + "' ;; *) exit 1 ;; esac\n"
		if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		t.Setenv("AF_TMUX_SOCKET", "")
		if got, ok := LaunchPanePID("s1"); got != c.want || ok != c.ok {
			t.Fatalf("pane_dead=%s: LaunchPanePID = (%d, %v), want (%d, %v)", c.dead, got, ok, c.want, c.ok)
		}
	}
}

// The pane to type into is the launched one, whichever pane is active, and none while tmux itself
// would take the keys or the launch pane cannot be told.
func TestFindLaunchPane(t *testing.T) {
	launch := `"claude; __af_ec=$?; ` + session.ExitRecorder("s1") + ` \"$__af_ec\""`
	for name, c := range map[string]struct{ out, want string }{
		"launched pane beside a split": {"%7 0 200 0 bash\n%3 0 100 0 " + launch + "\n", "%3"},
		"copy mode":                    {"%3 1 100 0 " + launch + "\n", "%3"},
		"dead":                         {"%3 0 100 1 " + launch + "\n", ""},
		"two launch panes":             {"%3 0 100 0 " + launch + "\n%4 0 101 0 " + launch + "\n", ""},
		"not launched here":            {"%7 0 200 0 bash\n", ""},
		"unreadable":                   {"", ""},
	} {
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "out"), []byte(c.out), 0o600); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\ncase \"$*\" in *'#{pane_id} #{pane_in_mode} #{pane_pid} #{pane_dead} #{pane_start_command}'*) cat " +
			filepath.Join(bin, "out") + " ;; *) exit 1 ;; esac\n"
		if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":/usr/bin:/bin")
		if got, ok := FindLaunchPane(context.Background(), "s1"); got.ID != c.want || ok != (c.want != "") || got.InMode != (name == "copy mode") {
			t.Errorf("%s: %+v, %v, want %q", name, got, ok, c.want)
		}
	}
}

// SendKey against a real tmux: the key reaches the process the pane was found with and nothing else.
func TestLaunchPaneSendKey(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	t.Setenv("AF_TMUX_SOCKET", "af-sendkey-"+strconv.Itoa(os.Getpid()))
	t.Setenv("TMUX", "")
	got := filepath.Join(t.TempDir(), "got")
	run := func(args ...string) {
		t.Helper()
		if out, err := CombinedOutput(args...); err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
	}
	defer func() { _ = Run("kill-server") }()
	run("new-session", "-d", "-s", session.TmuxName("s1"), "cat > "+got+"; "+session.ExitRecorder("s1"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, ok := FindLaunchPane(ctx, "s1")
	if !ok {
		t.Fatal("the launched pane was not found")
	}
	lines := func() int { b, _ := os.ReadFile(got); return strings.Count(string(b), "\n") }
	if r := p.SendKey(ctx, "Enter"); r != KeySent {
		t.Fatalf("SendKey: %v", r)
	}
	for i := 0; lines() != 1; i++ {
		if i > 200 {
			t.Fatalf("%d lines arrived, want 1", lines())
		}
		time.Sleep(25 * time.Millisecond)
	}
	run("copy-mode", "-t", p.ID)
	if r := p.SendKey(ctx, "Enter"); r != KeyNotSent {
		t.Errorf("in copy mode: %v", r)
	}
	run("respawn-pane", "-k", "-t", p.ID, "cat >> "+got)
	if r := p.SendKey(ctx, "Enter"); r != KeyNotSent {
		t.Errorf("into a respawned pane: %v", r)
	}
	run("kill-server")
	if r := p.SendKey(ctx, "Enter"); r != KeyUnknown {
		t.Errorf("without a server: %v", r)
	}
	cancel()
	if r := p.SendKey(ctx, "Enter"); r != KeyNotSent {
		t.Errorf("past the deadline: %v", r)
	}
	if n := lines(); n > 1 {
		t.Errorf("%d lines arrived, want 1", n)
	}
}
