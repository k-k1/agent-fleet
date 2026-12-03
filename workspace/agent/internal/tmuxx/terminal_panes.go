package tmuxx

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// PaneFacts is the display snapshot of the active pane in a session's current window.
type PaneFacts struct {
	Title, Command, Path     string
	Host, HostShort          string
	Activity, WindowActivity string
}

// ActivePaneFacts reads one pane per requested session. A failed probe leaves the list's
// independently determined liveness intact.
func ActivePaneFacts(ctx context.Context, names map[string]bool) map[string]PaneFacts {
	var targets []string
	for name := range names {
		// Only slugs can be interpolated into a tmux format expression.
		if session.ValidName(name) {
			targets = append(targets, session.TmuxName(name))
		}
	}
	if len(targets) == 0 {
		return nil
	}
	slices.Sort(targets)
	filter := "#{&&:#{&&:#{pane_active},#{window_active}},#{m/r:^(" + strings.Join(targets, "|") + ")$,#{session_name}}}"

	// Remove record separators before tmux writes the fields. A pane's title or working
	// directory can contain literal newlines and tabs, and must never start a new row.
	const format = "#{session_name}\t#{session_activity}\t#{window_activity}\t#{host}\t#{host_short}\t" +
		"#{s/[\x01-\x1f\x7f]//:pane_current_command}\t#{s/[\x01-\x1f\x7f]//:pane_current_path}\t#{s/[\x01-\x1f\x7f]//:pane_title}"
	// Bound this display-only read below the list poll interval even when the caller
	// has no deadline. Without -u, tmux replaces tabs and UTF-8 bytes in a C locale.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := commandContext(ctx, "-u", "list-panes", "-a", "-f", filter, "-F", format).Output()
	if err != nil {
		return nil
	}

	facts := make(map[string]PaneFacts)
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.SplitN(line, "\t", 8)
		if len(fields) != 8 {
			continue
		}
		name, owned := strings.CutPrefix(fields[0], session.TmuxPrefix)
		if !owned || !names[name] {
			continue
		}
		facts[name] = PaneFacts{
			Activity: fields[1], WindowActivity: fields[2], Host: fields[3], HostShort: fields[4],
			Command: fields[5], Path: fields[6], Title: fields[7],
		}
	}
	return facts
}
