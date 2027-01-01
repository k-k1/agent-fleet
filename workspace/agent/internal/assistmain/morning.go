package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

const (
	// morningFor is how long after that the Agent still writes it by itself. For a workspace that starts
	// later it waits for the member to open the view.
	morningFor = time.Hour
	pullWait   = 20 * time.Second
)

// errNoBridge: this deployment gives the Agent no way to ask, which is a normal state.
var errNoBridge = errors.New("the Control Plane's facts are not offered to the Agent")

// localOf is t in the zone of the member's day. A change of the zone leaves the day that has begun as it
// is, by the last summary or by the book of the messages.
func (k *Keeper) localOf(t time.Time) time.Time {
	var days [][2]string // date and zone
	if rec, err := k.load(); err == nil {
		for _, m := range slices.Backward(rec.Messages) {
			if m.Day != "" && m.Zone != "" {
				days = append(days, [2]string{m.Day, m.Zone})
				break
			}
		}
	}
	if book, err := k.dayBook(); err == nil && book.Date != "" {
		days = append(days, [2]string{book.Date, book.Zone})
	}
	for _, d := range days {
		if zone, err := time.LoadLocation(d[1]); err == nil && t.In(zone).Format(time.DateOnly) <= d[0] {
			return t.In(zone)
		}
	}
	return t.In(k.Zone())
}

// summaryStart is the first instant at which the clock of at's zone has reached hour on at's date. Summer
// time can skip that hour or show it twice, and time.Date settles neither. Where the clock jumps from
// before it into the next date, the answer is of that date, and no run of at's date writes a summary.
func summaryStart(at time.Time, hour int) time.Time {
	// wall is the reading that is waited for, as if the zone had no offset.
	wall := time.Date(at.Year(), at.Month(), at.Day(), hour, 0, 0, 0, time.UTC)
	// t goes through the spans of one offset, from well before any instant that could read wall.
	for t := wall.Add(-48 * time.Hour).In(at.Location()); ; {
		_, end := t.ZoneBounds()
		_, offset := t.Zone()
		start := wall.Add(-time.Duration(offset) * time.Second).In(at.Location())
		if start.Before(t) { // the clock jumped past it when this span began
			start = t
		}
		if end.IsZero() || start.Before(end) {
			return start
		}
		if !end.After(t) { // not to stand still, whatever the zone data says
			end = t.Add(time.Hour)
		}
		t = end
	}
}

// morningAt reports whether a run that began at at is in the time of the summary of hour.
func morningAt(at time.Time, hour int) bool {
	start := summaryStart(at, hour)
	return !at.Before(start) && at.Sub(start) < morningFor
}

// Morning writes the day's summary at the hour the member chose without an open view, once the member was told of it.
// Without the Control Plane's facts it writes none: a summary of one half would take the day's place.
// It is tried again at the next look, and in the end the opened view writes it.
func (k *Keeper) Morning(ctx context.Context) error {
	v, err := k.voice()
	if err != nil || !v.speaksByDay() {
		return err
	}
	at := k.localOf(k.Now())
	if !morningAt(at, v.summaryHour()) || !k.due(at, "", v.summaryHour()) {
		return nil
	}
	pull, cancel := context.WithTimeout(ctx, pullWait)
	handed, err := k.FromCP(pull)
	cancel()
	if errors.Is(err, errNoBridge) {
		return nil
	}
	if err != nil {
		return err
	}
	// After the facts, which take a while, and before the claim and the model.
	if !k.summaryAllowed(ctx, at.Format(time.DateOnly)) {
		return nil
	}
	handed.Refresh, handed.morning, handed.from, handed.began = "", true, v.day.From, at
	ctx, cancel = context.WithTimeout(ctx, assistfacts.CollectTimeout)
	defer cancel()
	_, m, err := k.open(ctx, handed)
	if m != nil && len(m.Facts) > 0 { // nothing waits: that is no reason to call the member
		k.unsent = append(k.unsent, unsent{m.ID, v.day.From})
		err = errors.Join(err, k.notifyUnsent())
	}
	return err
}

// unsent is a message whose notification waits, and the beginning (dayVoice.From) it is of.
type unsent struct{ id, from string }

// notifyUnsent puts the notifications that wait, by the voice of now: in the quiet hours they go on
// waiting, and once the member paused the messages they are dropped, also when they are on again. Of RunDay's goroutine alone.
func (k *Keeper) notifyUnsent() error {
	if len(k.unsent) == 0 {
		return nil
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	v, err := k.voice()
	switch {
	case err != nil:
		return err
	case v.speaksByDay() && v.quiet(k.localOf(k.Now())):
		return nil
	}
	rec, err := k.load()
	if err != nil {
		return err
	}
	k.unsent = slices.DeleteFunc(k.unsent, func(u unsent) bool {
		if u.from != v.day.From {
			return true
		}
		i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == u.id })
		if i < 0 {
			return true
		}
		m := rec.Messages[i]
		// By what is still in sight: the rest can have a notification of its own.
		if m.Facts = v.hides.inSight(m.Facts, k.Now()); len(m.Facts) == 0 || m.Kind == KindDay && !k.unheard(m) {
			return true
		}
		e := k.Notify(u.id)
		if e != nil {
			err = fmt.Errorf("message %s has no notification yet: %w", u.id, e)
		}
		return e == nil
	})
	return err
}

// covers are the events of facts that are old enough to be told: a younger one can still become a message.
func covers(facts []assistfacts.Fact, now time.Time) (out []string) {
	for _, f := range facts {
		age, is := ageOf(f)
		since, err := time.Parse(time.RFC3339, f.Since)
		if is && err == nil && f.Seen == assistfacts.SeenNow && now.Sub(since) >= age {
			out = append(out, event(Fact{Fact: f}))
		}
	}
	return out
}

// fromCP is GET /internal/assistant-facts of the Control Plane.
func fromCP(ctx context.Context) (Handed, error) {
	base, token := cpurl.Request(), os.Getenv("AF_ASSISTANT_TOKEN")
	if base == "" || token == "" {
		return Handed{}, errNoBridge
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/internal/assistant-facts", nil)
	if err != nil {
		return Handed{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := redirectpolicy.Client(0).Do(req)
	if err != nil {
		return Handed{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Handed{}, fmt.Errorf("the Control Plane's facts: status %d", resp.StatusCode)
	}
	var out Handed
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHanded)).Decode(&out); err != nil {
		return Handed{}, fmt.Errorf("the Control Plane's facts: %w", err)
	}
	// Some other JSON is not "nothing waits", and nor is an answer that could read nothing.
	if out.Facts == nil || !slices.ContainsFunc(out.Sources, func(s assistfacts.Source) bool { return s.Read }) {
		return Handed{}, errors.New("the Control Plane's answer holds no facts")
	}
	return out, nil
}
