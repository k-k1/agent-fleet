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
	// summaryHour is when the day's summary is written, in the member's time zone. The Console names it in
	// the first message.
	summaryHour = 8
	// morningFor is how long after that the Agent still writes it by itself. For a workspace that starts
	// later it waits for the member to open the view.
	morningFor = time.Hour
	pullWait   = 20 * time.Second
)

// errNoBridge: this deployment gives the Agent no way to ask, which is a normal state.
var errNoBridge = errors.New("the Control Plane's facts are not offered to the Agent")

// localOf is t in the zone of the member's day, which a change of the zone leaves as it is until the next.
func (k *Keeper) localOf(t time.Time, v Voice) time.Time {
	book, err := k.dayBook()
	if err != nil {
		return t.In(k.Zone())
	}
	return t.In(book.at(t, k.Zone(), v).place())
}

// Morning writes the day's summary at summaryHour without an open view, once the member was told of it.
// Without the Control Plane's facts it writes none: a summary of one half would take the day's place.
// It is tried again at the next look, and in the end the opened view writes it.
func (k *Keeper) Morning(ctx context.Context) error {
	v, err := k.voice()
	if err != nil || !v.speaksByDay() {
		return err
	}
	at := k.localOf(k.Now(), v)
	if start := time.Date(at.Year(), at.Month(), at.Day(), summaryHour, 0, 0, 0, at.Location()); at.Before(start) || at.Sub(start) >= morningFor || !k.due(at, "") {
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
	handed.Refresh, handed.morning = "", true
	ctx, cancel = context.WithTimeout(ctx, assistfacts.CollectTimeout)
	defer cancel()
	_, m, err := k.open(ctx, handed)
	if err != nil || m == nil || len(m.Facts) == 0 { // nothing waits: that is no reason to call the member
		return err
	}
	if v.quiet(at) {
		k.unsent = append(k.unsent, m.ID) // Day puts it once they are over
		return nil
	}
	if err := k.Notify(m.ID); err != nil {
		k.unsent = append(k.unsent, m.ID)
		return fmt.Errorf("message %s has no notification yet: %w", m.ID, err)
	}
	return nil
}

// cover takes the events that a summary of the day was written with for told, also those it left to
// "To do": otherwise the night's would follow it at once as a message of their own. Under lock.
func (k *Keeper) cover(facts []Fact) error {
	v, err := k.voice()
	if err != nil || !v.speaksByDay() {
		return err
	}
	now := k.Now()
	book, err := k.today(v, now)
	if err != nil || book.From != v.day.From { // the first look settles what stood before it
		return err
	}
	was := len(book.Told)
	for _, f := range facts {
		age, is := ageOf(f.Fact)
		since, err := time.Parse(time.RFC3339, f.Since)
		// One that is not old enough yet can still become a message.
		if is && err == nil && f.Seen == assistfacts.SeenNow && now.Sub(since) >= age && !slices.Contains(book.Told, event(f)) {
			book.Told = append(book.Told, event(f))
		}
	}
	if len(book.Told) == was {
		return nil
	}
	return k.saveDayBook(book)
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
	if out.Facts == nil || len(out.Sources) == 0 { // some other JSON is not "nothing waits"
		return Handed{}, errors.New("the Control Plane's answer holds no facts")
	}
	return out, nil
}
