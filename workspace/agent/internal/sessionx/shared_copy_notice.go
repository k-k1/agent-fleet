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
//
// An Agent that dies after a sibling took the notice and before the record said so leaves a record
// that still names that sibling. The notice therefore carries an id that survives the restart
// (sharedCopyNoticeOpening), and for a record an earlier Agent queued the receiving side is asked
// before the send: a sibling whose own conversation holds the id has been told (noticeReceipt).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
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
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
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
	// sharedCopyNoticeReceiptReads is how many times a sibling's conversation may fail to read
	// before the notice is sent without that evidence: told twice is better than never told.
	sharedCopyNoticeReceiptReads = 10
	// sharedCopyNoticeLastCall is the end of the TTL in which a conversation that does not read no
	// longer holds the notice back: it is longer than those looks take, so waiting for a read never
	// lets the record expire under a sibling that could have been told.
	sharedCopyNoticeLastCall = time.Hour
)

// receipt is what a sibling's own conversation says about a notice.
type receipt int

const (
	receiptAbsent     receipt = iota
	receiptFound              // the sibling has it
	receiptUnreadable         // the conversation could not be read now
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
	sharedCopyNoticeSend    = sendSharedCopyNotice
	sharedCopyNoticeReceipt = noticeReceipt

	// The loop's memory, guarded by sharedCopyNoticeMu. noticeTold holds every child|sibling
	// already told, so a record whose write-back or removal failed does not tell anyone twice
	// while this Agent runs; noticeReadyOnce holds the pairs found ready on the previous look;
	// noticeBadReads counts the passes a record has failed to decode.
	noticeTold      = map[string]bool{}
	noticeReadyOnce = map[string]bool{}
	noticeBadReads  = map[string]int{}
	// noticeUnwritten holds a record the create could not write: the loop keeps trying, so a
	// store that is briefly unwritable delays the notice instead of losing it.
	noticeUnwritten = map[string]sharedCopyNoticeRec{}
	// noticeQueuedHere holds the children whose record this Agent queued. noticeTold answers for
	// those; any other record comes from an earlier Agent, which may have told a sibling and died.
	noticeQueuedHere = map[string]bool{}
	// noticeReceiptMiss counts, per child|sibling, the conversation reads that failed.
	noticeReceiptMiss = map[string]int{}
)

// sharedCopyNoticeOpening is how the notice starts and what a receipt is recognised by. The id is
// the child's name: it is the record's key, so it outlives the Agent, and a sibling gets one notice
// per child. The sentence after it belongs to the match because the bare tag can be quoted by
// someone telling the sibling about it. Keep it free of anything JSON escapes: logHolds looks for it
// in raw logs. Rewording it makes a notice sent just before an update look undelivered after it.
func sharedCopyNoticeOpening(parent, child string) string {
	return "[agent-fleet:shared-working-copy id=" + child + "] Your parent session " + parent +
		" started " + child + " in your working copy ("
}

// sharedCopyNoticeText is the notice. One line: it is typed into a TUI, where a newline is an Enter.
func sharedCopyNoticeText(parent, child, dir string) string {
	return sharedCopyNoticeOpening(parent, child) + dir + "): from now on it shares your checkout, index and branch. " +
		"Do not checkout, switch, stash, reset or change branches, and do not rewrite commits it may be " +
		"reading (no rebase, no amend). Stage and commit explicitly by path (git add <path>; " +
		"git commit <path> -m ...), never git add -A / commit -a. This is a notice from Agent Fleet; no reply is needed."
}

// queueSharedCopyNotice records that siblings must hear about child, and starts the delivery. A
// write that fails is kept in memory and retried by the loop: the child is already running, and a
// lost record is a sibling never told.
func queueSharedCopyNotice(parent, child, dir string, siblings []string) {
	if len(siblings) == 0 || !session.ValidName(child) {
		return
	}
	rec := sharedCopyNoticeRec{Parent: parent, Dir: dir, Siblings: append([]string(nil), siblings...),
		QueuedAt: sharedCopyNoticeNow()}
	sharedCopyNoticeMu.Lock()
	noticeQueuedHere[child] = true
	if err := sharedCopyNotices.Write(child, rec); err != nil {
		log.Printf("shared-copy notice: %s: not recorded yet for %v (retrying): %v", child, siblings, err)
		noticeUnwritten[child] = rec
	}
	sharedCopyNoticeMu.Unlock()
	sharedCopyNoticeKick()
}

// noticeSessionGone reports whether a session's meta says it is deleted or archived, so there is
// no one left to tell or to tell for. An unreadable meta is not "gone": it is looked at again on the next pass.
func noticeSessionGone(m session.Meta, st session.MetaState) bool {
	return st == session.MetaAbsent || st == session.MetaOK && m.Archived
}

// writeUnwrittenNotices retries the records a create could not write and reports how many still
// wait. One that a written record would be dropped for (expired, its child gone or archived, or
// every sibling it would tell gone or archived) is dropped here too, and a sibling that is gone
// is taken off before the write, so a store that stays unwritable does not keep the loop retrying
// a record nobody is left to receive.
func writeUnwrittenNotices() int {
	sharedCopyNoticeMu.Lock()
	defer sharedCopyNoticeMu.Unlock()
	for child, rec := range noticeUnwritten {
		m, st := session.ReadMetaState(child)
		if sharedCopyNoticeNow().Sub(rec.QueuedAt) > sharedCopyNoticeTTL || noticeSessionGone(m, st) {
			log.Printf("shared-copy notice: %s: dropped the unwritten record for %v", child, rec.Siblings)
			delete(noticeUnwritten, child)
			delete(noticeQueuedHere, child)
			continue
		}
		var pending []string
		for _, sib := range rec.Siblings {
			if sm, sst := session.ReadMetaState(sib); !noticeSessionGone(sm, sst) {
				pending = append(pending, sib)
			}
		}
		if len(pending) == 0 {
			log.Printf("shared-copy notice: %s: dropped the unwritten record (every sibling in %v is gone or archived)", child, rec.Siblings)
			delete(noticeUnwritten, child)
			delete(noticeQueuedHere, child)
			continue
		}
		rec.Siblings = pending
		noticeUnwritten[child] = rec
		if err := sharedCopyNotices.Write(child, rec); err == nil {
			delete(noticeUnwritten, child)
		}
	}
	return len(noticeUnwritten)
}

// forgetReadyLooks breaks the run of ready looks of child's siblings (every child's, for ""): a
// pass that could not look at them is no look, so "two in a row" cannot straddle it.
func forgetReadyLooks(child string) {
	sharedCopyNoticeMu.Lock()
	defer sharedCopyNoticeMu.Unlock()
	for k := range noticeReadyOnce {
		if child == "" || strings.HasPrefix(k, child+"|") {
			delete(noticeReadyOnce, k)
		}
	}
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
			if keys, err := sharedCopyNoticeKeys(); err == nil && len(keys) == 0 && len(noticeUnwritten) == 0 {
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
	left := writeUnwrittenNotices()
	keys, err := sharedCopyNoticeKeys()
	if err != nil {
		log.Printf("shared-copy notice: listing: %v", err)
		forgetReadyLooks("")
		return left + 1
	}
	for _, child := range keys {
		if sharedCopyNoticeStepOne(child) {
			left++
		}
	}
	return left
}

// sharedCopyNoticeStepOne handles one record and reports whether it is still there.
func sharedCopyNoticeStepOne(child string) bool {
	// Read here rather than through the store, which answers "no record" for a read error and a
	// file that does not decode alike: the first is retried for as long as it lasts, the second is
	// dropped after sharedCopyNoticeBadReads passes.
	b, err := os.ReadFile(sharedCopyNotices.Path(child))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		forgetReadyLooks(child)
		return true
	}
	var rec sharedCopyNoticeRec
	if err := json.Unmarshal(b, &rec); err != nil {
		forgetReadyLooks(child)
		sharedCopyNoticeMu.Lock()
		noticeBadReads[child]++
		n := noticeBadReads[child]
		sharedCopyNoticeMu.Unlock()
		if n < sharedCopyNoticeBadReads {
			return true
		}
		log.Printf("shared-copy notice: %s: dropped (the record has not decoded for %d passes)", child, n)
		return !removeSharedCopyNotice(child)
	}
	sharedCopyNoticeMu.Lock()
	delete(noticeBadReads, child)
	sharedCopyNoticeMu.Unlock()
	drop := func(why string) bool {
		log.Printf("shared-copy notice: %s: dropped for %v (%s)", child, rec.Siblings, why)
		return !removeSharedCopyNotice(child)
	}
	if sharedCopyNoticeNow().Sub(rec.QueuedAt) > sharedCopyNoticeTTL {
		return drop("expired")
	}
	switch m, st := session.ReadMetaState(child); {
	case noticeSessionGone(m, st):
		return drop("the session that shares the copy is gone or archived")
	case st == session.MetaUnreadable:
		forgetReadyLooks(child)
		return true
	}
	var pending []string
	for _, sib := range rec.Siblings {
		key := child + "|" + sib
		m, st := session.ReadMetaState(sib)
		if noticeSessionGone(m, st) {
			continue
		}
		sharedCopyNoticeMu.Lock()
		done := noticeTold[key]
		sharedCopyNoticeMu.Unlock()
		if done {
			continue
		}
		if st == session.MetaUnreadable {
			sharedCopyNoticeMu.Lock()
			delete(noticeReadyOnce, key) // a look that read nothing breaks the run of ready looks
			sharedCopyNoticeMu.Unlock()
			pending = append(pending, sib)
			continue
		}
		if !sharedCopyNoticeTakes(key, m) {
			pending = append(pending, sib)
			continue
		}
		told, hold := toldByEarlierAgent(key, child, rec, m)
		if told {
			log.Printf("shared-copy notice: %s: already told about %s before a restart", sib, child)
			sharedCopyNoticeMu.Lock()
			noticeTold[key] = true
			sharedCopyNoticeMu.Unlock()
			continue
		}
		if hold {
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
		return !removeSharedCopyNotice(child)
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
// in force (injectPrompt refuses a notice then; an expired or unreadable arm is none, as for every other
// reader of it) and ready on this look and the one before, so a read caught while an answer
// resumes a turn is not taken for idle (the pending-peer loop's rule).
func sharedCopyNoticeTakes(key string, m session.Meta) bool {
	_, armed := session.StopArmedAt(m, sharedCopyNoticeNow())
	ready := !armed && sharedCopyNoticeReady(m)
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

// toldByEarlierAgent asks the sibling's conversation whether an earlier Agent already delivered
// child's notice. A record this Agent queued is not asked about. hold keeps the notice for a later
// look: the conversation did not read (for a bounded number of looks), or the sibling stopped being
// ready while it was read, which can take long enough for a turn to start.
func toldByEarlierAgent(key, child string, rec sharedCopyNoticeRec, m session.Meta) (told, hold bool) {
	sharedCopyNoticeMu.Lock()
	here := noticeQueuedHere[child]
	sharedCopyNoticeMu.Unlock()
	if here {
		return false, false
	}
	switch sharedCopyNoticeReceipt(m, sharedCopyNoticeOpening(rec.Parent, child)) {
	case receiptFound:
		return true, false
	case receiptUnreadable:
		sharedCopyNoticeMu.Lock()
		noticeReceiptMiss[key]++
		n := noticeReceiptMiss[key]
		sharedCopyNoticeMu.Unlock()
		if n < sharedCopyNoticeReceiptReads && sharedCopyNoticeNow().Sub(rec.QueuedAt) < sharedCopyNoticeTTL-sharedCopyNoticeLastCall {
			return false, true
		}
		log.Printf("shared-copy notice: %s: the conversation did not read (%d looks); telling it without a receipt", m.Name, n)
	}
	return false, !sharedCopyNoticeReady(m)
}

// noticeReceipt looks for opening in what m was sent: the user turns of its whole conversation, and
// the input still queued for it. The transcript is the evidence rather than a mark of the Agent's
// own, because a mark written before the send loses the notice to a crash in between, and one
// written after it is the window this closes. For the same reason a Managed runtime's
// ClientMessageID ledger is not used: codex, opencode and muse record an id at accept, before the
// runtime has the text.
func noticeReceipt(m session.Meta, opening string) receipt {
	var turns []transcript.Turn
	var queued []string
	path := ""
	if r, ok := registeredCap[agents.FullTranscriptReader](m.Kind); ok {
		turns, queued, _ = r.FullMoveSource(m) // the mirror's reader keeps only a tail
	} else {
		td, ok := AgentOf(m.Kind).Transcript(m)
		if !ok {
			return receiptUnreadable
		}
		turns, queued, path = td.Turns, td.Queued, td.Path
	}
	for _, t := range turns {
		if t.Role == "user" && strings.Contains(t.Text, opening) {
			return receiptFound
		}
	}
	for _, q := range queued {
		if strings.Contains(q, opening) {
			return receiptFound
		}
	}
	if strings.HasSuffix(path, ".jsonl") {
		return logHolds(path, opening)
	}
	return receiptAbsent
}

// logHolds looks for opening in the raw JSON lines of a log. Several kinds' parsers stop without an
// error at a line past their buffer (8 MiB), so what came after it is missing from their turns.
func logHolds(path, opening string) receipt {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return receiptAbsent
	}
	if err != nil {
		return receiptUnreadable
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 256<<10)
	for {
		line, err := br.ReadBytes('\n')
		if bytes.Contains(line, []byte(opening)) {
			return receiptFound
		}
		if errors.Is(err, io.EOF) {
			return receiptAbsent
		}
		if err != nil {
			return receiptUnreadable
		}
	}
}

// removeSharedCopyNotice removes child's record and forgets what the loop kept about it, and
// reports whether the record is gone. A removal that fails keeps the memory, so the record left
// behind does not tell its siblings a second time on the next pass.
func removeSharedCopyNotice(child string) bool {
	if err := os.Remove(sharedCopyNotices.Path(child)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("shared-copy notice: %s: remove: %v", child, err)
		return false
	}
	sharedCopyNoticeMu.Lock()
	defer sharedCopyNoticeMu.Unlock()
	delete(noticeBadReads, child)
	delete(noticeQueuedHere, child)
	for k := range noticeReceiptMiss {
		if strings.HasPrefix(k, child+"|") {
			delete(noticeReceiptMiss, k)
		}
	}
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
	return true
}

// sendSharedCopyNotice types the notice into the sibling as an Agent notice, through the same
// injection primitive and with the same records as the watch and stalled-tree notices (recorded
// before the send, so the mirror badges the turn from its first poll). Live only: a Managed sibling
// stopped since it was seen ready is not started again by the notice, which waits for it instead.
func sendSharedCopyNotice(sibling, text string) noticeOutcome {
	recordInjection(sibling, text, TurnSourceNotice)
	err := injectLiveSessionPrompt(sibling, text, agents.Origin{Kind: agents.OriginNotice})
	if err == nil {
		recordFleetGraphInstruct(sibling, TurnSourceNotice, "", "", text)
		log.Printf("shared-copy notice: %s: told", sibling)
		return noticeSent
	}
	m, st := session.ReadMetaState(sibling)
	out := classifyNoticeErr(err, m, st)
	log.Printf("shared-copy notice: %s: not told (%v): %v", sibling, out, err)
	return out
}

// classifyNoticeErr sorts a failed send. A refusal made before anything reached the session is
// retried, and so is a move still running (it may roll back). Dropped: a move that is done, and a
// kind that takes no input — but only on a meta that read, because injectPrompt answers an
// unreadable meta with the same error. A failure after the text went out never comes here:
// injectPrompt already counts it as sent for an Agent notice.
func classifyNoticeErr(err error, m session.Meta, st session.MetaState) noticeOutcome {
	var moved *lifegate.MovedError
	switch {
	case errors.As(err, &moved):
		if moved.Done {
			return noticeDrop
		}
		return noticeRetry
	case errors.Is(err, errInjectTargetForbidden) && st == session.MetaOK && !peerTargetAllowed(m.Kind):
		return noticeDrop
	}
	return noticeRetry
}
