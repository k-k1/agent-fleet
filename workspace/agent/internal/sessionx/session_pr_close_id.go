package sessionx

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The identity of a merge or close on a provider whose reads of one close can name different times,
// shared by everything that tells one: the watch engine, the list poll while the engine's state
// cannot be read (tellClosesNow) and the PR feedback tick. Bitbucket names no close time; the PR's
// last update stands in for it, and a comment moves that. GitLab writes the state before the time,
// so a read in between has the close without its time (or with the previous close's). Each teller
// pins the first one it sees on a cursor or a link of its own, so without a shared record two of
// them would put one close under two once keys. GitHub needs none. Gitea is recorded with GitLab.
// A close first read without its time stays under the version it had then; the time is kept beside
// it, or a second close would have nothing to be compared with.
//
// A record follows its PR from the first read that shows it open. A closed PR with no record was
// closed before that, and may have been told under a version nobody can know now (by an Agent from
// before the records): nothing is shared about it, and the list poll leaves it to the engine.
//
// It moves when the PR is read, never when a notification is delivered: a delivery can run after
// the PR was seen open again, and would bring the old close back. It is kept apart from the links
// and from the watch state, because it must hold when the last link is gone and while the watch
// state cannot be read.

// prCloseID is the record of one PR.
type prCloseID struct {
	State string `json:"state"` // branchpr.PR.State: "open", "merged" or "closed"
	// Version is the once key's version of a close: the close time (Bitbucket: the PR's last
	// update) as first read. When that read had none it is "", or untimedVersion and the Spell for a
	// close after a reopen.
	Version string `json:"version,omitempty"`
	// Seen is the close time a later read gave for a close whose Version is no time: "" or one the
	// record made (recordMadeVersion).
	Seen string `json:"seen,omitempty"`
	// After is the newest close time of an earlier close, kept while the PR is open too: this
	// close's time is later, and a reader that has seen no time of its own compares with it.
	After string `json:"after,omitempty"`
	// Spell names the open state that followed a close, "" before the first reopen. It ends the
	// version the record makes for the next close, so that two closes never share one and a record
	// that lost that close with a write can still tell it is the one the engine's cursor holds. The
	// first open read of a process renews it: the PR may have closed and reopened unseen.
	Spell string `json:"spell,omitempty"`
	// HeldRead is set on a close taken over from the engine's cursor whose read named no time: when
	// the cursor's read of it was sent (RFC 3339). A close timed after it is another one.
	HeldRead string `json:"held_read,omitempty"`
	// recorded marks what settlePRCloseID answered from a record, not from the read alone.
	recorded bool
}

// closeSpell is the record's mark for its close (branchpr.PR.CloseSpell), "" without a record.
func (id prCloseID) closeSpell() string {
	if !id.recorded {
		return ""
	}
	return cmp.Or(id.Spell, noSpell)
}

// noSpell marks a recorded close that no reopen preceded.
const noSpell = "-"

// heldRead is HeldRead as a time, zero without one.
func (id prCloseID) heldRead() time.Time {
	at, err := time.Parse(time.RFC3339, id.HeldRead)
	if err != nil {
		return time.Time{}
	}
	return at
}

// heldClose is the close the engine's cursor holds, as far as a record needs it; zero for none.
type heldClose struct {
	version, spell string
	read           time.Time
}

// heldPRClose is what cursor holds of pr's close: none when it is in another state, or timed the
// close earlier than pr says, which makes that one over.
func heldPRClose(subject watch.SubjectID, pr *branchpr.PR, cursor json.RawMessage) heldClose {
	var cur watch.PRCursor
	_ = json.Unmarshal(cursor, &cur)
	if pr == nil || cur.Closed != pr.State || watch.ClosedAgain(prSubjectSource(subject), cur.ClosedSeen, pr.ClosedAt) {
		return heldClose{}
	}
	return heldClose{version: cur.ClosedAt, spell: cur.ClosedSpell, read: cur.ClosedRead}
}

// The versions a record makes for a close whose read names none of its own.
const (
	// afterVersion begins the version of a close first answered with an earlier close's time, which
	// GitLab does until it has written the new one: "after:<that time>#<spell>". Neither the time nor
	// "" would do, since either may be the earlier close's once key, and waiting for the real time
	// would lose a close reopened before it was read. The spell sets apart two such closes after one
	// time (a forge's clock set back).
	afterVersion = "after:"
	// untimedVersion begins the version of a close without a time that follows a reopen:
	// "untimed#<spell>". Under "" it would share the once key of an earlier close without one.
	untimedVersion = "untimed#"
)

// recordMadeVersion reports whether version is one the record made, which names no close time.
func recordMadeVersion(version string) bool {
	return strings.HasPrefix(version, afterVersion) || strings.HasPrefix(version, untimedVersion)
}

// closedSeen is the newest close time the record has for its close, "" when it has none.
func (id prCloseID) closedSeen() string {
	if id.Seen != "" || recordMadeVersion(id.Version) {
		return id.Seen
	}
	return id.Version
}

var prCloseIDs = fstore.JSON[prCloseID](paths.AgentStateDir, "pr-close-id", ".json")

// prCloses holds the records in memory, so a steady poll touches no file. Its lock makes a move of
// a record one step: the list poll and the feedback tick can read the same PR at the same time.
var prCloses struct {
	mu     sync.Mutex
	known  map[string]prCloseKnown // by record key
	pruned time.Time
}

type prCloseKnown struct {
	prCloseID
	// at is when the read that showed State was sent: the first one of a close, the newest one of
	// an open PR. A read older than it that shows another state is late. It is not on disk: every
	// read of this process is newer than one of an earlier process, whatever the wall clock did.
	at time.Time
	// saved is false when the record could not be written; memory is right, not the file.
	saved bool
	// unshared is a closed PR with no record, kept for the order of its reads alone.
	unshared bool
}

// prCloseIDKeep is how long a record is kept after it last moved, as long as the marker of the
// notification put under it (notice.PutOnce): past that neither stops a repeat.
const prCloseIDKeep = 30 * 24 * time.Hour

// errPRReadLate is a read older than the one that showed the PR's present state.
var errPRReadLate = errors.New("the pull request was seen in another state after this read")

func prCloseIDKey(subject watch.SubjectID) string {
	sum := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(sum[:])
}

// prSubjectSource is the provider a PR's subject names.
func prSubjectSource(subject watch.SubjectID) string {
	source, _, _ := strings.Cut(string(subject), ":")
	return source
}

// recordsPRClose reports whether the closes of subject's provider are recorded.
func recordsPRClose(subject watch.SubjectID) bool { return prSubjectSource(subject) != "github" }

// hasPRCloseID reports whether pr is a closed PR whose close needs a record to be named by.
func hasPRCloseID(subject watch.SubjectID, pr *branchpr.PR) bool {
	return pr != nil && recordsPRClose(subject) && (pr.State == "merged" || pr.State == "closed")
}

// prReadAt is when pr was read; a PR built outside the cache carries no time and counts as read now.
func prReadAt(pr *branchpr.PR) time.Time {
	if pr.ObservedAt.IsZero() {
		return time.Now()
	}
	return pr.ObservedAt
}

// loadPRCloseLocked is the record under k, if there is a usable one; a damaged one is none.
// prCloses.mu is held.
func loadPRCloseLocked(k string) (prCloseKnown, bool, error) {
	if known, ok := prCloses.known[k]; ok {
		return known, true, nil
	}
	id, found, err := prCloseIDs.Load(k)
	if errors.Is(err, fstore.ErrDamaged) {
		return prCloseKnown{}, false, nil
	}
	if err != nil || !found {
		return prCloseKnown{}, false, err
	}
	known := prCloseKnown{prCloseID: id, saved: true}
	keepPRCloseLocked(k, known)
	return known, true, nil
}

func keepPRCloseLocked(k string, known prCloseKnown) {
	if prCloses.known == nil {
		prCloses.known = map[string]prCloseKnown{}
	}
	prCloses.known[k] = known
}

// savePRCloseLocked writes id. It is synced, unlike a Store's own Write: a host crash must not
// leave a told close an empty record.
func savePRCloseLocked(k string, id prCloseID) error {
	prunePRCloseIDsLocked(time.Now())
	b, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return agents.WriteFileAtomic(prCloseIDs.Path(k), b, 0o600)
}

// latePRRead reports whether pr is older than known and shows another state.
func latePRRead(known prCloseKnown, pr *branchpr.PR) bool {
	return known.State != pr.State && prReadAt(pr).Before(known.at)
}

// previousCloseTime reports whether closedAt is no later than after, an earlier close's time, on a
// provider whose close time is the close itself.
func previousCloseTime(source, after, closedAt string) bool {
	if !watch.RealCloseTime(source) {
		return false
	}
	was, err := time.Parse(time.RFC3339, after)
	if err != nil {
		return false
	}
	now, err := time.Parse(time.RFC3339, closedAt)
	return err == nil && !now.After(was)
}

// notePRRead takes a read of a PR into its record, and reports whether the read came too late to say
// anything: it is then not to be told, fed to the engine or recorded on a link. Every teller asks
// it first, on every read and not only on a change of a link's state: the link that saw the close
// may be gone.
//
// An open read begins the record and ends the identity of the last close, so that the next one is
// news. A record that could not be written is tried again on the next read; until then memory holds
// it. A closed read moves a record to a new close in settlePRCloseID only; here it can add the time
// of a close that has none. That must happen on every read: a link records the time too, and a teller
// that tells only changes would not come to the record again before the next close.
func notePRRead(subject watch.SubjectID, pr *branchpr.PR) (late bool) {
	closed := hasPRCloseID(subject, pr)
	if !closed && (!recordsPRClose(subject) || pr == nil || pr.State != "open") {
		return false
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(subject)
	known, ok, err := loadPRCloseLocked(k)
	if ok && latePRRead(known, pr) {
		return true
	}
	at := prReadAt(pr)
	if closed {
		switch {
		case err != nil:
		case !ok || (known.unshared && known.State != pr.State):
			keepPRCloseLocked(k, prCloseKnown{prCloseID: prCloseID{State: pr.State}, at: at, unshared: true})
		default:
			seePRCloseTimeLocked(subject, known, pr)
		}
		return false
	}
	wasOpen := ok && known.State == "open"
	if wasOpen && at.Before(known.at) {
		at = known.at
	}
	id := prCloseID{State: "open", After: cmp.Or(known.closedSeen(), known.After), Spell: known.Spell}
	// A zero known.at is a record off disk that no open read of this process has passed.
	renew := (ok && !wasOpen) || (wasOpen && known.at.IsZero() && known.Spell != "")
	if renew {
		id.Spell = rand.Text()
	}
	saved := (wasOpen && known.saved && !renew) || savePRCloseLocked(k, id) == nil // also over one that cannot be read
	keepPRCloseLocked(k, prCloseKnown{prCloseID: id, at: at, saved: saved})
	return false
}

// seePRCloseTimeLocked adds the close time pr gives to a record whose close was pinned without one,
// and writes a closed record again if that failed before. A later time on a close that has one is a
// second close, left to settlePRCloseID. The previous close's time (previousCloseTime) adds nothing,
// nor does a read sent before the one that pinned the close: it may be of an earlier close.
// prCloses.mu is held.
func seePRCloseTimeLocked(subject watch.SubjectID, known prCloseKnown, pr *branchpr.PR) {
	k := prCloseIDKey(subject)
	if known.unshared || known.State != pr.State || prReadAt(pr).Before(known.at) {
		return
	}
	switch {
	case known.closedSeen() == "" && pr.ClosedAt != "" &&
		!previousCloseTime(prSubjectSource(subject), known.After, pr.ClosedAt) &&
		!watch.ClosedSince(prSubjectSource(subject), pr.ClosedAt, known.heldRead()):
		known.Seen = pr.ClosedAt
	case known.saved:
		return
	}
	known.saved = savePRCloseLocked(k, known.prCloseID) == nil
	keepPRCloseLocked(k, known)
}

// recallPRCloseTime gives a closed record that has no time for its close the oldest one a link of
// the PR recorded: the write of that time can fail before the process ends, and a record written
// before times were kept has none. Without it a second close read next is taken for the first one's
// time. Only a time the link read after the record was last written is of this close; an older one
// can be an earlier close's, and a newer one a later close that nothing read open: so is one after
// the time any of reads, the poll's reads of the PR, gives. links is asked only when the record
// needs a time.
func recallPRCloseTime(subject watch.SubjectID, pr *branchpr.PR, reads []*branchpr.PR, links func() []session.WorkItemLink) {
	source := prSubjectSource(subject)
	if !hasPRCloseID(subject, pr) || !watch.RealCloseTime(source) {
		return
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(subject)
	known, ok, err := loadPRCloseLocked(k)
	if err != nil || !ok || !known.saved || known.State != pr.State || known.closedSeen() != "" {
		return
	}
	fi, err := os.Stat(prCloseIDs.Path(k))
	if err != nil {
		return
	}
	var earliestRead time.Time
	for _, r := range reads {
		at, err := time.Parse(time.RFC3339, r.ClosedAt)
		if err != nil || r.State != pr.State || previousCloseTime(source, known.After, r.ClosedAt) {
			continue
		}
		if earliestRead.IsZero() || at.Before(earliestRead) {
			earliestRead = at
		}
	}
	var oldest time.Time
	for _, l := range links() {
		if l.State != pr.State || l.Facts == nil || linkOfAnotherServer(l, source, pr) ||
			previousCloseTime(source, known.After, l.Facts.ClosedAt) {
			continue
		}
		read, err := time.Parse(time.RFC3339, l.Facts.ObservedAt)
		if err != nil || !read.After(fi.ModTime()) {
			continue
		}
		closed, err := time.Parse(time.RFC3339, l.Facts.ClosedAt)
		if err != nil || (!earliestRead.IsZero() && closed.After(earliestRead)) ||
			watch.ClosedSince(source, l.Facts.ClosedAt, known.heldRead()) {
			continue
		}
		if oldest.IsZero() || closed.Before(oldest) {
			oldest, known.Seen = closed, l.Facts.ClosedAt
		}
	}
	if oldest.IsZero() {
		return
	}
	known.saved = savePRCloseLocked(k, known.prCloseID) == nil
	keepPRCloseLocked(k, known)
}

// settlePRCloseID is the record the close of pr goes under: the one kept, else what pr carries,
// which goes on the record if the PR has one. A later close time than the record's, where it is a
// real one, is a second close nobody saw open in between (watch.ClosedAgain). That is written
// before anything is told under it, so a crash between the two leaves the next teller the same
// once key. errPRReadLate means there is nothing to tell; on any other error the version could not
// be read or kept, and telling now could tell the close twice. A record that could not be written
// is still kept in memory and returned beside the error: a later read must not decide the close
// again from the older record.
//
// held is what the engine's cursor has for this close (heldPRClose). A record that says open while
// the cursor holds the close that followed it lost that close with a write, and takes it back: by
// the Spell its version ends with, or, for the empty version of a first close, by the cursor's
// mark. Not for a read timed after the cursor's read, which is of a later close.
func settlePRCloseID(subject watch.SubjectID, pr *branchpr.PR, held heldClose) (prCloseID, error) {
	asRead := prCloseID{State: pr.State, Version: pr.ClosedAt}
	if !hasPRCloseID(subject, pr) {
		return asRead, nil
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(subject)
	known, ok, err := loadPRCloseLocked(k)
	switch {
	case err != nil:
		return prCloseID{}, err
	case ok && latePRRead(known, pr):
		return prCloseID{}, errPRReadLate
	case !ok || known.unshared:
		return asRead, nil
	case known.State == pr.State && !watch.ClosedAgain(prSubjectSource(subject), known.closedSeen(), pr.ClosedAt) &&
		!watch.ClosedSince(prSubjectSource(subject), pr.ClosedAt, known.heldRead()):
		if known.saved {
			known.recorded = true
			return known.prCloseID, nil
		}
	default:
		id := asRead
		id.After = cmp.Or(known.closedSeen(), known.After)
		id.Spell = known.Spell
		reopened := known.State == "open" && known.Spell != ""
		previous := previousCloseTime(prSubjectSource(subject), id.After, pr.ClosedAt)
		lost := known.State == "open" && !watch.ClosedSince(prSubjectSource(subject), pr.ClosedAt, held.read) &&
			(reopened && recordMadeVersion(held.version) && strings.HasSuffix(held.version, "#"+known.Spell) ||
				known.Spell == "" && held.spell == noSpell && held.version == "")
		switch {
		case lost:
			id.Version = held.version
			if !previous {
				id.Seen = pr.ClosedAt
			}
			if id.Seen == "" && !held.read.IsZero() {
				id.HeldRead = held.read.UTC().Format(time.RFC3339)
			}
		case previous:
			id.Version = afterVersion + id.After + "#" + cmp.Or(known.Spell, rand.Text())
		case reopened && pr.ClosedAt == "":
			id.Version = untimedVersion + known.Spell
		}
		known = prCloseKnown{prCloseID: id, at: prReadAt(pr)}
	}
	err = savePRCloseLocked(k, known.prCloseID)
	known.saved = err == nil
	keepPRCloseLocked(k, known)
	known.recorded = true
	return known.prCloseID, err
}

// prReadIsLate is notePRRead's answer for a read already taken in, after other reads were too.
func prReadIsLate(subject watch.SubjectID, pr *branchpr.PR) bool {
	if !recordsPRClose(subject) || pr == nil {
		return false
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	known, ok, _ := loadPRCloseLocked(prCloseIDKey(subject))
	return ok && latePRRead(known, pr)
}

// canTellPRCloseNow reports whether the list poll can tell the close of pr while the watch state
// cannot be read. Except on GitHub it takes a record: without one it may have been told already,
// under a version only the watch state knows. A late read tells nothing, and must not stand in the
// way of another row's newer one.
func canTellPRCloseNow(subject watch.SubjectID, pr *branchpr.PR) bool {
	if !hasPRCloseID(subject, pr) {
		return true
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	known, ok, err := loadPRCloseLocked(prCloseIDKey(subject))
	return err == nil && ok && !known.unshared && !latePRRead(known, pr)
}

// prunePRCloseIDsLocked removes what is past prCloseIDKeep, at most once an hour. An open PR still
// polled gets its record back on its next read. It runs when a record is written, which is what
// makes the directory grow.
func prunePRCloseIDsLocked(now time.Time) {
	if now.Sub(prCloses.pruned) < time.Hour {
		return
	}
	prCloses.pruned = now
	for k, known := range prCloses.known {
		if known.unshared && now.Sub(known.at) >= prReadsKeep {
			delete(prCloses.known, k) // no read older than it is still under way
		}
	}
	entries, err := os.ReadDir(prCloseIDs.Dir())
	if err != nil {
		return
	}
	for _, ent := range entries {
		k, isRecord := strings.CutSuffix(ent.Name(), ".json")
		if ent.IsDir() || !isRecord {
			continue
		}
		if fi, err := ent.Info(); err == nil && now.Sub(fi.ModTime()) >= prCloseIDKeep &&
			os.Remove(filepath.Join(prCloseIDs.Dir(), ent.Name())) == nil {
			delete(prCloses.known, k)
		}
	}
}

// tellPRClose is sendPRNotice for a teller other than the engine, whose events already carry the
// version of the close (observePRRead). It asks the engine's cursor for a close the record lost.
func tellPRClose(s *session.Session, kind, provider, key string, pr *branchpr.PR) bool {
	subject := prSubject(provider, key, pr)
	var held heldClose
	if recordsPRClose(subject) {
		held = heldPRClose(subject, pr, prNoticesEngine().BuiltinCursor(subject))
	}
	id, err := settlePRCloseID(subject, pr, held)
	return err == nil && sendPRNotice(s, kind, subject, provider, key, id.Version, pr)
}
