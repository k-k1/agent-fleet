package assistmain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
)

// atEight is byDay's fixture on the next morning at 08:01, with a summary of the day before.
func atEight(t *testing.T) (*fixture, *[]asked) {
	f, calls := byDay(t)
	f.open()
	f.k.writes.Wait()
	*calls = nil
	f.now = time.Date(2026, 12, 29, 8, 1, 0, 0, f.now.Location())
	f.own.Facts = []assistfacts.Fact{f.happened("pull_request", "checks_failed", "night", 5*time.Hour)}
	f.handed = Handed{Facts: []Fact{{Fact: fact("schedule", "failed")}}, Sources: []assistfacts.Source{{Name: "schedules", Read: true}}}
	return f, calls
}

// morning runs it once and answers the messages after the first, which is of the day before.
func (f *fixture) morning() []Message {
	f.Helper()
	if err := f.k.Morning(context.Background()); err != nil {
		f.Fatal(err)
	}
	f.k.writes.Wait()
	rec, err := f.k.load()
	if err != nil || len(rec.Messages) == 0 {
		f.Fatalf("messages = %+v, %v", rec.Messages, err)
	}
	return rec.Messages[1:]
}

func TestTheSummaryOfTheMorningNeedsNoView(t *testing.T) {
	f, calls := atEight(t)
	ms := f.morning()
	if len(ms) != 1 || ms[0].Kind != KindSummary || ms[0].Day != "2026-12-29" || ms[0].Said == nil || ms[0].Said.State != SaidDone {
		t.Fatalf("messages = %+v", ms)
	}
	if len(*calls) != 1 || (*calls)[0].trigger != "auto" || !strings.Contains((*calls)[0].prompt, `"kind":"schedule"`) || !f.extracts.Load() {
		t.Errorf("calls = %+v", *calls)
	}
	if len(f.noticed) != 1 || f.noticed[0] != ms[0].ID {
		t.Errorf("notified = %v", f.noticed)
	}
	f.k = f.keeper(f.k.Path()) // a restarted Agent
	f.now = f.now.Add(2 * time.Minute)
	f.morning()
	if v := f.open(); len(v.Messages) != 2 || len(*calls) != 1 || len(f.noticed) != 1 {
		t.Errorf("written again: %+v", v.Messages)
	}
	if ms := f.day(); len(ms) != 2 {
		t.Errorf("the night is told a second time: %+v", ms)
	}
}

func TestWhenTheMorningIsWritten(t *testing.T) {
	yes := true
	for name, c := range map[string]struct {
		change         func(f *fixture)
		written, model bool
		noted          int
	}{
		"at its hour":        {func(*fixture) {}, true, true, 1},
		"before it":          {func(f *fixture) { f.now = f.now.Add(-2 * time.Minute) }, false, false, 0},
		"within the hour":    {func(f *fixture) { f.now = f.now.Add(58 * time.Minute) }, true, true, 1},
		"long after it":      {func(f *fixture) { f.now = f.now.Add(59 * time.Minute) }, false, false, 0},
		"while it is paused": {func(f *fixture) { f.change(VoiceChange{Off: &yes}) }, false, false, 0},
		"paused meanwhile": {func(f *fixture) {
			collect := f.k.Collect
			f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
				f.change(VoiceChange{Off: &yes})
				return collect(ctx, x)
			}
		}, false, false, 0},
		"never told of it":    {func(f *fixture) { _ = os.Remove(f.k.dayVoicePath()) }, false, false, 0},
		"no bridge":           {func(f *fixture) { f.unhanded = errNoBridge }, false, false, 0},
		"without a model":     {func(f *fixture) { f.to = chatx.Destination{} }, true, false, 1},
		"another destination": {func(f *fixture) { f.to = chatx.Destination{Kind: "claude", Route: "bedrock"} }, true, false, 1},
		"one it did not name": {func(f *fixture) {
			f.to = chatx.Destination{Kind: "claude", Route: "bedrock"}
			f.change(VoiceChange{Seen: &f.to}) // an older Console shows the message of the summaries alone
		}, true, false, 1},
		"not known where":      {func(f *fixture) { f.known = false }, true, true, 1},
		"nothing waits":        {func(f *fixture) { f.own.Facts, f.handed.Facts = nil, nil }, true, false, 0},
		"in the quiet hours":   {func(f *fixture) { f.change(VoiceChange{Quiet: &Quiet{From: 22, To: 10}}) }, true, true, 0},
		"a summary of its own": {func(f *fixture) { f.open(); f.k.writes.Wait() }, true, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f, calls := atEight(t)
			c.change(f)
			if ms := f.morning(); (len(ms) == 1) != c.written || (len(*calls) == 1) != c.model || len(f.noticed) != c.noted {
				t.Errorf("messages = %+v, %d calls, notified = %v", ms, len(*calls), f.noticed)
			}
		})
	}
}

// A summary of one half would take the day's place.
func TestTheMorningWaitsForTheControlPlane(t *testing.T) {
	f, _ := atEight(t)
	f.unhanded = errors.New("down")
	if err := f.k.Morning(context.Background()); err == nil {
		t.Error("the failure is not told")
	}
	f.unhanded, f.now = nil, f.now.Add(2*time.Minute)
	if ms := f.morning(); len(ms) != 1 {
		t.Errorf("not tried again: %+v", ms)
	}
}

func TestANotificationWaitsForTheEndOfTheQuietHours(t *testing.T) {
	f, _ := atEight(t)
	f.change(VoiceChange{Quiet: &Quiet{From: 22, To: 10}})
	id := f.morning()[0].ID
	if f.day(); len(f.noticed) != 0 {
		t.Errorf("notified = %v", f.noticed)
	}
	f.now = f.now.Add(2 * time.Hour)
	if f.day(); len(f.noticed) != 1 || f.noticed[0] != id {
		t.Errorf("notified = %v", f.noticed)
	}
}

func TestAFailedNotificationOfTheMorningIsTriedAgain(t *testing.T) {
	f, _ := atEight(t)
	f.unnotified = errors.New("full")
	if err := f.k.Morning(context.Background()); err == nil {
		t.Error("the failure is not told")
	}
	f.k.writes.Wait()
	if f.day(); len(f.noticed) != 1 {
		t.Errorf("notified = %v", f.noticed)
	}
}

// What the summary covers is old enough to be told; the rest can still become a message.
func TestAnEventBesideTheSummaryIsStillTold(t *testing.T) {
	f, _ := atEight(t)
	f.own.Facts = nil
	for _, v := range []string{"a", "b", "c"} {
		f.own.Facts = append(f.own.Facts, f.happened("session", "question", v, time.Hour))
	}
	f.own.Facts = append(f.own.Facts, f.happened("pull_request", "checks_failed", "old", time.Hour), f.happened("pull_request", "checks_failed", "young", time.Minute))
	f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
		return "", errors.New("down")
	}
	f.morning()
	f.now = f.now.Add(3 * time.Minute)
	if ms := f.day(); len(ms) != 3 || keys(ms[2].Facts) != "pull_request:young" {
		t.Errorf("messages = %+v", ms)
	}
	if b, _ := f.k.dayBook(); slices.Contains(b.Told, "pull_request:old\nold") {
		t.Errorf("a covered event was claimed: %q", b.Told)
	}
}

// A member who travels west lives the same date twice, and one whose summary was pressed for early
// still gets the day's.
func TestTheDaysPlaceIsItsOwn(t *testing.T) {
	f, _ := atEight(t)
	_ = os.Remove(f.k.Path())
	f.now = f.now.Add(-2 * time.Minute) // nor does the first summary there ever is come before its hour
	if err := f.k.Morning(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.k.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("written early: %v", err)
	}
	f.now = f.now.Add(2 * time.Minute)
	if v := f.open(); len(v.Messages) != 1 || v.Messages[0].Day != "2026-12-29" {
		t.Fatalf("messages = %+v", v.Messages)
	}
	f.k.writes.Wait()
	_ = os.Remove(f.k.dayPath()) // without the day's own zone
	honolulu, err := time.LoadLocation("Pacific/Honolulu")
	if err != nil {
		t.Fatal(err)
	}
	f.now = time.Date(2026, 12, 28, 13, 30, 0, 0, honolulu)
	if v := f.open(); len(v.Messages) != 1 {
		t.Errorf("a second summary: %+v", v.Messages)
	}

	f, _ = atEight(t)
	f.now = f.now.Add(-time.Hour)
	if v := f.refresh("early"); len(v.Messages) != 2 || v.Messages[1].Day != "" {
		t.Errorf("messages = %+v", v.Messages)
	}
	f.k.writes.Wait()
	f.now = f.now.Add(time.Hour)
	if ms := f.morning(); len(ms) != 2 || ms[1].Day != "2026-12-29" {
		t.Errorf("messages = %+v", ms)
	}
}

func TestTheControlPlanesAnswer(t *testing.T) {
	status, body := http.StatusOK, `{"facts":[],"sources":[{"name":"queues","read":true}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/assistant-facts" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	t.Setenv("AF_CP_INTERNAL_URL", "")
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_ASSISTANT_TOKEN", "")
	if _, err := fromCP(context.Background()); !errors.Is(err, errNoBridge) {
		t.Errorf("without a token: %v", err)
	}
	t.Setenv("AF_ASSISTANT_TOKEN", "tok")
	if h, err := fromCP(context.Background()); err != nil || len(h.Sources) != 1 {
		t.Errorf("%+v %v", h, err)
	}
	for _, b := range []string{`{}`, `<html>`, `{"facts":null,"sources":[{"name":"queues","read":true}]}`, `{"facts":[],"sources":[]}`, `{"facts":[],"sources":[{"name":"queues","read":false}]}`} {
		if body = b; true {
			if _, err := fromCP(context.Background()); err == nil {
				t.Errorf("%s is taken for an answer", b)
			}
		}
	}
	status, body = http.StatusUnauthorized, `{"facts":[],"sources":[{"name":"queues","read":true}]}`
	if _, err := fromCP(context.Background()); err == nil {
		t.Error("a refusal is taken for an answer")
	}
}

func TestAPauseDropsTheNotificationThatWaits(t *testing.T) {
	yes, no := true, false
	f, _ := atEight(t)
	f.change(VoiceChange{Quiet: &Quiet{From: 22, To: 10}})
	f.morning()
	f.now = f.now.Add(time.Hour)
	f.change(VoiceChange{Off: &yes})
	f.change(VoiceChange{Off: &no}) // before the next look
	f.now = f.now.Add(time.Hour)
	if f.day(); len(f.noticed) != 0 {
		t.Errorf("notified = %v", f.noticed)
	}

	f, _ = atEight(t) // the quiet hours change during the collection
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
		f.change(VoiceChange{Quiet: &Quiet{From: 22, To: 10}})
		return collect(ctx, x)
	}
	if ms := f.morning(); len(ms) != 1 || len(f.noticed) != 0 {
		t.Errorf("messages = %+v, notified = %v", ms, f.noticed)
	}
}

// The text of the morning goes only where the message that tells of it said, up to the call.
func TestTheMorningAsksForItsOwnConsentAgain(t *testing.T) {
	other := chatx.Destination{Kind: "claude", Route: "bedrock"}
	f, calls := atEight(t)
	f.probe = func() {
		f.to = other
		f.change(VoiceChange{Seen: &other, Terms: dayTerms})
		f.to = home
		f.change(VoiceChange{Seen: &home}) // an older Console
	}
	if ms := f.morning(); len(ms) != 1 || ms[0].Said.State != SaidFailed || len(*calls) != 0 {
		t.Errorf("messages = %+v, %d calls", ms, len(*calls))
	}
}

func TestADayOfAMemberWhoWentWest(t *testing.T) {
	f, _ := atEight(t)
	honolulu, err := time.LoadLocation("Pacific/Honolulu")
	if err != nil {
		t.Fatal(err)
	}
	f.k.Zone = func() *time.Location { return honolulu }
	if ms := f.morning(); len(ms) != 0 { // 08:01 in Tokyo, where the day of the 28th began
		t.Errorf("the 29th is written on the 28th: %+v", ms)
	}
	f.now = time.Date(2026, 12, 29, 8, 1, 0, 0, honolulu)
	if ms := f.morning(); len(ms) != 1 || ms[0].Day != "2026-12-29" {
		t.Errorf("messages = %+v", ms)
	}
}

// Such an Agent can have written today's under the date of the workspace, before or beside this one.
func TestASummaryOfAnEarlierAgentCounts(t *testing.T) {
	f, _ := atEight(t)
	rec, err := f.k.load()
	if err != nil {
		t.Fatal(err)
	}
	rec.Messages = append(rec.Messages, Message{ID: "old", Kind: KindSummary, Day: "2026-12-28", At: f.now.UTC().Format(time.RFC3339)})
	if err := f.k.save(rec, nil); err != nil {
		t.Fatal(err)
	}
	if ms := f.morning(); len(ms) != 1 || ms[0].ID != "old" {
		t.Errorf("messages = %+v", ms)
	}
}

// What the view's summary holds is not told by a message that was under way beside it.
func TestASummaryTakesThePlaceOfTheMessageUnderWay(t *testing.T) {
	f, _ := atEight(t)
	f.probe = func() {
		f.probe = nil
		f.now = f.now.Add(time.Second)
		f.open()
		f.k.writes.Wait()
	}
	ms := f.day()
	if len(ms) != 2 || ms[1].Kind != KindSummary || len(f.noticed) != 0 {
		t.Errorf("messages = %+v", ms)
	}
}

// A caller in the workspace can hand down what it likes. It silences no event.
func TestOnlyTheAgentsOwnFactsAreCovered(t *testing.T) {
	f, _ := atEight(t)
	event := f.own.Facts[0]
	f.own.Facts = []assistfacts.Fact{f.happened("session", "question", "a", time.Hour), f.happened("session", "question", "b", time.Hour), f.happened("session", "question", "c", time.Hour)}
	if _, err := f.k.Open(context.Background(), Handed{Facts: []Fact{{Fact: event}}}); err != nil {
		t.Fatal(err)
	}
	f.own.Facts = append(f.own.Facts, event)
	if ms := f.day(); len(ms) != 3 || keys(ms[2].Facts) != event.Key {
		t.Errorf("messages = %+v", ms)
	}
}

func TestAStoredSummaryIsNotifiedWhateverFailsAfterIt(t *testing.T) {
	f, _ := atEight(t)
	if err := f.k.saveThreads([]Thread{{ID: "t1", Key: "k", Version: "v", State: ThreadStarting, At: f.now.UTC().Format(time.RFC3339)}}); err != nil {
		t.Fatal(err)
	}
	path := f.k.threadsPath()
	var broken sync.Once // the model's call asks for the path too
	f.k.Path = func(p string) func() string {
		return func() string {
			if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), `"2026-12-29"`) { // the summary is stored
				broken.Do(func() {
					_ = os.Remove(path)
					_ = os.MkdirAll(path+"/x", 0o700)
				})
			}
			return p
		}
	}(f.k.Path())
	if err := f.k.Morning(context.Background()); err == nil || len(f.noticed) != 1 {
		t.Errorf("err = %v, notified = %v", err, f.noticed)
	}
	f.k.writes.Wait()
}

// The coverage is stored with the summary or not at all.
func TestASummaryThatWasNotStoredCoversNothing(t *testing.T) {
	f, _ := atEight(t)
	ctx, cancel := context.WithCancel(context.Background())
	path, claims := f.k.Path(), f.k.claimsPath()
	f.k.Path = func() string {
		if b, err := os.ReadFile(claims); err == nil && strings.Contains(string(b), "2026-12-29") {
			cancel() // the member closes the view as the summary is about to be stored
		}
		return path
	}
	if _, err := f.k.Open(ctx, Handed{signed: true}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.k.Path = func() string { return path }
	if ms := f.day(); len(ms) != 2 || ms[1].Kind != KindDay {
		t.Errorf("messages = %+v", ms)
	}
}

func TestASummaryTakesOnlyWhatItCovers(t *testing.T) {
	f, _ := atEight(t)
	f.own.Facts = nil
	for _, v := range []string{"a", "b", "c"} {
		f.own.Facts = append(f.own.Facts, f.happened("session", "question", v, time.Hour))
	}
	f.own.Facts = append(f.own.Facts, f.happened("pull_request", "checks_failed", "old", time.Hour), f.happened("pull_request", "checks_failed", "young", time.Minute))
	f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
		return "", errors.New("down")
	}
	f.probe = func() {
		f.probe = nil
		f.open()
		f.k.writes.Wait()
	}
	ms := f.day()
	if len(ms) != 3 || ms[1].Kind != KindSummary || keys(ms[2].Facts) != "pull_request:young" || ms[2].Said != nil {
		t.Errorf("messages = %+v", ms)
	}
}

func TestTheDayOfASummaryIsThatOfItsZone(t *testing.T) {
	zone := func(name string) *time.Location {
		l, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	at := func(l *time.Location, day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, l)
	}
	newYork, london, honolulu, tokyo := zone("America/New_York"), zone("Europe/London"), zone("Pacific/Honolulu"), zone("Asia/Tokyo")
	for name, c := range map[string]struct {
		now  time.Time
		old  bool // without its zone, by an earlier Agent of a workspace in UTC
		next time.Time
		due  bool
	}{
		"the next day further east":              {at(newYork, 28, 22, 0), false, at(london, 29, 8, 1), true},
		"before its day has ended":               {at(newYork, 28, 8, 1), false, at(tokyo, 29, 8, 30), false},
		"an earlier Agent's of the evening":      {at(honolulu, 28, 18, 0), true, at(honolulu, 29, 8, 1), true},
		"an earlier Agent's of the same morning": {at(tokyo, 29, 8, 0), true, at(tokyo, 29, 8, 1), false},
	} {
		t.Run(name, func(t *testing.T) {
			f, no := setup(t), true
			f.change(VoiceChange{Off: &no}) // the messages of the day hold no zone
			f.now = c.now
			f.open()
			if c.old {
				rec, err := f.k.load()
				if err != nil {
					t.Fatal(err)
				}
				rec.Messages[0].Zone, rec.Messages[0].Day = "", c.now.UTC().Format(time.DateOnly)
				if err := f.k.save(rec, nil); err != nil {
					t.Fatal(err)
				}
			}
			f.now = c.next
			if v := f.open(); (len(v.Messages) == 2) != c.due || v.Messages[0].Zone != "" || v.Messages[0].Covers != nil {
				t.Errorf("messages = %+v", v.Messages)
			}
		})
	}
}

// What a summary will keep is not known while it is written.
func TestAMessageWaitsForTheSummaryThatIsWritten(t *testing.T) {
	f, _ := atEight(t)
	old, young := f.happened("pull_request", "checks_failed", "old", time.Hour), f.happened("pull_request", "checks_failed", "young", time.Minute)
	f.own.Facts = []assistfacts.Fact{old, young}
	done := make(chan struct{})
	first := true
	f.ask = func(context.Context, chatx.Destination, string, string, string) (string, error) {
		<-done
		return aboutOne, nil // of f1, the old one
	}
	f.probe = func() {
		if first {
			first = false
			f.open()
		}
	}
	if ms := f.day(); len(ms) != 2 || ms[1].Said.State != SaidWriting {
		t.Fatalf("messages = %+v", ms)
	}
	close(done)
	f.k.writes.Wait()
	if ms := f.day(); len(ms) != 3 || keys(ms[1].Facts) != old.Key || keys(ms[2].Facts) != young.Key {
		t.Errorf("messages = %+v", ms)
	}
}

func TestARunFromBeforeAPauseWritesNothing(t *testing.T) {
	yes, no := true, false
	f, _ := atEight(t)
	pull := f.k.FromCP
	f.k.FromCP = func(ctx context.Context) (Handed, error) {
		f.k.FromCP = pull
		f.change(VoiceChange{Off: &yes})
		f.now = f.now.Add(time.Second)
		f.change(VoiceChange{Off: &no})
		return pull(ctx)
	}
	if ms := f.morning(); len(ms) != 0 {
		t.Errorf("messages = %+v", ms)
	}
	if ms := f.morning(); len(ms) != 1 || len(f.noticed) != 1 {
		t.Errorf("messages = %+v, notified = %v", ms, f.noticed)
	}
}

func TestTheSummarySettlesTheZoneOfTheDay(t *testing.T) {
	zones := map[string]*time.Location{}
	for _, name := range []string{"Pacific/Honolulu", "America/New_York", "Australia/Brisbane", "Asia/Tokyo"} {
		l, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		zones[name] = l
	}
	yes, no := true, false
	f, _ := speaking(t, good)
	here := zones["Pacific/Honolulu"]
	f.k.Zone = func() *time.Location { return here }
	f.change(VoiceChange{Off: &yes, Terms: dayTerms, Seen: &home})
	f.now = time.Date(2026, 12, 28, 9, 0, 0, 0, here)
	f.open()
	f.now, here = f.now.Add(12*time.Hour), zones["Asia/Tokyo"]
	f.change(VoiceChange{Off: &no})
	f.day()
	if b, err := f.k.dayBook(); err != nil || b.Date != "2026-12-28" || b.Zone != "Pacific/Honolulu" {
		t.Errorf("the messages take another day: %+v %v", b, err)
	}

	f = setup(t) // a request that began before the change of the zone, and one after it
	here = zones["America/New_York"]
	f.k.Zone = func() *time.Location { return here }
	f.now = time.Date(2026, 12, 28, 17, 0, 0, 0, here)
	collect := f.k.Collect
	f.k.Collect = func(ctx context.Context, x bool) (assistfacts.Snapshot, error) {
		f.k.Collect = collect
		was := here
		here = zones["America/New_York"]
		f.open() // stored first
		here = was
		return collect(ctx, x)
	}
	here = zones["Australia/Brisbane"]
	if v := f.open(); len(v.Messages) != 1 || v.Messages[0].Day != "2026-12-28" {
		t.Errorf("messages = %+v", v.Messages)
	}
}
