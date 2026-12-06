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
//
// The failure #5803 hit was af's own answer to server/discover, which codex 0.173 could not
// read (mcpx's mcpStdioDiscoverResult, pinned by TestDriftCodexConnectsToAFsOwnServer). This
// watch is what makes the next break of that kind visible instead of silent.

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
// watch (watchAFStartup), on a goroutine of its own (reportAFFailure).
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
	// server is af's name for this thread: the one the thread config sends, which is also the
	// one config.toml holds this boot. Read when the watch is made, never on the readLoop.
	server string
	told   bool
}

// afStartupEarlyCap bounds the threads whose af failure is kept before anyone watches them. A
// failure can arrive before resumeThread has the thread id in hand (a server that exits at once
// fails within the thread/start round trip), so it waits here for watchAFStartup; the threads of
// other connections' sessions never get a watch, and the cap keeps them from piling up. Only af's
// own failure is kept, one per thread, so other servers failing cannot crowd it out.
const afStartupEarlyCap = 64

var afStartup = struct {
	mu         sync.Mutex
	watch      map[string]*afStartupWatch // thread id -> its session
	early      map[string]mcpStartupUpdate
	earlyOrder []string
}{watch: map[string]*afStartupWatch{}, early: map[string]mcpStartupUpdate{}}

// noteMCPStartup reads one mcpServer/startupStatus/updated, on the connection's readLoop: it only
// compares and records under the mutex, and everything slower happens in reportAFFailure's
// goroutine. Only a failure counts; `cancelled` is what a thread shut down mid-startup reports.
//
// The name must be exactly af's for that thread. A server merely shaped like af's (a trusted
// project's own `af_xxxxxxxx` entry, which sits beside af's under a different name) failing is
// not af failing. A thread that outlived an Agent restart runs af under the previous boot's name,
// but its servers started long ago and send no startup notification any more.
func noteMCPStartup(raw json.RawMessage) {
	var u mcpStartupUpdate
	if json.Unmarshal(raw, &u) != nil || u.ThreadID == "" || u.Name == "" || u.Status != "failed" {
		return
	}
	af := mcpreg.AFServerName() // the name watchAFStartup will capture for this boot
	afStartup.mu.Lock()
	w := afStartup.watch[u.ThreadID]
	if w == nil {
		if u.Name == af {
			keepEarlyLocked(u)
		}
		afStartup.mu.Unlock()
		return
	}
	tell := u.Name == w.server && !w.told
	if tell {
		w.told = true
	}
	session := w.session
	afStartup.mu.Unlock()
	if tell {
		reportAFFailure(session, u)
	}
}

func keepEarlyLocked(u mcpStartupUpdate) {
	if _, seen := afStartup.early[u.ThreadID]; seen {
		return
	}
	afStartup.earlyOrder = append(afStartup.earlyOrder, u.ThreadID)
	if len(afStartup.earlyOrder) > afStartupEarlyCap {
		delete(afStartup.early, afStartup.earlyOrder[0])
		afStartup.earlyOrder = afStartup.earlyOrder[1:]
	}
	afStartup.early[u.ThreadID] = u
}

// watchAFStartup ties a thread to its session once resumeThread knows the thread id, and reports
// a failure of af's server that arrived before it.
func watchAFStartup(tid, session string) {
	if tid == "" {
		return
	}
	server := mcpreg.AFServerName()
	afStartup.mu.Lock()
	w := afStartup.watch[tid]
	if w == nil || w.session != session || w.server != server {
		w = &afStartupWatch{session: session, server: server}
		afStartup.watch[tid] = w
	}
	var hit *mcpStartupUpdate
	if u, ok := afStartup.early[tid]; ok {
		delete(afStartup.early, tid)
		afStartup.earlyOrder = slices.DeleteFunc(afStartup.earlyOrder, func(v string) bool { return v == tid })
		if u.Name == server {
			hit = &u
		}
	}
	tell := hit != nil && !w.told
	if tell {
		w.told = true
	}
	afStartup.mu.Unlock()
	if tell {
		reportAFFailure(session, *hit)
	}
}

// forgetAFStartup drops a thread's watch when its handle goes (DropHandle). A thread that is
// loaded again later starts its servers again, and a failure then is a new one worth telling.
func forgetAFStartup(tid string) {
	afStartup.mu.Lock()
	delete(afStartup.watch, tid)
	afStartup.mu.Unlock()
}

// reportAFFailure logs and hands the failure on, off the caller's goroutine: the caller may be
// the readLoop, which must not wait on a log write, and the hook's notice resumes the session
// through the handle that readLoop serves.
func reportAFFailure(session string, u mcpStartupUpdate) {
	hook := AFServerFailed
	go func() {
		reason := afFailureReason(u.Error)
		log.Printf("codex managed: %s: af MCP server %s failed to start on thread %s; the session has no af_* tools: %s",
			session, u.Name, u.ThreadID, reason)
		if hook != nil {
			hook(session, u.Name, reason)
		}
	}()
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
