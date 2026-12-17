package tmuxx

import (
	"context"
	"os"
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// LaunchPanePID returns the pid of the process in the pane session name was launched in.
//
// Not the active pane: a user who splits the session's window and selects the new pane would
// otherwise move the answer to a shell the launch never started. The launch pane is the one
// whose start command carries session.ExitRecorder, searched across every window (-s).
//
// A pane whose process has ended is no answer: with remain-on-exit tmux keeps listing it, with
// the dead process's pid (measured by review: pane_dead=1 with a pid still reported).
//
// TMUX is dropped from the command's environment: inside a nested tmux it names that other
// server, and plain tmux follows it (measured: a bogus TMUX makes `tmux list-sessions` fail),
// so the lookup would miss the session.
func LaunchPanePID(name string) (int, bool) {
	cmd, cancel := OneShotCmd("list-panes", "-s", "-t", session.ExactTarget(session.TmuxName(name)), "-F", "#{pane_pid} #{pane_dead} #{pane_start_command}")
	defer cancel()
	cmd.Env = withoutEnv(os.Environ(), "TMUX", "TMUX_PANE")
	out, err := cmd.Output()
	if err != nil {
		return 0, false
	}
	return LaunchPaneIn(string(out), name)
}

// LaunchPaneID is LaunchPanePID for a caller that types into that pane: it returns the pane's id,
// under the caller's deadline. A pane in a tmux mode (copy mode) is no answer, because tmux itself
// would take the keys.
func LaunchPaneID(ctx context.Context, name string) (pane string, ok bool) {
	out, err := commandContext(ctx, "list-panes", "-s", "-t", session.ExactTarget(session.TmuxName(name)),
		"-F", "#{pane_id} #{pane_in_mode} #{pane_pid} #{pane_dead} #{pane_start_command}").Output()
	if err != nil {
		return "", false
	}
	var rest strings.Builder
	ids := map[string]string{} // pid -> id, "" in a mode
	for _, ln := range strings.Split(string(out), "\n") {
		f := strings.SplitN(ln, " ", 4)
		if len(f) != 4 {
			continue
		}
		rest.WriteString(f[2] + " " + f[3] + "\n")
		if ids[f[2]] = f[0]; f[1] != "0" {
			ids[f[2]] = ""
		}
	}
	pid, ok := LaunchPaneIn(rest.String(), name)
	pane = ids[strconv.Itoa(pid)]
	return pane, ok && pane != ""
}

// LaunchPaneIn picks the launch pane's pid out of list-panes output ("<pid> <dead> <command>"
// per line). Exactly one match or no answer: a second pane started with the same command is not
// something to guess between. The launch pane found dead is no answer either.
func LaunchPaneIn(out, name string) (int, bool) {
	marker := session.ExitRecorder(name)
	pid := 0
	for _, ln := range strings.Split(out, "\n") {
		f, rest, ok := strings.Cut(ln, " ")
		if !ok {
			continue
		}
		dead, cmdline, ok := strings.Cut(rest, " ")
		if !ok || !strings.Contains(cmdline, marker) {
			continue
		}
		p, err := strconv.Atoi(f)
		if err != nil || p <= 1 {
			continue
		}
		if pid != 0 {
			return 0, false
		}
		if dead != "0" {
			pid = -1 // found, and dead: still counted, so a second match stays ambiguous
			continue
		}
		pid = p
	}
	if pid <= 1 {
		return 0, false
	}
	return pid, true
}

// withoutEnv returns environ without the named variables.
func withoutEnv(environ []string, names ...string) []string {
	out := make([]string, 0, len(environ))
next:
	for _, kv := range environ {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}
