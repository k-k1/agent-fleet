package sessionx

import (
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// paneRefreshCap is the longest a stop waits for a token refresh. A refresh takes about a second;
// what takes this long is a token endpoint that does not answer, and the person is waiting.
const paneRefreshCap = 10 * time.Second

// EndPane ends the tmux session tn. Every stop of a pane goes through here: a claude hung up while
// it refreshes the token loses the login for the whole workspace, so that is waited for, refreshCap
// and paneRefreshCap at most (claude.EndPaneAfterRefresh). No other session's stop waits.
func EndPane(tn string, refreshCap time.Duration) ([]byte, error) {
	ended := claude.EndPaneAfterRefresh(func() []int { return panePIDs(tn) }, min(refreshCap, paneRefreshCap))
	out, err := tmuxx.CombinedOutput("kill-session", "-t", session.ExactTarget(tn))
	if err != nil && ended && !tmuxx.HasSession(tn) {
		return nil, nil // tmux had already dropped the session with its last pane
	}
	return out, err
}

// panePIDs are the root processes of every pane of tn: a user may have split its window.
func panePIDs(tn string) []int {
	out, err := tmuxx.Output("list-panes", "-s", "-t", session.ExactTarget(tn), "-F", "#{pane_pid}")
	if err != nil {
		return nil
	}
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		if pid, err := strconv.Atoi(f); err == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids
}
