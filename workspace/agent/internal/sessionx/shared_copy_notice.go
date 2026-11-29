package sessionx

// The shared-copy notice (#5453, ADR 0073 decision 7, amendment 2026-11-29): when a parent starts
// a child in the working copy of one of its OTHER children, that sibling is a different session
// from the parent and has no way to know a second session now reads and writes its checkout. The
// Agent tells it, so the rule "no checkout/switch/stash, no rewriting the tree under review" does
// not depend on the parent remembering to relay it.
//
// The notice is the Agent's own (origin notice, like the stalled-tree notice), not a peer message
// from the parent, and it is typed only into a sibling that can take it now: running, idle, nothing
// to answer, no stop-after-turn armed, and seen so on two looks in a row. That keeps it out of every
// queue that counts as a message in flight: the pending-peer spool (a sibling waiting on its user),
// a Managed runtime's held queue (a busy sibling), and with them the stalled-tree watch's quiet
// test and a queue run's close. It also never starts a stopped sibling, never cancels an armed stop,
// and does not depend on the parent still existing when the sibling comes back. Until then the
// notice waits in its own record here, which nothing else reads.
//
// One record per child that was let in, naming the siblings still to be told. It goes once every
// sibling is told, or with its child or its siblings (deleted or archived), or after
// sharedCopyNoticeTTL. A read that fails is not taken for "gone": the record, a meta or the
// directory listing that cannot be read now is looked at again on the next pass.

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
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

const (
	// sharedCopyNoticeTTL bounds how long a stopped sibling's notice waits. Past it the sibling has
	// been stopped for two weeks with auto-archive off, and the share it would be told about is
	// history.
	sharedCopyNoticeTTL = 14 * 24 * time.Hour
	// sharedCopyNoticeBadReads is how many passes a record that exists but does not read survives:
	// a passing I/O error clears well within it, a file that never decodes does not.
	sharedCopyNoticeBadReads = 30
)

// noticeOutcome is what one send came to.
type noticeOutcome int

const (
	noticeSent  noticeOutcome = iota
	noticeRetry               // not delivered, and a later look may succeed
	noticeDrop                // will never be delivered (the session moved, or its kind takes no input)
)

var (
	sharedCopyNoticeMu      sync.Mutex
	sharedCopyNoticeRunning bool
	// sharedCopyNoticeLoops lets tests wait for the loop to end.
	sharedCopyNoticeLoops sync.WaitGroup
	// sharedCopyNoticePoll is the loop's pause between two looks; a stopped sibling costs one
	// liveness read per look.
	sharedCopyNoticePoll = 10 * time.Second
	sharedCopyNoticeNow  = time.Now
	// sharedCopyNoticeKick, sharedCopyNoticeReady and sharedCopyNoticeSend are seams: tests step
	// the loop by hand, stage readiness and capture the sends.
	sharedCopyNoticeKick  = kickSharedCopyNotices
	sharedCopyNoticeReady = func(m session.Meta) bool {
		ready, _ := peerDeliveryReady(m)
		return ready
	}
	sharedCopyNoticeSend = sendSharedCopyNotice

	// noticeState is the loop's memory, guarded by sharedCopyNoticeMu. told holds every
	// child|sibling already told, so a record whose write-back failed does not tell anyone twice
	// while this Agent runs; readyOnce holds the pairs found ready on the previous look; badReads
	// counts the passes a record has failed to read.
	noticeTold      = map[string]bool{}
	noticeReadyOnce = map[string]bool{}
	noticeBadReads  = map[string]int{}
)

// sharedCopyNoticeText is the notice. One line: it is typed into a TUI, where a newline is an Enter.
func sharedCopyNoticeText(parent, child, dir string) string {
	return "[agent-fleet:shared-working-copy] Your parent session " + parent + " started " + child +
		" in your working copy (" + dir + "): from now on it shares your checkout, index and branch. " +
		"Do not checkout, switch, stash, reset or change branches, and do not rewrite commits it may be " +
		"reading (no rebase, no amend). Stage and commit explicitly by path (git add <path>; " +
		"git commit <path> -m ...), never git add -A / commit -a. This is a notice from Agent Fleet; no reply is needed."
}

// queueSharedCopyNotice records that siblings must hear about child, and starts the delivery. The
// write is tried a few times: the child is already running, and a lost record is a sibling never
// told.
func queueSharedCopyNotice(parent, child, dir string, siblings []string) {
	if len(siblings) == 0 || !session.ValidName(child) {
		return
	}
	rec := sharedCopyNoticeRec{Parent: parent, Dir: dir, Siblings: append([]string(nil), siblings...),
		QueuedAt: sharedCopyNoticeNow()}
	var err error
	for i := 0; i < 3; i++ {
		sharedCopyNoticeMu.Lock()
		err = sharedCopyNotices.Write(child, rec)
		sharedCopyNoticeMu.Unlock()
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		log.Printf("shared-copy notice: %s: not recorded for %v: %v", child, siblings, err)
		return
	}
	sharedCopyNoticeKick()
}

// ResumeSharedCopyNotices runs at Agent boot: a sibling still to be told is told after a restart.
// The loop is started unconditionally; with nothing recorded it ends on its first pass, and a
// listing that fails at boot keeps it going rather than reading as "nothing recorded".
func ResumeSharedCopyNotices() {
	sharedCopyNoticeKick()
}

// sharedCopyNoticeKeys lists the children with a record (the staging directory is skipped). An
// absent directory is an empty list; any other listing failure is an error, never "none".
func sharedCopyNoticeKeys() ([]string, error) {
	ents, err := os.ReadDir(sharedCopyNotices.Dir())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var keys []string
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		keys = append(keys, strings.TrimSuffix(e.Name(), ".json"))
	}
	return keys, nil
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
// queue writes under, so a record written while it decides to end is never left without a loop.
func runSharedCopyNotices() {
	defer sharedCopyNoticeLoops.Done()
	for {
		if sharedCopyNoticeStep() == 0 {
			sharedCopyNoticeMu.Lock()
			if keys, err := sharedCopyNoticeKeys(); err == nil && len(keys) == 0 {
				sharedCopyNoticeRunning = false
				sharedCopyNoticeMu.Unlock()
				return
			}
			sharedCopyNoticeMu.Unlock()
		}
		time.Sleep(sharedCopyNoticePoll)
	}
}

// sharedCopyNoticeStep looks at every record once and returns how many are left (a listing that
// fails counts as one left, so the loop keeps going).
func sharedCopyNoticeStep() int {
	keys, err := sharedCopyNoticeKeys()
	if err != nil {
		log.Printf("shared-copy notice: listing: %v", err)
		return 1
	}
	left := 0
	for _, child := range keys {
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
		if _, err := os.Stat(sharedCopyNotices.Path(child)); errors.Is(err, fs.ErrNotExist) {
			return false
		}
		sharedCopyNoticeMu.Lock()
		noticeBadReads[child]++
		n := noticeBadReads[child]
		sharedCopyNoticeMu.Unlock()
		if n < sharedCopyNoticeBadReads {
			return true
		}
		log.Printf("shared-copy notice: %s: dropped (the record has not read for %d passes)", child, n)
		removeSharedCopyNotice(child)
		return false
	}
	sharedCopyNoticeMu.Lock()
	delete(noticeBadReads, child)
	sharedCopyNoticeMu.Unlock()
	drop := func(why string) bool {
		log.Printf("shared-copy notice: %s: dropped for %v (%s)", child, rec.Siblings, why)
		removeSharedCopyNotice(child)
		return false
	}
	if sharedCopyNoticeNow().Sub(rec.QueuedAt) > sharedCopyNoticeTTL {
		return drop("expired")
	}
	switch m, st := session.ReadMetaState(child); {
	case st == session.MetaAbsent || st == session.MetaOK && m.Archived:
		return drop("the session that shares the copy is gone or archived")
	case st == session.MetaUnreadable:
		return true
	}
	var pending []string
	for _, sib := range rec.Siblings {
		key := child + "|" + sib
		m, st := session.ReadMetaState(sib)
		if st == session.MetaAbsent || st == session.MetaOK && m.Archived {
			continue
		}
		sharedCopyNoticeMu.Lock()
		told := noticeTold[key]
		sharedCopyNoticeMu.Unlock()
		if told {
			continue
		}
		if st == session.MetaUnreadable || !sharedCopyNoticeTakes(key, m) {
			pending = append(pending, sib)
			continue
		}
		switch sharedCopyNoticeSend(sib, sharedCopyNoticeText(rec.Parent, child, rec.Dir)) {
		case noticeSent:
			sharedCopyNoticeMu.Lock()
			noticeTold[key] = true
			sharedCopyNoticeMu.Unlock()
		case noticeRetry:
			pending = append(pending, sib)
		}
	}
	if len(pending) == 0 {
		removeSharedCopyNotice(child)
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

// sharedCopyNoticeTakes reports whether the sibling can take the notice now: no stop-after-turn
// armed (typed input would cancel it) and ready on this look and the one before, so a read caught
// while an answer resumes a turn is not taken for idle (the pending-peer loop's rule).
func sharedCopyNoticeTakes(key string, m session.Meta) bool {
	ready := m.StopAfterTurnAt == "" && sharedCopyNoticeReady(m)
	sharedCopyNoticeMu.Lock()
	defer sharedCopyNoticeMu.Unlock()
	before := noticeReadyOnce[key]
	noticeReadyOnce[key] = ready
	if ready && before {
		delete(noticeReadyOnce, key)
		return true
	}
	return false
}

// removeSharedCopyNotice removes child's record and forgets what the loop kept about it.
func removeSharedCopyNotice(child string) {
	sharedCopyNotices.Remove(child)
	sharedCopyNoticeMu.Lock()
	defer sharedCopyNoticeMu.Unlock()
	delete(noticeBadReads, child)
	for k := range noticeTold {
		if strings.HasPrefix(k, child+"|") {
			delete(noticeTold, k)
		}
	}
	for k := range noticeReadyOnce {
		if strings.HasPrefix(k, child+"|") {
			delete(noticeReadyOnce, k)
		}
	}
}

// sendSharedCopyNotice types the notice into the sibling as an Agent notice, recorded the way the
// stalled-tree notice is (before the send, so the mirror badges the turn from its first poll). A
// refusal is retried on a later look unless it can never clear.
func sendSharedCopyNotice(sibling, text string) noticeOutcome {
	recordInjection(sibling, text, TurnSourceNotice)
	err := injectSessionPrompt(sibling, text, agents.Origin{Kind: agents.OriginNotice})
	if err == nil {
		recordFleetGraphInstruct(sibling, TurnSourceNotice, "", "", text)
		log.Printf("shared-copy notice: %s: told", sibling)
		return noticeSent
	}
	var moved *lifegate.MovedError
	if errors.Is(err, errInjectTargetForbidden) || errors.As(err, &moved) {
		log.Printf("shared-copy notice: %s: not told: %v", sibling, err)
		return noticeDrop
	}
	return noticeRetry
}
