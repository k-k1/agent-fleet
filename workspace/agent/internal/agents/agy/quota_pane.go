package agy

// A quota-refused turn in an agy Terminal session.
//
// agy has no hook for a failed turn, and not every build records the refusal in its conversation DB,
// so a live session's evidence is the line the TUI draws as the last thing of the turn. The sweep's
// usage-limit capability reads it from the pane, and the banner counts only when it is the LAST
// thing in the transcript above the composer: a newer successful turn draws its reply below an
// older refusal that is still on screen, and booking a resume against that refusal would send a
// prompt onto unrelated work.
//
// Where the build records the refusal (1.5.20 writes an error step), that step is what a stopped
// session is judged by (stoppedAtQuotaLimit) and what reports the turn as failed (turnFailure). The
// pane never does: it can lag the conversation or not be readable, and one wrong read would tell a
// finished turn as a failed one.

import (
	"database/sql"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// quotaBannerLines bounds how many transcript lines the banner may be wrapped over, its
// "Error ID" line included, which itself takes two lines at 40 columns.
const quotaBannerLines = 6

// The banner is matched with every whitespace character removed: the TUI wraps it at a width
// of its own, and a break can fall between words, inside a word or inside a number. Detection and
// the reset instant read the same compact text, so they cannot disagree about a wrap.
//
// head: optional glyphs and an "error:" label, then the phrase, at the very start. A markdown
// quote or bullet (">", "-", "*"), a prompt echo and a sentence that merely mentions the phrase
// all have something else in front of it. tail: the upgrade hint and the countdown, either of
// them optional but not both, then the "Error ID" agy draws under the banner, which stripErrorID
// removes first; anything else is a newer line of the transcript.
var (
	quotaHeadRe  = regexp.MustCompile(`(?i)^(?:[^\p{L}\p{N}>\-*+•])*(?:(?:error|warning)[:]?)?individualquotareached`)
	quotaTailRe  = regexp.MustCompile(`(?i)^[.:,]*(?:pleaseupgradeyoursubscriptiontoincreaseyourlimits\.?)?(?:resetsin(?:\d+[a-z]+)+\.?)?$`)
	quotaResetRe = regexp.MustCompile(`(?i)resetsin((?:\d+[a-z]+)+)`)
	quotaErrIDRe = regexp.MustCompile(`(?i)errorid:[0-9a-f]+(?:-[0-9a-f]+)*$`)
)

// stripErrorID drops the trailing "Error ID: <uuid>-<n>" from compact banner text. Without it the
// real banner never matched: the ID follows the countdown, so the tail read as a newer line.
// Detection and the countdown both read the stripped text, so a countdown with no period before
// the ID cannot swallow its letters as a unit.
func stripErrorID(c string) string {
	return quotaErrIDRe.ReplaceAllString(c, "")
}

func compact(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// quotaRefusalSource is the episode's Source for a reset read off the banner.
const quotaRefusalSource = "agy:quota-banner"

// contentLine is one non-blank transcript line, trimmed. inEcho: the line reads as the continuation
// of a prompt echo (inPromptEcho).
type contentLine struct {
	text   string
	inEcho bool
}

// contentAboveComposer returns the non-blank transcript lines just above the idle composer,
// oldest first. The composer is the footer, its rules and exactly ONE input row: a second row
// starting with ">" above it is the echo of a user prompt, a turn boundary that ends the
// search for the refusal of the turn before it. A dismissable notice between the transcript and
// the composer is skipped, and viaNotice says so. ok=false without the idle footer.
func contentAboveComposer(frame string) (content []contentLine, viaNotice, ok bool) {
	if !hasIdleFooter(frame) {
		return nil, false, false
	}
	lines := strings.Split(strings.TrimRight(frame, "\n "), "\n")
	i := len(lines) - 1
	skip := func() {
		for ; i >= 0; i-- {
			if t := strings.TrimSpace(lines[i]); t != "" && !isRule(t) {
				return
			}
		}
	}
	skip()
	if i >= 0 && strings.Contains(lines[i], "? for shortcuts") {
		i--
	}
	skip()
	if i >= 0 && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
		i--
	}
	skip()
	for i >= 0 && isNoticeDismiss(lines[i]) {
		j := i - 1
		for ; j >= 0 && strings.HasPrefix(strings.TrimSpace(lines[j]), noticeBar); j-- {
		}
		// The notice has no first line of its own, so a reply drawn with the same bar just above it
		// is skipped with it. A block touching the transcript is kept (agy leaves blank lines
		// there); for one set off, the caller asks the conversation (bannerRecorded).
		if j >= 0 && strings.TrimSpace(lines[j]) != "" && !isRule(strings.TrimSpace(lines[j])) {
			break
		}
		i = j
		viaNotice = true
		skip()
	}
	for ; i >= 0 && len(content) < quotaBannerLines; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" && !isRule(t) {
			content = append([]contentLine{{t, inPromptEcho(lines, i)}}, content...)
		}
	}
	return content, viaNotice, true
}

// inPromptEcho: line i is indented, and so is every line from it up to the nearest one that starts
// with ">" (or the top of the frame, which can cut a long echo off). agy draws the echo of a
// multi-line prompt so, and its own banner at the left edge (measured on 1.5.20), so a banner the
// user pasted into a prompt is told from a refusal by the indentation.
func inPromptEcho(lines []string, i int) bool {
	for ; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, ">") {
			return true
		}
		if strings.TrimLeftFunc(lines[i], unicode.IsSpace) == lines[i] {
			return false
		}
	}
	return true
}

// quotaBannerInFrame returns the refusal text, and only that, when the frame's newest
// transcript content just above the idle composer is agy's quota banner. ok=false for a frame
// without the idle footer (a turn running, a prompt waiting), a banner with anything after it,
// a line that quotes the phrase, and no banner.
func quotaBannerInFrame(frame string) (text string, ok bool) {
	text, _, ok = quotaBannerSeen(frame)
	return text, ok
}

// quotaBannerSeen is quotaBannerInFrame that also says whether the frame alone leaves it doubtful
// that the banner is the newest turn's refusal: a notice was skipped to reach it, or it stands where
// the echo of a multi-line prompt does.
func quotaBannerSeen(frame string) (text string, doubtful, ok bool) {
	content, viaNotice, ok := contentAboveComposer(frame)
	if !ok {
		return "", false, false
	}
	// Newest candidate first: the banner may be wrapped over several lines.
	for k := len(content) - 1; k >= 0; k-- {
		joined := content[k].text
		for _, l := range content[k+1:] {
			joined += " " + l.text
		}
		c := stripErrorID(compact(joined))
		loc := quotaHeadRe.FindStringIndex(c)
		if loc == nil {
			continue
		}
		if tail := c[loc[1]:]; quotaTailRe.MatchString(tail) && strings.Trim(tail, ".:,") != "" {
			return joined, viaNotice || content[k].inEcho, true
		}
	}
	return "", false, false
}

// quotaResetIn is the countdown of a banner, ok=false when it names none (or a unit it does not
// know).
func quotaResetIn(text string) (time.Duration, bool) {
	m := quotaResetRe.FindStringSubmatch(stripErrorID(compact(text)))
	if m == nil {
		return 0, false
	}
	d := resetDuration(strings.Join(resetPartRe.FindAllString(m[1], -1), " "))
	return d, d > 0
}

// noticeBar is the left bar of the dismissable notice agy draws just above the composer (a new
// model announcement, measured on 1.5.20 after a relaunch with --conversation). The notice is no
// transcript content: without skipping it the refusal above it never reads as the newest line,
// and a session at its limit after a stop and a start is never detected again.
const noticeBar = "┃"

// isNoticeDismiss: the line is a notice's last one, "┃ esc to dismiss". Only a bar block that
// ends so is skipped; any other bar line (a quote in a reply) stays transcript content.
func isNoticeDismiss(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, noticeBar) && strings.TrimSpace(strings.TrimPrefix(t, noticeBar)) == "esc to dismiss"
}

func isRule(t string) bool { return strings.Trim(t, "─━-═ ") == "" }

// quotaNow is the clock of the first sighting, read when the pane was actually captured (not the
// sweep's start time, which a slow earlier session can leave seconds behind).
var quotaNow = time.Now

// sessionQuotaBanner is the session's refusal in frame. A doubtful banner also needs the
// conversation to name that refusal as its newest step (bannerRecorded): a reply drawn with the
// notice's bar would have been skipped with the notice, and a prompt that quotes the banner is
// drawn like one. On a build that records no such step a doubtful banner is not read.
// shown says the frame itself has the banner, whatever the conversation says.
func sessionQuotaBanner(m session.Meta, frame string) (text string, shown, ok bool) {
	text, doubtful, shown := quotaBannerSeen(frame)
	if !shown {
		return "", false, false
	}
	if doubtful && !bannerRecorded(m, text) {
		return "", true, false
	}
	return text, true, true
}

// bannerRecorded: the conversation's newest step is the refusal the banner shows, an error
// step whose message carries the same phrase and countdown (measured on 1.5.20: agy records the
// RESOURCE_EXHAUSTED text there). A newer reply or tool step, an older refusal with another
// countdown, or a conversation that cannot be read all answer false.
func bannerRecorded(m session.Meta, banner string) bool {
	r, ok := lastStep(m)
	if !ok {
		return false
	}
	step, ok := refusalStep(r)
	if !ok {
		return false
	}
	reset := strings.ToLower(quotaResetRe.FindString(stripErrorID(compact(banner))))
	if reset == "" {
		return true
	}
	// Whole countdown only: "resetsin1h5m" must not match inside "resetsin1h5m42s".
	return regexp.MustCompile(regexp.QuoteMeta(reset) + `(?:[^0-9a-z]|$)`).MatchString(step)
}

// refusalStep is the compact lower-case text of a step that records a quota refusal.
func refusalStep(r lastStepRow) (text string, ok bool) {
	if r.stepType != stepTypeError || r.status != stepStatusDone {
		return "", false
	}
	text = strings.ToLower(compact(string(r.payload)))
	return text, strings.Contains(text, "individualquotareached")
}

// stepResetRe is the countdown in a refusal step's message, where nothing wraps it.
var stepResetRe = regexp.MustCompile(`(?i)resets\s+in\s+(\d+[dhms](?:\s*\d+[dhms])*)`)

// refusalText is the refusal told to the user. It is put together from the phrase and the countdown
// rather than cut out of the payload, which can carry anything else the server sent.
func refusalText(payload []byte) string {
	text := "Individual quota reached."
	if m := stepResetRe.FindSubmatch(payload); m != nil {
		text += " Resets in " + string(m[1]) + "."
	}
	return text
}

// stoppedAtQuotaLimit is agents.UsageLimitTraits.StoppedAtLimit: with no pane left to read, the
// conversation's newest step must be the refusal itself. An agy build that records no such step
// answers false. The conversation is not captured here: a stopped session adopts none.
func stoppedAtQuotaLimit(m session.Meta) (agents.LimitKind, bool) {
	r, ok := lastStepOf(sids.Read(session.UUID(m.Dir, m.Name)))
	if !ok {
		return agents.LimitWindow, false
	}
	_, refused := refusalStep(r)
	return agents.LimitWindow, refused
}

// refusalID is agents.UsageLimitTraits.RefusalID: refusedRequest, unless the conversation records
// another refusal than the pane shows. The pane can lag the conversation, and the reset is read off
// the pane: the newer refusal must not be weighed with the older one's countdown.
func refusalID(m session.Meta) (string, bool) {
	id, ok := refusedRequest(m)
	if !ok {
		return "", false
	}
	if r, ok := lastStep(m); ok {
		if _, recorded := refusalStep(r); recorded {
			text, shown := quotaBannerInFrame(capturePaneFrame(session.TmuxName(m.Name)))
			if !shown || !bannerRecorded(m, text) {
				return "", false
			}
		}
	}
	return id, true
}

// refusedRequest is the conversation and its newest user step, which is the request the newest
// refusal answered. The banner's countdown cannot stand in for it: it is relative, so the same
// quota refuses the next request with another text.
func refusedRequest(m session.Meta) (string, bool) {
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	idx, ok := newestUserStep(conv)
	if !ok {
		return "", false
	}
	return conv + ":" + strconv.Itoa(idx), true
}

// paneQuotaBanner is sessionQuotaBanner on the session's live pane.
func paneQuotaBanner(m session.Meta) (string, bool) {
	text, _, ok := sessionQuotaBanner(m, capturePaneFrame(session.TmuxName(m.Name)))
	return text, ok
}

// quotaSeen remembers when each session's current banner was first read. The countdown is
// relative to when the refusal was drawn, which nothing records (the conversation DB's writes
// say nothing about it), so the first sighting is the base: never earlier than the refusal, so
// a resume booked from it is late by at most one sweep, never early.
var quotaSeen = struct {
	sync.Mutex
	m map[string]quotaSighting
}{m: map[string]quotaSighting{}}

// quotaSighting's request is the refusal's refusedRequest, "" while it could not be read: a later
// request refused with the very same countdown is a sighting of its own.
type quotaSighting struct {
	text, request string
	at            time.Time
}

func firstSeenQuota(m session.Meta, text string, now time.Time) time.Time {
	name := m.Name
	request, _ := refusedRequest(m)
	quotaSeen.Lock()
	defer quotaSeen.Unlock()
	// Keyed by the compact text: a resize that wraps the same banner differently is the same refusal.
	key := compact(text)
	if e, ok := quotaSeen.m[name]; ok && e.text == key && (e.request == request || e.request == "" || request == "") {
		if e.request == "" {
			e.request = request
			quotaSeen.m[name] = e
		}
		return e.at
	}
	quotaSeen.m[name] = quotaSighting{text: key, request: request, at: now}
	return now
}

func forgetQuota(name string) {
	quotaSeen.Lock()
	delete(quotaSeen.m, name)
	quotaSeen.Unlock()
}

// atQuotaLimit is agents.UsageLimitTraits.AtLimit: the quota is a window that waiting clears.
// newestTurnFailed is main's own verdict that the newest turn ended in a failure the conversation
// names: an executor error step main recognises (turnFailure), or the Stop hook's error for the
// newest step. Anything main does not recognise (a quota refusal recorded as some other error
// step, an ordinary tool error) is not a failure here, so the banner still decides.
func newestTurnFailed(m session.Meta) bool {
	r, ok := lastStep(m)
	if !ok {
		return false
	}
	if r.stepType == stepTypeError && r.status == stepStatusDone && executorErrorPayload(r.payload) != "" {
		return true
	}
	f, ok := hookExecutorFailure(m, r.conv)
	return ok && f.index == r.idx
}

// newestTurnEnded says the screen may be read as the newest turn's outcome: the state source
// agrees that turn has ended, and the conversation does not already name that turn's own failure,
// which wins over a banner a lagging pane still shows from the turn before.
func newestTurnEnded(m session.Meta) bool {
	return LiveState(m) == "idle" && !newestTurnFailed(m)
}

func atQuotaLimit(m session.Meta) (agents.LimitKind, bool) {
	frame := capturePaneFrame(session.TmuxName(m.Name))
	text, shown, ok := sessionQuotaBanner(m, frame)
	if !ok {
		// Forget the first sighting only on an idle frame that shows the banner gone: a failed
		// capture or an unpainted footer says nothing, and dropping it would move the reset.
		if !shown && hasIdleFooter(frame) {
			forgetQuota(m.Name)
		}
		return agents.LimitWindow, false
	}
	// The screen is only evidence about the newest turn once the state source agrees that turn
	// has ended: a new input that reached the conversation before the pane repainted would
	// otherwise leave the previous turn's refusal looking current.
	if !newestTurnEnded(m) {
		return agents.LimitWindow, false
	}
	firstSeenQuota(m, text, quotaNow())
	return agents.LimitWindow, true
}

// quotaResetAt is agents.UsageLimitTraits.ResetAt: the banner's countdown from its first
// sighting. ok=false when the newest banner names no countdown, so an older one is never read.
func quotaResetAt(m session.Meta, _ bool, _ time.Time) (time.Time, string, bool) {
	text, ok := paneQuotaBanner(m)
	// The same newest-turn condition as AtLimit: a follow-up that books late (auto-resume turned on
	// after the episode opened) must not book from a frame AtLimit rejected.
	if !ok || !newestTurnEnded(m) {
		return time.Time{}, "", false
	}
	d, ok := quotaResetIn(text)
	if !ok {
		return time.Time{}, "", false
	}
	return firstSeenQuota(m, text, quotaNow()).Add(d), quotaRefusalSource, true
}

// ranTurnSince is agents.UsageLimitTraits.RanTurnSince: the session finished a turn successfully
// after the episode opened, so a booked "continue" would land on unrelated work. The evidence is
// the newest executor run ending COMPLETED (field 1 = 4, an Esc cancel is 2) at the last step,
// the conversation written after the episode, and the idle composer on screen. A write alone
// (an input that has just landed, a turn still running, a checkpoint at exit) is not evidence;
// neither is a run that was interrupted.
func ranTurnSince(m session.Meta, at time.Time) bool {
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	if conv == "" || !hasIdleFooter(capturePaneFrame(session.TmuxName(m.Name))) {
		return false
	}
	if mt, ok := dbModTime(conv); !ok || !mt.After(at) {
		return false
	}
	return lastRunCompleted(m, conv, -1)
}

func completedAfterMark(m session.Meta, mark string) bool {
	idx, err := strconv.Atoi(mark)
	if err != nil || idx < 0 {
		return false
	}
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	return conv != "" && lastRunCompleted(m, conv, idx)
}

// executorCompleted is the executor_metadata field 1 of a run that ended normally (measured,
// v1.2.14: 4 completed, 2 canceled).
const executorCompleted = 4

// lastRunCompleted checks that the newest executor run completed at the newest step. A
// nonnegative mark also requires new input so a checkpoint cannot pass off an old run as new.
func lastRunCompleted(m session.Meta, conv string, mark int) bool {
	db, err := sql.Open("sqlite", "file:"+conversationDBPath(conv)+"?mode=ro&_pragma=busy_timeout(3000)")
	if err != nil {
		return false
	}
	defer db.Close()
	// One statement is one snapshot: the run's outcome and end position come from the same
	// executor_metadata row, and the newest step from the same read, so a run recorded between
	// two reads cannot mix an old success with a newer step list. An executor error is a run that
	// completed (field 1 = 4) with an error step last, which is a failed turn, not a successful one.
	var data []byte
	var last, lastType sql.NullInt64
	var newInput bool
	if db.QueryRow(`SELECT (SELECT data FROM executor_metadata ORDER BY idx DESC LIMIT 1),
		(SELECT idx FROM steps ORDER BY idx DESC LIMIT 1),
		(SELECT step_type FROM steps ORDER BY idx DESC LIMIT 1),
		(? < 0 OR EXISTS (SELECT 1 FROM steps WHERE idx > ? AND step_type = ?))`,
		mark, mark, stepTypeUser).Scan(&data, &last, &lastType, &newInput) != nil ||
		!newInput || len(data) == 0 || !last.Valid || !lastType.Valid ||
		(mark >= 0 && lastType.Int64 == stepTypeUser) {
		return false
	}
	kind, found, ok := protoVarintField(data, 1)
	if !ok || !found || kind != executorCompleted {
		return false
	}
	end, found3, ok := protoVarintField(data, 3)
	if !ok || end > math.MaxInt32 {
		return false
	}
	if !found3 {
		end = 0 // proto3 leaves a zero out of the wire (see turnEnd)
	}
	if int64(end) < last.Int64 || int(lastType.Int64) == stepTypeError {
		return false
	}
	failure, ok := hookExecutorFailure(m, conv)
	return !ok || int64(failure.index) != last.Int64
}
