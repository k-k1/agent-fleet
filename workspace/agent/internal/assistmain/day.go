package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

// KindDay is a message about what happened during the day (ADR 0159 decision 5).
const KindDay = "day"

const (
	dayEvery = 2 * time.Minute
	// settle is how long an event waits for others, so that what happens together is one message.
	settle = 3 * time.Minute
	// waited is how long a session waits for the member before that is an event.
	waited = 15 * time.Minute
	// maxDayEvents is how many told events are remembered before those that are over go.
	maxDayEvents = 2000
	// unsureFor is how long a message waits for a source that cannot be read again.
	unsureFor = 10 * time.Minute
)

// dayEvents are the reasons the Assistant speaks about by itself, and how old each has to be.
var dayEvents = map[string]time.Duration{
	"session:question":           waited,
	"session:plan":               waited,
	"session:permission":         waited,
	"session:blocked":            waited,
	"session:spend_limit":        waited,
	"session:turn_failed":        settle,
	"pull_request:checks_failed": settle,
	"pull_request:conflict":      settle,
	"pull_request:ready":         settle,
}

// ageOf is how old f has to be to be told, false when it is no event.
func ageOf(f assistfacts.Fact) (age time.Duration, ok bool) {
	for _, r := range f.Reasons {
		if a, is := dayEvents[f.Kind+":"+r]; is && (!ok || a < age) {
			age, ok = a, true
		}
	}
	if f.Kind == assistfacts.KindSignIn {
		return settle, true
	}
	return age, ok
}

// unheard reports whether an event of m has no notification of its own.
func (k *Keeper) unheard(m Message) bool {
	return slices.ContainsFunc(m.Facts, func(f Fact) bool {
		return slices.ContainsFunc(f.Reasons, func(r string) bool {
			_, is := dayEvents[f.Kind+":"+r]
			return (is || f.Kind == assistfacts.KindSignIn) && !k.Notified(f, r)
		})
	})
}

// dayBook is the claims of the messages during the day. The date, its zone and its limit are fixed when
// the day begins: a change of either holds from the next day.
type dayBook struct {
	Date  string `json:"date"`
	Zone  string `json:"zone"`
	Limit int    `json:"limit"`
	Used  int    `json:"used"`
	// Told are the events a message was claimed for, or that had no place left and stand in "To do"
	// alone, as key and version, of earlier days too.
	Told []string `json:"told"`
	// From is the beginning (dayVoice.From) whose first look was taken. What stood then is no news,
	// however new it is to the facts: they know when they first saw a thing, not when it happened.
	From string `json:"from,omitempty"`
}

func event(f Fact) string { return f.Key + "\n" + f.Version }

func (k *Keeper) dayPath() string { return filepath.Join(filepath.Dir(k.Path()), "day.json") }

// dayBook fails on a file it cannot read: without the claims a message could be written again.
func (k *Keeper) dayBook() (dayBook, error) {
	var out dayBook
	b, err := os.ReadFile(k.dayPath())
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err == nil && (out.Date == "" || out.Used < 0) {
		err = errors.New("it does not say which day it is of")
	}
	if err != nil {
		return dayBook{}, fmt.Errorf("the claims of the day's messages could not be read, so none is written: %w", err)
	}
	return out, nil
}

func (k *Keeper) saveDayBook(d dayBook) error {
	if len(d.Told) > maxDayEvents { // one that is not over could be told again
		d.Told = slices.DeleteFunc(slices.Clone(d.Told), func(e string) bool {
			key, version, _ := strings.Cut(e, "\n")
			return k.Over(key, version)
		})
	}
	b, err := json.Marshal(d)
	if err == nil {
		err = fstore.WriteFileAtomic(k.dayPath(), b, 0o600)
	}
	if err != nil {
		return fmt.Errorf("the claims of the day's messages could not be written: %w", err)
	}
	return nil
}

// at is the book for now: the same day's, or a new day's with the zone and the limit of v. A date that
// does not lie after the recorded one is still that day, whatever a changed zone or clock makes of it.
func (d dayBook) at(now time.Time, zone *time.Location, v Voice) dayBook {
	if d.Date != "" {
		if old, err := time.LoadLocation(d.Zone); err == nil && now.In(old).Format(time.DateOnly) <= d.Date {
			return d
		}
	}
	if today := now.In(zone).Format(time.DateOnly); today > d.Date {
		d.Date, d.Zone, d.Limit, d.Used = today, zone.String(), v.limit(), 0
	}
	return d
}

// today is the book for now, with the day stored as soon as it begins. Under lock.
func (k *Keeper) today(v Voice, now time.Time) (dayBook, error) {
	was, err := k.dayBook()
	if err != nil {
		return was, err
	}
	d := was.at(now, k.localOf(now).Location(), v)
	if d.Date != was.Date {
		err = k.saveDayBook(d)
	}
	return d, err
}

// place is the zone of the day.
func (d dayBook) place() *time.Location {
	if l, err := time.LoadLocation(d.Zone); err == nil {
		return l
	}
	return time.Local
}

// news are the events of facts to tell now, none until the first of them is old enough: then those of
// the last minutes go along, but not a wait that may still be a short one.
func (k *Keeper) news(facts []Fact, rec record, told []string, from, now time.Time) (out []Fact) {
	before := rec.covered()
	ripe := false
	for _, x := range facts {
		f := x.Fact
		age, is := ageOf(f)
		since, err := time.Parse(time.RFC3339, f.Since)
		if !is || f.Seen != assistfacts.SeenNow || err != nil || since.Before(from.Truncate(time.Second)) || before[event(x)] || slices.Contains(told, event(x)) || k.attended(f, rec.Threads) {
			continue
		}
		old := now.Sub(since) >= age
		if old || age == settle {
			ripe, out = ripe || old, append(out, x)
		}
	}
	if !ripe {
		return nil
	}
	slices.SortStableFunc(out, func(a, b Fact) int { return rank(a) - rank(b) })
	return out
}

// attended: the member has the session of f on screen, or a line of a thread tells of this very event.
func (k *Keeper) attended(f assistfacts.Fact, threads []Thread) bool {
	return f.Kind == assistfacts.KindSession && slices.ContainsFunc(f.Sessions, func(s assistfacts.SessionRef) bool {
		return k.OnScreen(s.Name) || slices.ContainsFunc(threads, func(t Thread) bool {
			return t.Session == s.Name && !t.Gone && (t.State == ThreadRunning || t.Waits == f.Version || f.EndedAt != "" && t.EndedAt == f.EndedAt)
		})
	})
}

// RunDay writes the summary of the morning and speaks during the day for the life of the Agent. It counts as no activity of the workspace.
func RunDay(ctx context.Context) {
	t := time.NewTicker(dayEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-agentKeeper.wake:
		}
		if !agentKeeper.mayStart(ctx) {
			continue
		}
		if err := agentKeeper.Morning(ctx); err != nil {
			log.Printf("assistant: the summary of the morning: %v", err)
		}
		if err := agentKeeper.Resume(ctx); err != nil {
			log.Printf("assistant: the sources of the summary: %v", err)
		}
		if err := agentKeeper.Day(ctx); err != nil {
			log.Printf("assistant: the day: %v", err)
		}
	}
}

// draft is a message whose events are claimed and whose call, if any, was made.
type draft struct {
	at     time.Time
	in     material
	to     chatx.Destination
	said   *Said
	chosen []Fact
	quoted bool
}

// Day looks once for events and writes at most one message about them. Nothing is collected unless the
// member was told about these messages and wants them now.
//
// The claim, which holds the events and a place in the day's limit, is stored before the call. The
// message is stored only after it, so whatever ends the Agent in between costs a message and never
// writes one twice.
func (k *Keeper) Day(ctx context.Context) error {
	if err := k.notifyUnsent(); err != nil {
		log.Printf("assistant: %v", err)
	}
	if k.draft != nil {
		return k.finish(ctx) // no second call for it
	}
	if !k.mayUnasked(ctx, "") {
		return nil // before the claim, which would take the events
	}
	in, v, err := k.claimDay(ctx)
	if err != nil || len(in.facts) == 0 {
		return err
	}
	d := &draft{at: k.Now(), in: in}
	if to, known := k.To(); v.Seen != nil && (!known || to == *v.Seen) { // compose asks the voice
		d.to = *v.Seen
		cctx, cancel := context.WithTimeout(ctx, writeTimeout)
		said, chosen, quoted, err := k.compose(cctx, d.to, false, in)
		cancel()
		if err != nil {
			log.Printf("assistant: a message of the day stays in fixed wording: %v", err)
		} else {
			d.said, d.chosen, d.quoted = &said, chosen, quoted
		}
	}
	k.draft = d
	return k.finish(ctx)
}

func (k *Keeper) collectFor(ctx context.Context, extracts bool) (assistfacts.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, assistfacts.CollectTimeout)
	defer cancel()
	return k.Collect(ctx, extracts)
}

// claimDay takes a place of the day for the events there are. No facts: there is nothing to tell now, or
// no place was left, and the events stand in "To do" for good.
func (k *Keeper) claimDay(ctx context.Context) (in material, v Voice, err error) {
	unlock, err := k.lock()
	if err != nil {
		return in, v, err
	}
	now := k.Now()
	var book dayBook
	if v, err = k.voice(); err == nil && v.speaksByDay() {
		book, err = k.today(v, now)
	}
	unlock()
	// The first look is taken in the quiet hours too: what happens in them is told in the morning.
	if err != nil || !v.speaksByDay() || book.From == v.day.From && v.quiet(now.In(book.place())) {
		return in, v, err
	}
	began := v.day.From
	own, err := k.collectFor(ctx, v.quotes())
	if err != nil {
		return in, v, err
	}
	if unlock, err = k.lock(); err != nil {
		return in, v, err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return in, v, err
	}
	if err := k.followNow(&rec, own.Facts); err != nil {
		return in, v, err
	}
	if v, err = k.voice(); err != nil || !v.speaksByDay() {
		return in, v, err
	}
	if v.day.From != began { // these facts are of the time before; RunDay was woken for the present one
		return in, v, nil
	}
	from, err := time.Parse(time.RFC3339, v.day.From)
	if err != nil {
		return in, v, err
	}
	now = k.Now() // the collection can have passed midnight, or the start of the quiet hours
	if book, err = k.today(v, now); err != nil {
		return in, v, err
	}
	if book.From != v.day.From {
		for _, f := range own.Facts {
			ended, err := time.Parse(time.RFC3339, f.EndedAt)
			if _, is := ageOf(f); is && (err != nil || ended.Before(from.Truncate(time.Second))) {
				book.Told = append(book.Told, event(Fact{Fact: f}))
			}
		}
		book.From = v.day.From
		return in, v, k.saveDayBook(book)
	}
	if in.zone = book.place(); v.quiet(now.In(in.zone)) {
		return in, v, nil
	}
	facts := k.news(v.hides.inSight(asFacts(own.Facts), now), rec, book.Told, from, now)
	if len(facts) == 0 {
		return in, v, nil
	}
	for _, f := range facts {
		book.Told = append(book.Told, event(f))
	}
	place := book.Used < book.Limit
	if place {
		book.Used++
	}
	if err := k.saveDayBook(book); err != nil || !place {
		return in, v, err
	}
	in.facts, in.offers, in.day, in.from = facts, k.offers(own.Facts, v.hides), true, v.day.From
	in.hides = v.hides
	quotes, bred := v.extracts(own.Extracts, asFacts(own.Facts), rec.Threads, now)
	in.bred = bred
	for _, e := range quotes { // of the sessions it is about: the others are the summary's
		if slices.ContainsFunc(facts, func(f Fact) bool {
			return slices.ContainsFunc(f.Sessions, func(s assistfacts.SessionRef) bool { return s.Name == e.Session })
		}) {
			in.extracts = append(in.extracts, e)
		}
	}
	return in, v, nil
}

// followNow tells what the threads did, as Open does, so that an event is not told beside its line.
func (k *Keeper) followNow(rec *record, facts []assistfacts.Fact) (err error) {
	if rec.Threads, err = k.loadThreads(); err != nil {
		return err
	}
	h, err := k.readHides()
	if err != nil {
		return err
	}
	was := slices.Clone(rec.Threads)
	k.follow(rec, h.inSight(asFacts(facts), k.Now()))
	if rec.said {
		if err := k.save(*rec, nil); err != nil {
			return err
		}
		rec.said = false
	}
	if sameThreads(was, rec.Threads) {
		return nil
	}
	return k.saveThreads(rec.Threads)
}

// finish checks the draft against the facts of now and stores what still holds. It stays when that
// could not be done, for the next look.
func (k *Keeper) finish(ctx context.Context) error {
	own, err := k.collectFor(ctx, false)
	if err != nil {
		return err
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return err
	}
	if rec.Threads, err = k.loadThreads(); err != nil {
		return err
	}
	v, err := k.voice()
	if err != nil {
		return err
	}
	d, now := k.draft, k.Now()
	if slices.ContainsFunc(rec.Messages, func(m Message) bool { return m.Said != nil && m.Said.State == SaidWriting && !m.lost(now) }) {
		return nil // which facts that summary keeps is not known yet
	}
	left, whole, unsure := k.left(d.in.facts, own.Facts, rec, v)
	unsure = unsure && now.Sub(d.at) < unsureFor
	if len(left) == 0 && !unsure || !v.speaksByDay() || v.day.From != d.in.from || v.quiet(now.In(d.in.zone)) {
		k.draft = nil
		return nil
	}
	if unsure {
		return nil
	}
	m := Message{ID: newID(), Kind: KindDay, At: now.UTC().Format(time.RFC3339), Facts: left[:min(len(left), maxProposals)]}
	// The opening can speak of every fact the model was given, so its text goes with the first that changed.
	to, known := k.To()
	if d.said != nil && whole && v.modelByDay(d.to) && (!known || to == d.to) && !d.in.stale(v, d.quoted, now) {
		m.Said, m.Facts = d.said, d.chosen
		m.Said.From = d.in.sources(d.quoted)
	}
	m.More = len(left) - len(m.Facts)
	rec.say(m)
	if err := k.save(rec, nil); err != nil {
		return err
	}
	k.draft = nil
	if k.unheard(m) {
		if err := k.Notify(m.ID, v.quietNext(now.In(d.in.zone))); err != nil {
			k.unsent = append(k.unsent, unsent{m.ID, d.in.from})
			return fmt.Errorf("message %s has no notification yet: %w", m.ID, err)
		}
	}
	return nil
}

// left are the facts of told that still hold, are in sight and that nobody attends to, as they are now. whole: all of
// them, for the same reasons. unsure: one could not be read again, and is not known to be over.
func (k *Keeper) left(told []Fact, facts []assistfacts.Fact, rec record, v Voice) (out []Fact, whole, unsure bool) {
	whole = true
	covered := rec.covered()
	for _, t := range told {
		if covered[event(t)] || v.hides.covers(t, k.Now()) { // by a summary that was written since, or hidden
			whole = false
			continue
		}
		i := slices.IndexFunc(facts, func(f assistfacts.Fact) bool { return f.Key == t.Key && f.Version == t.Version })
		if i >= 0 {
			if _, is := ageOf(facts[i]); is && facts[i].Seen == assistfacts.SeenNow && !k.attended(facts[i], rec.Threads) {
				out = append(out, Fact{Fact: facts[i]})
				whole = whole && slices.Equal(t.Reasons, facts[i].Reasons)
				continue
			}
		}
		whole = false
		unsure = unsure || (i < 0 || facts[i].Seen != assistfacts.SeenNow) && !k.Over(t.Key, t.Version)
	}
	return out, whole, unsure
}
