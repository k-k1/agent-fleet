package tmuxx

import (
	"context"
	"testing"
)

// Only tmux saying the session is absent is a session that ended: an unreachable server is an
// error, and a pane id is owned only as the selected pane of the asked session.
func TestPaneOwner(t *testing.T) {
	list := "echo '%1 11 100 7 af_one'\necho '%2 10 100 8 af_one'\necho '%3 11 200 9 af_two'\n"
	for _, c := range []struct {
		name, script, pane, owner string
		live, fails               bool
	}{
		{"the selected pane", list, "%1", "100 7", true, false},
		{"not selected", list, "%2", "", true, false},
		{"another session's", list, "%3", "", true, false},
		{"no server", "echo 'no server running on /tmp/tmux-1/default' >&2\nexit 1\n", "%1", "", false, false},
		{"no socket", "echo 'error connecting to /tmp/tmux-1/default (No such file or directory)' >&2\nexit 1\n", "%1", "", false, false},
		{"permission denied", "echo 'error connecting to /tmp/tmux-1/default (Permission denied)' >&2\nexit 1\n", "%1", "", false, true},
		{"other exit", "echo boom >&2\nexit 2\n", "%1", "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeTmux(t, c.script)
			owner, live, err := PaneOwner(context.Background(), "af_one", c.pane)
			if owner != c.owner || live != c.live || (err != nil) != c.fails {
				t.Errorf("PaneOwner = %q, %v, %v; want %q, %v, failure %v", owner, live, err, c.owner, c.live, c.fails)
			}
		})
	}
}

// A pane is followed whichever pane is selected; only its own absence, or the session's, ends it.
func TestPaneLaunchOf(t *testing.T) {
	list := "echo '%1 110 100 7 af_one'\necho '%2 100 100 8 af_one'\necho '%3 110 200 9 af_two'\necho '%4 101 100 10 af_one'\n"
	for _, c := range []struct {
		name, script, pane, launch string
		live, fails                bool
	}{
		{"the selected pane", list, "%1", "100 7", true, false},
		{"a pane that is not selected", list, "%2", "100 8", true, false},
		{"a dead pane tmux keeps", list, "%4", "", true, false},
		{"a pane the session no longer has", list, "%9", "", true, false},
		{"another session's", list, "%3", "", true, false},
		{"no server", "echo 'no server running on /tmp/tmux-1/default' >&2\nexit 1\n", "%1", "", false, false},
		{"other exit", "echo boom >&2\nexit 2\n", "%1", "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeTmux(t, c.script)
			launch, live, err := PaneLaunchOf(context.Background(), "af_one", c.pane)
			if launch != c.launch || live != c.live || (err != nil) != c.fails {
				t.Errorf("PaneLaunchOf = %q, %v, %v; want %q, %v, failure %v", launch, live, err, c.launch, c.live, c.fails)
			}
		})
	}
}
