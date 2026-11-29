package sessionx

// The shared-copy notice (#5453, ADR 0073 decision 7, amendment 2026-11-29): when a parent starts
// a child in the working copy of one of its OTHER children, that sibling is a different session
// from the parent and has no way to know a second session now reads and writes its checkout. The
// Agent tells it, as a peer `notice` from the parent, so the rule "no checkout/switch/stash, no
// rewriting the tree under review" does not depend on the parent remembering to relay it.
//
// A live sibling hears it now (a busy one once its turn ends, as any peer message); a stopped one
// hears it once it is running again. The stopped case is deliberately NOT the pending-peer spool:
// everything in that spool counts as a message in flight around its sender and target, which keeps
// the parent's tree from reading as quiet (the stalled-tree watch) and keeps a queue run open
// (QueuedPeersTo) for as long as the sibling stays stopped — up to the spool's day. The record
// here is invisible to both until the sibling is running, and only then goes through /input.
//
// One record per child that was let in, naming the siblings still to be told. A record the Agent
// cannot deliver is dropped with its child or its siblings (deleted or archived) or after
// sharedCopyNoticeTTL; nothing else reads it.

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// sharedCopyNoticeRec is one child's notice: who let it in, where, and who has not heard yet.
type sharedCopyNoticeRec struct {
	Parent   string    `json:"parent"`
	Dir      string    `json:"dir"`
	Siblings []string  `json:"siblings"`
	QueuedAt time.Time `json:"queuedAt"`
}

var sharedCopyNotices = fstore.JSON[sharedCopyNoticeRec](paths.AgentStateDir, "shared-copy-notice", ".json")

// sharedCopyNoticeTTL bounds how long a stopped sibling's notice waits. Past it the sibling has
// been stopped for two weeks with auto-archive off, and the share it would be told about is
// history.
const sharedCopyNoticeTTL = 14 * 24 * time.Hour

var (
	sharedCopyNoticeMu      sync.Mutex
	sharedCopyNoticeRunning bool
	// sharedCopyNoticeLoops lets tests wait for the loop to end.
	sharedCopyNoticeLoops sync.WaitGroup
	// sharedCopyNoticePoll is the loop's pause between two looks; a stopped sibling costs one
	// liveness read per look.
	sharedCopyNoticePoll = 10 * time.Second
	sharedCopyNoticeNow  = time.Now
	// sharedCopyNoticeKick and sharedCopyNoticeSend are seams: tests step the loop by hand and
	// capture the sends instead of typing into a pane.
	sharedCopyNoticeKick = kickSharedCopyNotices
	sharedCopyNoticeSend = sendSharedCopyNotice
)

// sharedCopyNoticeText is the notice body; the peer envelope in front of it names the parent.
// One line: it is typed into a TUI, where a newline is an Enter.
func sharedCopyNoticeText(child, dir string) string {
	return "[agent-fleet:shared-working-copy] Your parent session started " + child +
		" in your working copy (" + dir + "): from now on it shares your checkout, index and branch. " +
		"Do not checkout, switch, stash, reset or change branches, and do not rewrite commits it may be " +
		"reading (no rebase, no amend). Stage and commit explicitly by path (git add <path>; " +
		"git commit <path> -m ...), never git add -A / commit -a."
}

// queueSharedCopyNotice records that siblings must hear about child, and starts the delivery.
func queueSharedCopyNotice(parent, child, dir string, siblings []string) {
	if len(siblings) == 0 || !session.ValidName(child) {
		return
	}
	sharedCopyNoticeMu.Lock()
	err := sharedCopyNotices.Write(child, sharedCopyNoticeRec{Parent: parent, Dir: dir,
		Siblings: append([]string(nil), siblings...), QueuedAt: sharedCopyNoticeNow()})
	sharedCopyNoticeMu.Unlock()
	if err != nil {
		log.Printf("shared-copy notice: %s: not recorded for %v: %v", child, siblings, err)
		return
	}
	sharedCopyNoticeKick()
}

// ResumeSharedCopyNotices runs at Agent boot: a sibling still to be told is told after a restart.
func ResumeSharedCopyNotices() {
	if len(sharedCopyNoticeKeys()) > 0 {
		sharedCopyNoticeKick()
	}
}

// sharedCopyNoticeKeys lists the children with a record (the staging directory is skipped).
func sharedCopyNoticeKeys() []string {
	ents, err := os.ReadDir(sharedCopyNotices.Dir())
	if err != nil {
		return nil
	}
	var keys []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		keys = append(keys, strings.TrimSuffix(e.Name(), ".json"))
	}
	return keys
}

// kickSharedCopyNotices starts the delivery loop unless it runs.
func kickSharedCopyNotices() {
	sharedCopyNoticeMu.Lock()
	defer sharedCopyNoticeMu.Unlock()
	if sharedCopyNoticeRunning {
		return
	}
	sharedCopyNoticeRunning = true
	sharedCopyNoticeLoops.Add(1)
	go runSharedCopyNotices()
}

// runSharedCopyNotices steps until no record is left. The emptiness is re-read under the lock a
// queue takes, so a record written while it decides to end is never left without a loop.
func runSharedCopyNotices() {
	defer sharedCopyNoticeLoops.Done()
	for {
		if sharedCopyNoticeStep() == 0 {
			sharedCopyNoticeMu.Lock()
			if len(sharedCopyNoticeKeys()) == 0 {
				sharedCopyNoticeRunning = false
				sharedCopyNoticeMu.Unlock()
				return
			}
			sharedCopyNoticeMu.Unlock()
		}
		time.Sleep(sharedCopyNoticePoll)
	}
}

// sharedCopyNoticeStep tells every running sibling that has not heard yet and returns how many
// records are left. A sibling that is not running is skipped, never started: being told is not
// worth a turn, and its next start comes soon enough.
func sharedCopyNoticeStep() int {
	left := 0
	for _, child := range sharedCopyNoticeKeys() {
		if sharedCopyNoticeStepOne(child) {
			left++
		}
	}
	return left
}

// sharedCopyNoticeStepOne handles one record and reports whether it is still there.
func sharedCopyNoticeStepOne(child string) bool {
	rec, ok := sharedCopyNotices.Read(child)
	if !ok {
		sharedCopyNotices.Remove(child) // unreadable: nothing in it can be delivered
		return false
	}
	drop := func(why string) bool {
		log.Printf("shared-copy notice: %s: dropped for %v (%s)", child, rec.Siblings, why)
		sharedCopyNotices.Remove(child)
		return false
	}
	if sharedCopyNoticeNow().Sub(rec.QueuedAt) > sharedCopyNoticeTTL {
		return drop("expired")
	}
	if m, ok := session.ReadMeta(child); !ok || m.Archived {
		return drop("the session that shares the copy is gone or archived")
	}
	var pending []string
	for _, sib := range rec.Siblings {
		m, ok := session.ReadMeta(sib)
		if !ok || m.Archived {
			continue
		}
		if !sessionAliveFn(m) || !sharedCopyNoticeSend(rec.Parent, sib, sharedCopyNoticeText(child, rec.Dir)) {
			pending = append(pending, sib)
		}
	}
	if len(pending) == 0 {
		sharedCopyNotices.Remove(child)
		return false
	}
	if len(pending) != len(rec.Siblings) {
		rec.Siblings = pending
		if err := sharedCopyNotices.Write(child, rec); err != nil {
			log.Printf("shared-copy notice: %s: write back: %v", child, err)
		}
	}
	return true
}

// sendSharedCopyNotice sends the notice through /input as a peer `notice` from the parent, marked
// as the Agent's own input, and reports whether it is done with: delivered or queued (2xx), or
// refused in a way a retry will not change. A refusal that may clear (the session is not running
// after all, a dialog only its user can answer, the rate limit, a passing server error) keeps it
// for the next look. Same split as deliverPendingPeer: a 502 may already have reached the
// session, and a second copy is worse than none.
func sendSharedCopyNotice(parent, sibling, text string) bool {
	body, _ := json.Marshal(map[string]string{"prompt": text, "peer_from": parent, "peer_intent": "notice"})
	req, _ := http.NewRequestWithContext(context.WithValue(context.Background(), autoInputKey{}, true),
		http.MethodPost, "/sessions/"+sibling+"/input", bytes.NewReader(body))
	req.SetPathValue("name", sibling)
	rec := &captureWriter{header: http.Header{}}
	HandleSessionInput(rec, req)
	if rec.status >= 200 && rec.status < 300 {
		log.Printf("shared-copy notice: %s: told (from %s)", sibling, parent)
		return true
	}
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.body.Bytes(), &resp)
	keep := rec.status == http.StatusConflict || rec.status == http.StatusTooManyRequests ||
		rec.status == http.StatusInternalServerError && resp.Error.Code != "tmux_failed"
	if !keep {
		log.Printf("shared-copy notice: %s: not told (from %s): %d %s", sibling, parent, rec.status, strings.TrimSpace(rec.body.String()))
	}
	return !keep
}
