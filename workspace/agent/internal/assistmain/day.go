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
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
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
	// maxDayEvents bounds the events that are remembered as told.
	maxDayEvents = 2000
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

// notified are the events that have a notification of their own. A second one would tell the same
// event twice, so a message about these alone only stands in the conversation.
var notified = []string{"session:question", "session:plan", "session:permission", "session:spend_limit", "session:turn_failed",
	"pull_request:conflict", "pull_request:ready"}

// ripe reports whether f is an event since from that is old enough to be told.
func ripe(f assistfacts.Fact, from, now time.Time) bool {
	since, err := time.Parse(time.RFC3339, f.Since)
	if err != nil || f.Seen != assistfacts.SeenNow || since.Before(from) {
		return false
	}
	return slices.ContainsFunc(f.Reasons, func(r string) bool {
		age, ok := dayEvents[f.Kind+":"+r]
		if f.Kind == assistfacts.KindSignIn {
			age, ok = settle, true
		}
		return ok && now.Sub(since) >= age
	})
}

func (m Message) unheard() bool {
	return slices.ContainsFunc(m.Facts, func(f Fact) bool {
		return slices.ContainsFunc(f.Reasons, func(r string) bool { return !slices.Contains(notified, f.Kind+":"+r) })
	})
}

// dayBook is the claims of the messages during the day. The date, its zone and its limit are fixed when
// the day begins: a change of either holds from the next day.
type dayBook struct {
	Date  string `json:"date"`
	Zone  string `json:"zone"`
	Limit int    `json:"limit"`
	Used  int    `json:"used"`
	// Told are the events a message was claimed for, as key and version, of earlier days too.
	Told []string `json:"told"`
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
	d.Told = d.Told[max(0, len(d.Told)-maxDayEvents):]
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

// news are the events of facts to tell now, none until the first of them is ripe: then those that
// happened meanwhile go along. A wait goes along only once it is long enough itself.
func (k *Keeper) news(facts []assistfacts.Fact, rec record, told []string, from, now time.Time) (out []Fact) {
	before := rec.told("")
	for _, f := range facts {
		x := Fact{Fact: f}
		if before[event(x)] || slices.Contains(told, event(x)) || !ripe(f, from, now) || k.attended(f, rec.Threads) {
			continue
		}
		out = append(out, x)
	}
	if len(out) == 0 {
		return nil
	}
	for _, f := range facts {
		x := Fact{Fact: f}
		young := f.Kind != assistfacts.KindSession && !ripe(f, from, now) && ripe(f, from, now.Add(settle))
		if young && !before[event(x)] && !slices.Contains(told, event(x)) {
			out = append(out, x)
		}
	}
	slices.SortStableFunc(out, func(a, b Fact) int { return rank(a) - rank(b) })
	return out
}

// attended: the member has the session of f on screen, or a thread's line tells of it.
func (k *Keeper) attended(f assistfacts.Fact, threads []Thread) bool {
	if f.Kind != assistfacts.KindSession {
		return false
	}
	return slices.ContainsFunc(f.Sessions, func(s assistfacts.SessionRef) bool {
		return k.OnScreen(s.Name) || slices.ContainsFunc(threads, func(t Thread) bool { return t.Session == s.Name && !t.Gone })
	})
}

// still are the facts of chosen that hold in the same version and are not on screen now.
func (k *Keeper) still(chosen []Fact, facts []assistfacts.Fact) []Fact {
	return slices.DeleteFunc(slices.Clone(chosen), func(c Fact) bool {
		return !slices.ContainsFunc(facts, func(f assistfacts.Fact) bool {
			return f.Key == c.Key && f.Version == c.Version && f.Seen == assistfacts.SeenNow && !k.attended(f, nil)
		})
	})
}

// RunDay speaks during the day for the life of the Agent. It counts as no activity of the workspace.
func RunDay(ctx context.Context) {
	t := time.NewTicker(dayEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := agentKeeper.Day(ctx); err != nil {
				log.Printf("assistant: the day: %v", err)
			}
		}
	}
}

// Day looks once for events and writes at most one message about them. Nothing is collected unless the
// member was told about these messages and wants them now.
//
// The claim, which holds the events and a place in the day's limit, is stored before the call. The
// message is stored only after it, so whatever ends the Agent in between costs a message and never
// writes one twice.
func (k *Keeper) Day(ctx context.Context) error {
	v, err := k.voice()
	if err != nil {
		return err
	}
	now, zone := k.Now(), k.Zone()
	from, err := time.Parse(time.RFC3339, v.DayFrom)
	if err != nil || !v.speaksByDay() || v.quiet(now.In(zone)) {
		return nil
	}
	look := func(extracts bool) (assistfacts.Snapshot, error) {
		ctx, cancel := context.WithTimeout(ctx, assistfacts.CollectTimeout)
		defer cancel()
		return k.Collect(ctx, extracts)
	}
	own, err := look(!v.NoExtracts)
	if err != nil {
		return err
	}
	in, err := k.claimDay(own, from, now, zone)
	if err != nil || len(in.facts) == 0 {
		return err
	}
	m := Message{ID: newID(), Kind: KindDay, Facts: in.facts[:min(len(in.facts), maxProposals)]}
	if to, known := k.To(); !known || to == *v.Seen { // fixed wording for a destination nobody was told of
		cctx, cancel := context.WithTimeout(ctx, writeTimeout)
		said, chosen, quoted, err := k.compose(cctx, *v.Seen, false, in)
		cancel()
		if err != nil {
			log.Printf("assistant: a message of the day stays in fixed wording: %v", err)
		} else {
			m.Said, m.Facts = &said, chosen
		}
		if now, verr := k.voice(); quoted && (verr != nil || now.NoExtracts) {
			m.Said = nil
		}
	}
	if own, err = look(false); err != nil {
		return err
	}
	all := len(k.still(in.facts, own.Facts))
	return k.tellDay(m, own.Facts, all)
}

// claimDay takes a place of the day for the events there are. No facts: there is nothing to tell, or
// no place left, and the events stand in "To do".
func (k *Keeper) claimDay(own assistfacts.Snapshot, from, now time.Time, zone *time.Location) (material, error) {
	unlock, err := k.lock()
	if err != nil {
		return material{}, err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return material{}, err
	}
	if rec.Threads, err = k.loadThreads(); err != nil {
		return material{}, err
	}
	book, err := k.dayBook()
	if err != nil {
		return material{}, err
	}
	facts := k.news(own.Facts, rec, book.Told, from, now)
	v, err := k.voice()
	if err != nil || len(facts) == 0 || !v.speaksByDay() {
		return material{}, err
	}
	if book = book.at(now, zone, v); book.Used >= book.Limit {
		return material{}, nil
	}
	book.Used++
	for _, f := range facts {
		book.Told = append(book.Told, event(f))
	}
	if err := k.saveDayBook(book); err != nil {
		return material{}, err
	}
	in := material{facts: facts, offers: k.offers(own.Facts), day: true}
	for _, e := range own.Extracts { // of the sessions it is about: the others are the summary's
		if slices.ContainsFunc(facts, func(f Fact) bool {
			return slices.ContainsFunc(f.Sessions, func(s assistfacts.SessionRef) bool { return s.Name == e.Session })
		}) {
			in.extracts = append(in.extracts, e)
		}
	}
	return in, nil
}

// tellDay stores m with what of it still holds, all of its events counted, and notifies the member.
func (k *Keeper) tellDay(m Message, facts []assistfacts.Fact, all int) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	v, err := k.voice()
	now := k.Now()
	if err != nil || !v.speaksByDay() || v.quiet(now.In(k.Zone())) {
		return err
	}
	had := len(m.Facts)
	if m.Facts = k.still(m.Facts, facts); len(m.Facts) == 0 {
		return nil
	}
	if m.Said != nil && len(m.Facts) < had {
		m.Said = nil // its opening speaks of what no longer holds
	}
	m.At, m.More = now.UTC().Format(time.RFC3339), max(0, all-len(m.Facts))
	rec, err := k.load()
	if err != nil {
		return err
	}
	rec.say(m)
	if err := k.save(rec, nil); err != nil {
		return err
	}
	if m.unheard() {
		if err := k.Notify(m.ID); err != nil {
			log.Printf("assistant: message %s has no notification: %v", m.ID, err)
		}
	}
	return nil
}
