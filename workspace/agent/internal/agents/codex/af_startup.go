package codex

// Whether af's own MCP server came up in a managed thread (#5803).
//
// codex starts a thread's MCP servers itself, and a server that fails or times out is simply
// left out: the thread runs on, the model sees no af_* tools (no af_report, no peer messages, no
// watch), and nothing on the Agent's side noticed. Measured on codex-cli 0.173.0: a stdio server
// that exits or misses its startup_timeout_sec stays `failed` in mcpServerStatus/list for the
// life of the thread, a later turn/start does not retry it, and the one trace is a
// `mcpServer/startupStatus/updated` notification with status `failed`, the thread id and the
// server name, sent to the connection that loaded the thread (TestDriftCodexAFStartupFailureIsReported).
//
// So the driver listens for that notification on its writer connection and, the first time af's
// server fails on a thread, hands it to AFServerFailed, which package sessionx fills to tell the
// session and the session that started it. The thread is not repaired here:
// `config/mcpServer/reload` is daemon-wide (every session's servers restart) and a replacement
// thread would have to race the first turn that is already running.

import (
	"encoding/json"
	"log"
	"slices"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// AFServerFailed is the seam package sessionx fills: session runs a thread on which af's MCP
// server, named server, failed to start for reason. It is called at most once per thread and
// watch (watchAFStartup), on a goroutine of its own, because the notice it sends resumes the
// session through the same handle whose readLoop delivered the notification.
var AFServerFailed func(session, server, reason string)

// mcpStartupUpdate is the part of mcpServer/startupStatus/updated read here.
type mcpStartupUpdate struct {
	ThreadID string `json:"threadId"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Error    string `json:"error"`
}

type afStartupWatch struct {
	session string
	told    bool
}

// afStartupEarlyCap bounds the failures kept for threads nobody watches yet. A failure can
// arrive before resumeThread has the thread id in hand (a server that exits at once fails
// within the thread/start round trip), so it waits here for watchAFStartup; the threads of other
// connections' sessions never get a watch, and the cap keeps them from piling up.
const afStartupEarlyCap = 64

var afStartup = struct {
	mu         sync.Mutex
	watch      map[string]*afStartupWatch // thread id -> its session
	early      map[string]mcpStartupUpdate
	earlyOrder []string
}{watch: map[string]*afStartupWatch{}, early: map[string]mcpStartupUpdate{}}

// isAFServer reports whether a thread's MCP server name is af's own: this boot's name, or an
// earlier boot's rotated one, which a thread started before an Agent restart still runs under.
func isAFServer(name string) bool {
	return name != "" && (name == mcpreg.AFServerName() || mcpreg.IsAFServerName(name))
}

// noteMCPStartup reads one mcpServer/startupStatus/updated. Only a failure of af's own server
// matters; `cancelled` is what a thread shut down mid-startup reports, not a broken one.
func noteMCPStartup(raw json.RawMessage) {
	var u mcpStartupUpdate
	if json.Unmarshal(raw, &u) != nil || u.ThreadID == "" || u.Status != "failed" || !isAFServer(u.Name) {
		return
	}
	afStartup.mu.Lock()
	w := afStartup.watch[u.ThreadID]
	if w == nil {
		if _, seen := afStartup.early[u.ThreadID]; !seen {
			afStartup.earlyOrder = append(afStartup.earlyOrder, u.ThreadID)
			if len(afStartup.earlyOrder) > afStartupEarlyCap {
				delete(afStartup.early, afStartup.earlyOrder[0])
				afStartup.earlyOrder = afStartup.earlyOrder[1:]
			}
		}
		afStartup.early[u.ThreadID] = u
		afStartup.mu.Unlock()
		return
	}
	tell := !w.told
	w.told = true
	session := w.session
	afStartup.mu.Unlock()
	if tell {
		reportAFFailure(session, u)
	}
}

// watchAFStartup ties a thread to its session once resumeThread knows the thread id, and reports
// a failure that arrived before it.
func watchAFStartup(tid, session string) {
	if tid == "" {
		return
	}
	afStartup.mu.Lock()
	w := afStartup.watch[tid]
	if w == nil || w.session != session {
		w = &afStartupWatch{session: session}
		afStartup.watch[tid] = w
	}
	u, early := afStartup.early[tid]
	if early {
		delete(afStartup.early, tid)
		afStartup.earlyOrder = slices.DeleteFunc(afStartup.earlyOrder, func(v string) bool { return v == tid })
	}
	tell := early && !w.told
	if tell {
		w.told = true
	}
	afStartup.mu.Unlock()
	if tell {
		reportAFFailure(session, u)
	}
}

// forgetAFStartup drops a thread's watch when its handle goes (DropHandle). A thread that is
// loaded again later starts its servers again, and a failure then is a new one worth telling.
func forgetAFStartup(tid string) {
	afStartup.mu.Lock()
	delete(afStartup.watch, tid)
	afStartup.mu.Unlock()
}

func reportAFFailure(session string, u mcpStartupUpdate) {
	reason := afFailureReason(u.Error)
	log.Printf("codex managed: %s: af MCP server %s failed to start on thread %s; the session has no af_* tools: %s",
		session, u.Name, u.ThreadID, reason)
	if hook := AFServerFailed; hook != nil {
		go hook(session, u.Name, reason)
	}
}

// afFailureReason makes codex's error one short line: it is multi-line (the timeout one ends in
// a config.toml snippet) and the transport errors run to several hundred characters.
func afFailureReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "no reason given"
	}
	const max = 300
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}
