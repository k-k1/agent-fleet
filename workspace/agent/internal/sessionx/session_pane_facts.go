package sessionx

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

func terminalPaneFacts(ctx context.Context, metas map[string]session.Meta, live map[string]bool) map[string]tmuxx.PaneFacts {
	names := make(map[string]bool)
	for name, m := range metas {
		if live[name] && !m.Archived && (m.Kind == session.KindShell || m.Kind == session.KindSSM) {
			names[name] = true
		}
	}
	return tmuxx.ActivePaneFacts(ctx, names)
}

func applyPaneFacts(s *session.Session, p tmuxx.PaneFacts, hostname string) {
	title := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, p.Title))
	// A pane whose program has never supplied an OSC title starts with the server hostname.
	if title != hostname && title != p.Host && title != p.HostShort {
		runes := []rune(title)
		s.TermTitle = string(runes[:min(len(runes), SessionTitleMaxRunes)])
	}
	s.CurrentCommand = p.Command
	s.CurrentPath = p.Path
	// tmux initializes session_activity on creation and updates it on attach and
	// attached input. The value survives detach. Output alone advances window_activity.
	s.LastUsedAt = paneActivityTime(p.Activity)
	s.LastOutputAt = paneActivityTime(p.WindowActivity)
}

func paneActivityTime(raw string) string {
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seconds <= 0 {
		return ""
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
}
