package sessionx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The merge end of a session's PR (#3131): the notification center hears when the PR of a
// session's branch becomes ready to merge, and when it is merged or closed. The session list
// poll that records the PR link hands each PR to a built-in subscription of the watch engine
// (ADR 0133 step 3), which keeps what was told and delivers to the member; it costs no call of
// its own. The notifications keep the once keys they had before the move, so a notification
// already in the outbox is not put again.

const (
	prReadyNotice  = "pr-ready"
	prMergedNotice = "pr-merged"
	prClosedNotice = "pr-closed"
)

// putPRNotice is replaced in tests: the real one writes the outbox and its once-only marker.
var putPRNotice = notice.PutOnce

// prNoticesSent keeps a key already handed to PutOnce out of it for the life of the process. A
// ready PR stays ready poll after poll, and PutOnce takes a file lock each time it is asked;
// the marker it writes is what stops a repeat across a restart.
var prNoticesSent sync.Map

// prNoticesPurpose names the PR notices' built-in subscriptions on the watch engine.
const prNoticesPurpose = "pr-notices"

var prNoticeTypes = []string{"pr.ready", "pr.merged", "pr.closed"}

// prNoticesEngine is the engine the notices live on, replaced in tests.
var prNoticesEngine = watchEngine

func init() { builtinMemberNotice[prNoticesPurpose] = notifyPRNotices }

// prNoticeHold is one session working on the PR of its branch, seen on this poll.
type prNoticeHold struct {
	name          string
	provider, key string
	link          session.WorkItemLink // the link as it was before this poll
	pr            *branchpr.PR
}

// prHoldBefore orders holds by PR, then the strongest and newest holder first: the one a PR's
// notice names.
func prHoldBefore(a, b prNoticeHold) bool {
	if sa, sb := prSubject(a.provider, a.key, a.pr), prSubject(b.provider, b.key, b.pr); sa != sb {
		return sa < sb
	}
	if ra, rb := session.LinkRoleRank(a.link.Role), session.LinkRoleRank(b.link.Role); ra != rb {
		return ra > rb
	}
	if a.link.At != b.link.At {
		return a.link.At > b.link.At
	}
	return a.name < b.name
}

// prItemID names a PR link's item in any case of its key.
func prItemID(provider, key string) string { return provider + ":" + strings.ToLower(key) }

// prSubject is the watch subject of a PR link, as a session's own watch names it. A forge's also
// names the connection's base URL, which pr's page is under: the same key on a server connected
// later at that host is another PR. One no watch can name (watch.ForgePRSubject) is told all the
// same, under a subject of its own.
func prSubject(provider, key string, pr *branchpr.PR) watch.SubjectID {
	id := prItemID(provider, key)
	fk, ok := session.ParseForgeLinkKey(provider, key)
	if !ok || pr == nil {
		return watch.SubjectID(id)
	}
	base, _ := forgeLinkBase(provider, fk, pr.URL)
	base = "https://" + fk.Host + base
	if s, ok := watch.ForgePRSubject(provider, base, fk.Repo, fk.Number); ok {
		return s
	}
	sum := sha256.Sum256([]byte(id + "|" + base))
	return watch.SubjectID(provider + ":" + hex.EncodeToString(sum[:]))
}

// syncPRNotices makes the PR notices' built-in subscriptions the PRs the poll saw, and feeds
// each its state. A PR several sessions work on is one subscription, for the strongest and
// newest holder, so it is told once.
//
// Merged and closed are news on a change seen from open or draft, and on a first read of a link
// whose PR was closed after the link was made (prClosedSinceLinked): a link first seen already
// merged (a branch checked out after its merge) is history, and so is any link recorded before
// states were. A link recorded open or draft is therefore not baselined, so a merge that
// happened while the Agent was down is still told.
func syncPRNotices(holds []prNoticeHold, now time.Time) {
	// The newest read of each PR is judged and fed for every holder: one poll can hold reads of one
	// PR that name different states or close times.
	read := slices.Clone(holds) // each holder's own read, for a close only that one shows
	newest := map[watch.SubjectID]*branchpr.PR{}
	for _, h := range holds {
		subject := prSubject(h.provider, h.key, h.pr)
		if pr := newest[subject]; pr == nil || h.pr.ObservedAt.After(pr.ObservedAt) {
			newest[subject] = h.pr
		}
	}
	for i, h := range holds {
		holds[i].pr = newest[prSubject(h.provider, h.key, h.pr)]
	}
	sort.SliceStable(holds, func(i, j int) bool { return prHoldBefore(holds[i], holds[j]) })
	var specs []watch.BuiltinSpec
	var fed []prNoticeHold
	for _, h := range holds {
		subject := prSubject(h.provider, h.key, h.pr)
		var baseline []string
		if h.link.State != "open" && h.link.State != "draft" && !prClosedSinceLinked(h.provider, h.pr, h.link, now) &&
			!prClosedAnew(h.provider, h.pr, h.link) {
			baseline = []string{"pr.merged", "pr.closed"}
		}
		spec := watch.BuiltinSpec{
			Subject: subject, Owner: h.name, Ref: h.key, URL: linkURL(h.pr.URL), Types: prNoticeTypes,
			Notify: watch.NotifyMember, Baseline: baseline,
		}
		if n := len(specs); n > 0 && specs[n-1].Subject == subject {
			// The strongest and newest holder owns the PR, unless its close is history and a
			// holder further down was linked before it: that one's close is still news. Only for
			// a PR that is closed: an open PR's notices (ready) stay with the strongest holder.
			if len(specs[n-1].Baseline) > 0 && len(baseline) == 0 && (h.pr.State == "merged" || h.pr.State == "closed") {
				specs[n-1], fed[n-1] = spec, h
			}
			continue
		}
		specs = append(specs, spec)
		fed = append(fed, h)
	}
	e := prNoticesEngine()
	e.SyncBuiltins(prNoticesPurpose, specs)
	// Before the newest read is fed: it moves the record past the earlier close.
	tellEarlierCloses(read, newest, now)
	for _, h := range fed {
		observePRRead(e, prSubject(h.provider, h.key, h.pr), h.pr, now)
	}
}

// tellEarlierCloses tells each merge or close that one of the poll's reads shows and the newest
// read of the PR, the one the engine is fed, shows to be over: two closes read by one poll's rows.
// Only a real close time tells two apart (watch.ClosedAgain); one told before is kept back by its
// once key. reads are the holds as each row read them; newest is per subject. A notice the outbox
// refuses is not tried again: the row's link records that read, so no later poll takes it for news.
func tellEarlierCloses(reads []prNoticeHold, newest map[watch.SubjectID]*branchpr.PR, now time.Time) {
	sort.SliceStable(reads, func(i, j int) bool {
		if a, b := reads[i].pr.ObservedAt, reads[j].pr.ObservedAt; !a.Equal(b) {
			return a.Before(b)
		}
		return prHoldBefore(reads[i], reads[j])
	})
	for _, h := range reads {
		subject := prSubject(h.provider, h.key, h.pr)
		last := newest[subject]
		if (h.pr.State != "merged" && h.pr.State != "closed") || (last.State != "merged" && last.State != "closed") ||
			!watch.ClosedAgain(h.provider, h.pr.ClosedAt, last.ClosedAt) {
			continue
		}
		kind, _ := prNotice(h.provider, h.pr, session.LinkWorking, h.link, now)
		if (kind != prMergedNotice && kind != prClosedNotice) || !closedAfterLinked(h.pr, h.link) ||
			!canTellPRCloseNow(subject, h.pr) {
			continue
		}
		m, _ := session.ReadMeta(h.name)
		s := session.Session{Name: h.name, Kind: m.Kind, Display: session.Display(m)}
		tellPRClose(&s, kind, h.provider, h.key, h.pr)
	}
}

// closedAfterLinked reports whether pr's close came after link was made: an earlier one is history.
func closedAfterLinked(pr *branchpr.PR, link session.WorkItemLink) bool {
	closed, err := time.Parse(time.RFC3339, pr.ClosedAt)
	if err != nil {
		return false
	}
	linked, err := time.Parse(time.RFC3339, prNewsSince(link))
	return err != nil || closed.After(linked)
}

// prReads is, per watch subject, the newest PR answer fed to the engine's built-ins in this
// process: see observePRRead.
var prReads struct {
	mu     sync.Mutex
	e      *watch.Engine
	at     map[watch.SubjectID]prRead
	pruned time.Time
}

// prRead is the read time (branchpr.PR.ObservedAt) of the newest answer fed about a subject, and
// when it was fed.
type prRead struct{ at, fed time.Time }

// prReadsKeep is how long a subject's newest read is remembered after it was last fed. Two answers
// for one PR reorder within one poll or one cache refresh (minutes); a day only bounds the map.
// Counted from the feed, not the read: an answer the cache holds through a long provider outage is
// old, and must still order the reads that follow it.
const prReadsKeep = 24 * time.Hour

// prReadsLocked is e's map, begun afresh for another engine (a test's own). prReads.mu is held.
func prReadsLocked(e *watch.Engine) map[watch.SubjectID]prRead {
	if prReads.e != e || prReads.at == nil {
		prReads.e, prReads.at, prReads.pruned = e, map[watch.SubjectID]prRead{}, time.Now()
	}
	return prReads.at
}

// prReadBehind reports whether an answer read at at is older than the newest one e took about
// subject. An answer with no read time is never behind.
func prReadBehind(e *watch.Engine, subject watch.SubjectID, at time.Time) bool {
	prReads.mu.Lock()
	defer prReads.mu.Unlock()
	return !at.IsZero() && at.Before(prReadsLocked(e)[subject].at)
}

// observePRRead feeds pr, the cache's answer about subject, to e's built-ins, unless an answer
// from a later read was fed already. Two list polls each look a PR up and then feed it, so the one
// that looked up first can feed last, and the engine would take the older condition after the
// newer one (a ready PR told for a head a push already replaced, an episode ended and restarted).
// The link's own record cannot stop it: a poll judges staleness against the links it listed, which
// a poll after it may have overtaken (session.PRReadStale). Both feeders of a subject's cursor,
// the list poll and the PR feedback tick, go through here, under recordBranchPRsMu.
//
// Kept in memory, not in the subject's cursor: the read times carry the monotonic clock, so a
// wall-clock step can neither hold every later read off as older nor let an older one through,
// and a restart begins with a cache that holds no older answer. An answer with no read time (a PR
// built outside the cache) is fed unordered and moves nothing.
//
// An open PR ends the shared identity of its last close before the engine sees it: a next close fed
// between the two would be pinned under the old version. A read that came late (notePRRead) is no
// observation.
func observePRRead(e *watch.Engine, subject watch.SubjectID, pr *branchpr.PR, now time.Time) {
	if notePRRead(subject, pr) {
		return
	}
	e.ObserveBuiltin(subject, func(cur json.RawMessage) ([]watch.Event, json.RawMessage, bool) {
		var at time.Time
		if pr != nil {
			at = pr.ObservedAt
		}
		prReads.mu.Lock()
		defer prReads.mu.Unlock()
		reads := prReadsLocked(e)
		if !at.IsZero() && at.Before(reads[subject].at) {
			return nil, cur, false
		}
		named, err := namedPRClose(subject, pr, cur)
		if err != nil {
			return nil, cur, false
		}
		events, next, ok := watch.PRConditions(subject, named, cur, now)
		if ok && !at.IsZero() {
			reads[subject] = prRead{at: at, fed: time.Now()}
			if time.Since(prReads.pruned) >= prReadsKeep {
				for s, r := range reads {
					if time.Since(r.fed) >= prReadsKeep {
						delete(reads, s)
					}
				}
				prReads.pruned = time.Now()
			}
		}
		return events, next, ok
	})
}

// namedPRClose is pr as the engine is to see it: a recorded close under the version every teller
// shares (settlePRCloseID), with the times the record has for it. errPRReadLate is the one error: such
// a read is no observation. A record that cannot be written is used all the same: the engine would
// otherwise keep the bare read's time and take the record's next answer for the same close, and a
// close held back until the write works is lost if the PR reads open first. When the record cannot
// be read, pr goes to the engine as it is: its link may hold the close already, so
// an observation skipped for that could be lost. cursor is the subject's, which remembers the close
// a record lost that way (settlePRCloseID).
func namedPRClose(subject watch.SubjectID, pr *branchpr.PR, cursor json.RawMessage) (*branchpr.PR, error) {
	if !hasPRCloseID(subject, pr) {
		return pr, nil
	}
	id, err := settlePRCloseID(subject, pr, heldPRClose(subject, pr, cursor))
	if errors.Is(err, errPRReadLate) {
		return nil, err
	}
	if err != nil && id.State == "" {
		return pr, nil
	}
	named := *pr
	named.ClosedAt, named.ClosedSeen, named.ClosedAfter = id.Version, id.Seen, id.After
	named.CloseSpell = id.closeSpell()
	return &named, nil
}

// notifyPRNotices puts the notifications of one PR notices subscription. It is safe to repeat:
// each goes under its once key.
func notifyPRNotices(sub watch.Subscription, evs []watch.Event) error {
	m, _ := session.ReadMeta(sub.Owner)
	s := session.Session{Name: sub.Owner, Kind: m.Kind, Display: session.Display(m)}
	pr := &branchpr.PR{Number: linkNumber(sub.Ref), URL: sub.URL}
	for _, ev := range evs {
		var kind string
		switch ev.Type {
		case "pr.ready":
			kind = prReadyNotice
		case "pr.merged":
			kind = prMergedNotice
		case "pr.closed":
			kind = prClosedNotice
		default:
			continue
		}
		if !sendPRNotice(&s, kind, sub.Subject, sub.Source, sub.Ref, ev.Version, pr) {
			return errors.New("the notification outbox could not be written")
		}
	}
	return nil
}

// linkNumber is N of "owner/repo#N" or a GitLab merge request's "<host>/<path>!N", 0 when there is
// none.
func linkNumber(key string) int {
	if k, ok := prKeyOfLink(strings.Replace(key, "!", "#", 1)); ok {
		return k.Number
	}
	return 0
}

// prNotice is the notification a held PR link owes, if any, by the rules the built-in
// subscriptions keep; the PR feedback watch still tells a held link's merge with it, under the
// same once keys. before is the state the link held before this poll. Only the session working on the PR is told, not a child that watches
// it from a shared working copy: one PR, one notification.
//
// Merged and closed are told on a change seen from open or draft, on a PR closed again
// since the link recorded it closed (prClosedAnew), and on a first read of a link (link has no
// state yet) whose PR was closed after the link was made, which is a close the first read was too
// late to see as a change. A link first seen already merged (a branch checked out after its merge)
// is history, not news; so is any link recorded before states were, unless it was closed within
// prFirstReadWindow.
func prNotice(provider string, pr *branchpr.PR, role string, link session.WorkItemLink, now time.Time) (kind, onceKey string) {
	if pr == nil || role != session.LinkWorking {
		return "", ""
	}
	open := link.State == "open" || link.State == "draft" || prClosedSinceLinked(provider, pr, link, now) ||
		prClosedAnew(provider, pr, link)
	switch {
	case pr.State == "merged" && open:
		return prMergedNotice, pr.ClosedAt
	case pr.State == "closed" && open:
		// Keyed by when it was closed: a PR reopened and closed again is news again.
		return prClosedNotice, pr.ClosedAt
	case pr.Ready() && pr.Head != "":
		// Once per head commit: a push after the notice makes it a different PR to merge. The
		// marker that keeps this across a restart is pruned after 30 days, so a PR left ready on
		// one commit for longer is announced once more after a restart: a fair reminder.
		return prReadyNotice, pr.Head
	}
	return "", ""
}

// prClosedAnew reports whether pr was closed or merged again since link recorded it closed: a PR
// reopened and then closed or merged between two reads, which no change of state shows (or, for a
// merge, shows only as closed turning into merged). The close time is what says so, so only a real one
// counts (watch.RealCloseTime), and a link that recorded none says nothing.
func prClosedAnew(provider string, pr *branchpr.PR, link session.WorkItemLink) bool {
	if link.State != "closed" || link.Facts == nil || (pr.State != "merged" && pr.State != "closed") {
		return false
	}
	return watch.ClosedAgain(provider, link.Facts.ClosedAt, pr.ClosedAt)
}

// prNewsSince is the time news about link counts from: the original launch's on a successor
// (WorkItemLink.Since), else the time the link was made.
func prNewsSince(link session.WorkItemLink) string {
	if link.Since != "" {
		return link.Since
	}
	return link.At
}

// prFirstReadWindow bounds how long after a close a first read still tells it. A link recorded
// before states were has no state either, and the PR it names was most likely closed long ago:
// that is history, and only a close this recent is taken for news.
const prFirstReadWindow = 24 * time.Hour

// prClosedSinceLinked reports whether pr, read for the first time on link (no state recorded yet),
// was merged or closed after the link was made and within prFirstReadWindow of now. Such a link
// went from no state to a closed one only because its first read came late (#5658), so the close
// is news, as it would have been had the link been read open first. A PR that gives no close time,
// or a link that gives no time it was made, is history. Only a real close time counts
// (watch.RealCloseTime): on Bitbucket a comment on a PR merged long ago would move it into the window.
func prClosedSinceLinked(provider string, pr *branchpr.PR, link session.WorkItemLink, now time.Time) bool {
	if !watch.RealCloseTime(provider) || pr == nil || link.State != "" || (pr.State != "merged" && pr.State != "closed") {
		return false
	}
	closed, err := time.Parse(time.RFC3339, pr.ClosedAt)
	if err != nil {
		return false
	}
	linked, err := time.Parse(time.RFC3339, prNewsSince(link))
	if err != nil {
		return false
	}
	return closed.After(linked) && now.Sub(closed) < prFirstReadWindow
}

// prLinkClockSlack is how far ahead of the sweep's clock a link time may be before it is taken for
// a clock that was set back: a link made while a sweep runs is stamped after the time the sweep
// began, by less than this.
const prLinkClockSlack = 5 * time.Minute

// prReadBeforeLink reports whether pr is a read sent before link was made. Such a read is what
// another key (the session row's branch lookup) held when the link first asked, and it cannot say
// what the PR was when the link was made: a PR merged in between would be recorded open and told as
// a merge, or one merged earlier would be told as news. The link takes its state from a later
// read, which its own key's first call supplies (branchpr's seeded entries are still read). A read with no time, or a link with none, is not told apart.
func prReadBeforeLink(pr *branchpr.PR, link session.WorkItemLink, now time.Time) bool {
	if pr == nil || pr.ObservedAt.IsZero() {
		return false
	}
	at, err := time.Parse(time.RFC3339, prNewsSince(link))
	// A link time well after now came from a clock that has since been set back (an Agent restart): it
	// bounds nothing, and holding every read to it would keep the link stateless until the clock
	// catches up. At is stamped down to the second, so a read inside the link's own second is taken
	// as after it: the window that leaves is sub-second, and a read of the link's own key is sent
	// after the link is seen.
	return err == nil && !at.After(now.Add(prLinkClockSlack)) && pr.ObservedAt.Before(at)
}

// prReadBeforeLaunch is prReadBeforeLink for the branch lookup, whose answer a launch PR's link
// must judge as its read by number does: recorded, a read from before the launch would tell a
// merge or a failed check that predates the session. Only for the launch item: a link made from
// the branch takes what the branch holds.
func prReadBeforeLaunch(pr *branchpr.PR, link session.WorkItemLink, now time.Time) bool {
	return link.Role == session.LinkStarted && link.State == "" && prReadBeforeLink(pr, link, now)
}

// sendPRNotice puts one notification for the PR provider/key of session s, and reports whether it
// is in the outbox (now or earlier). An outbox that cannot be written answers false: the engine
// offers the notification again on its next tick, and the PR feedback watch keeps the state
// change that prompted it so its next tick tries again. A forge's once key takes the subject, which
// tells two servers connected at one host apart; the others keep the key they always had.
func sendPRNotice(s *session.Session, kind string, subject watch.SubjectID, provider, key, extra string, pr *branchpr.PR) bool {
	once := kind + "|" + provider + ":" + key
	if session.IsForgeLinkProvider(provider) {
		once = kind + "|" + string(subject)
	}
	if extra != "" {
		once += "|" + extra
	}
	if _, sent := prNoticesSent.Load(once); sent {
		return true
	}
	ev := notice.New(kind, s.Name, s.Kind, s.Display)
	// The chat bridge has no wording for these; the notification center does.
	ev.NoBridge = true
	ev.Payload["provider"] = provider
	ev.Payload["key"] = key
	ev.Payload["number"] = pr.Number
	if u := linkURL(pr.URL); u != "" {
		ev.Payload["url"] = u
	}
	if err := putPRNotice(once, ev); err != nil {
		return false
	}
	prNoticesSent.Store(once, true)
	return true
}
