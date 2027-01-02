package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
)

type fixture struct {
	*testing.T
	k    *Keeper
	now  time.Time
	own  assistfacts.Snapshot
	fail error
	over bool
	// extracts: the last collection was asked for them.
	extracts atomic.Bool
	to       chatx.Destination
	known    bool
	ask      func(ctx context.Context, to chatx.Destination, trigger, persona, prompt string) (string, error)
	problem  func(string) string
	// probe runs before the call is allowed.
	probe func()
	// screen is the session on screen, noticed the messages that were notified.
	screen  string
	noticed []string
	// until is the push deadline of the last notification.
	until time.Time
	// handed is what the Control Plane answers the Agent, unhanded its failure.
	handed   Handed
	unhanded error
	// unnotified fails the next notification.
	unnotified error
}

func setup(t *testing.T) *fixture {
	tokyo, err := time.LoadLocation("Asia/Tokyo") // a day is stored with the name of its zone
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{T: t, now: time.Date(2026, 12, 27, 23, 30, 0, 0, tokyo)}
	f.k = f.keeper(filepath.Join(t.TempDir(), "assistant-main", "main.json"))
	return f
}

func (f *fixture) keeper(path string) *Keeper {
	k := &Keeper{Path: func() string { return path }, Now: func() time.Time { return f.now },
		Collect: func(_ context.Context, extracts bool) (assistfacts.Snapshot, error) {
			f.extracts.Store(extracts)
			return f.own, f.fail
		},
		To:   func() (chatx.Destination, bool) { return f.to, f.known },
		Lang: func() string { return "ja" },
		Ask: func(ctx context.Context, to chatx.Destination, allowed func() error, trigger, persona, prompt string) (string, error) {
			if f.probe != nil {
				f.probe()
			}
			if err := allowed(); err != nil {
				return "", err
			}
			return f.ask(ctx, to, trigger, persona, prompt)
		},
		Problem: func(s string) string {
			if f.problem == nil {
				return ""
			}
			return f.problem(s)
		},
		Zone: func() *time.Location { return f.now.Location() }, OnScreen: func(n string) bool { return n == f.screen },
		Notify: func(id string, until time.Time) error {
			if err := f.unnotified; err != nil {
				f.unnotified = nil
				return err
			}
			f.noticed, f.until = append(f.noticed, id), until
			return nil
		},
		FromCP:   func(context.Context) (Handed, error) { return f.handed, f.unhanded },
		Notified: func(_ Fact, reason string) bool { return reason != "checks_failed" && reason != "sign_in_again" },

		Over: func(string, string) bool { return f.over }}
	f.Cleanup(k.writes.Wait)
	return k
}

func (f *fixture) open(handed ...Fact) View {
	f.Helper()
	v, err := f.k.Open(context.Background(), Handed{Facts: handed, signed: true})
	if err != nil {
		f.Fatal(err)
	}
	return v
}

func fact(kind, reason string) assistfacts.Fact {
	return assistfacts.Fact{Key: kind + ":" + reason, Version: "v", Kind: kind, Reasons: []string{reason}, Since: "t", ObservedAt: "t", Seen: "now"}
}

func keys(facts []Fact) string {
	var out []string
	for _, f := range facts {
		out = append(out, f.Key)
	}
	return strings.Join(out, " ")
}

func TestTheSummaryNamesTheMostPressingOfBothSides(t *testing.T) {
	f := setup(t)
	f.own.Facts = []assistfacts.Fact{fact("working_copy", "unpushed"), fact("pull_request", "ready"), fact("session", "question")}
	v := f.open(Fact{Fact: fact("work_item", "open"), Repo: "acme/web", Started: []Started{{Session: "s1"}}}, Fact{Fact: fact("schedule", "failed")}, Fact{Fact: fact("later", "x")})
	if got := keys(v.Facts); got != "session:question schedule:failed pull_request:ready working_copy:unpushed work_item:open later:x" {
		t.Errorf("order = %s", got)
	}
	if len(v.Messages) != 1 || v.Messages[0].Day != "2026-12-27" || v.Messages[0].More != 3 {
		t.Fatalf("messages = %+v", v.Messages)
	}
	if got := keys(v.Messages[0].Facts); got != "session:question schedule:failed pull_request:ready" {
		t.Errorf("proposed = %s", got)
	}
	if last := v.Facts[4]; last.Repo != "acme/web" || len(last.Started) != 1 {
		t.Errorf("the Control Plane's fields were lost: %+v", last)
	}
}

func TestARankKnowsItsPlace(t *testing.T) {
	for _, c := range []struct {
		first, second Fact
	}{
		{Fact{Fact: fact("queue", "held")}, Fact{Fact: fact("queue", "paused")}},
		{Fact{Fact: fact("work_item", "in_progress")}, Fact{Fact: fact("work_item", "open")}},
		{Fact{Fact: assistfacts.Fact{Kind: "schedule", Reasons: []string{"approval", "failed"}}}, Fact{Fact: fact("schedule", "failed")}},
		{Fact{Fact: assistfacts.Fact{Kind: "schedule", Reasons: []string{"failed", "approval"}}}, Fact{Fact: fact("schedule", "failed")}},
	} {
		if rank(c.first) >= rank(c.second) {
			t.Errorf("%v (%d) does not come before %v (%d)", c.first.Reasons, rank(c.first), c.second.Reasons, rank(c.second))
		}
	}
}

func TestOneSummaryADay(t *testing.T) {
	f := setup(t)
	first := f.open()
	f.own.Facts = []assistfacts.Fact{fact("session", "question")}
	f.now = f.now.Add(10 * time.Minute)
	f.k = f.keeper(f.k.Path()) // a restarted Agent
	v := f.open()
	if len(v.Messages) != 1 || v.Messages[0].ID != first.Messages[0].ID || len(v.Messages[0].Facts) != 0 || len(v.Facts) != 1 {
		t.Fatalf("the same day: %+v", v)
	}
	f.now = f.now.Add(8*time.Hour + 19*time.Minute) // past the local midnight, 07:59
	if v = f.open(); len(v.Messages) != 1 {
		t.Fatalf("before its hour the view shows the last: %+v", v.Messages)
	}
	f.now = f.now.Add(time.Minute) // the same day in UTC
	if v = f.open(); len(v.Messages) != 2 || v.Messages[1].Day != "2026-12-28" {
		t.Fatalf("the next day: %+v", v.Messages)
	}
	f.now = f.now.Add(-time.Hour)
	if v = f.open(); len(v.Messages) != 2 {
		t.Errorf("a clock set back wrote the day again: %+v", v.Messages)
	}
}

func TestTheSummarySaysWhatCouldNotBeRead(t *testing.T) {
	f := setup(t)
	f.own.Sources = []assistfacts.Source{{Name: "sessions", Read: true}, {Name: "pull_requests", Read: false},
		{Name: "working_copies", Read: true, Gaps: []assistfacts.Gap{{Reason: assistfacts.GapBusy}, {Reason: assistfacts.GapBusy}, {Reason: assistfacts.GapUnreadable}}},
		{Name: "mcp_sign_ins", Read: true, Gaps: []assistfacts.Gap{{Reason: assistfacts.GapUnmeasured}}}}
	v, err := f.k.Open(context.Background(), Handed{Sources: []assistfacts.Source{{Name: "queues"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(v.Messages[0].Unsure); got != "[{pull_requests [unreadable]} {working_copies [busy unreadable]} {mcp_sign_ins [never_measured]} {queues [unreadable]}]" {
		t.Errorf("unsure = %s", got)
	}
	if len(v.Sources) != 5 {
		t.Errorf("sources = %+v", v.Sources)
	}
}

// Two collections that overlap midnight: each speaks of the day it was asked on, in either order.
func TestACollectionPastMidnightKeepsItsDay(t *testing.T) {
	f := setup(t)
	f.now = time.Date(2026, 12, 27, 23, 59, 0, 0, f.now.Location())
	collect := f.k.Collect
	past := func(ctx context.Context, extracts bool) (assistfacts.Snapshot, error) {
		f.now = f.now.Add(2 * time.Minute)
		return collect(ctx, extracts)
	}
	f.k.Collect = past
	if m := f.open().Messages; len(m) != 1 || m[0].Day != "2026-12-27" || m[0].At != "2026-12-27T14:59:00Z" {
		t.Fatalf("asked before midnight: %+v", m)
	}
	f.k.Collect = collect
	f.now = f.now.Add(8 * time.Hour)
	if m := f.open().Messages; len(m) != 2 || m[1].Day != "2026-12-28" {
		t.Fatalf("asked after midnight: %+v", m)
	}

	g := setup(t)
	g.now = time.Date(2026, 12, 27, 23, 59, 0, 0, g.now.Location())
	collect = g.k.Collect
	g.k.Collect = func(ctx context.Context, extracts bool) (assistfacts.Snapshot, error) {
		g.k.Collect = collect
		g.now = g.now.Add(2 * time.Minute)
		g.open() // the later request is the first to be done
		return collect(ctx, extracts)
	}
	if m := g.open().Messages; len(m) != 1 || m[0].Day != "2026-12-28" {
		t.Errorf("yesterday's summary was put after today's: %+v", m)
	}
}

func TestARequestThatWasGivenUpWritesNothing(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	path, asked := f.k.Path(), 0
	f.k.Path = func() string {
		if asked++; asked == 21 { // the write, after the voice twice, what is hidden, the day of the last summary and of the messages three times, the claims of the day, the answers, the lock, the claims and both reads
			cancel()
		}
		return path
	}
	if _, err := f.k.Open(ctx, Handed{}); !errors.Is(err, context.Canceled) || asked != 21 {
		t.Errorf("err = %v after %d paths", err, asked)
	}
	if _, err := os.Stat(f.k.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a summary was recorded: %v", err)
	}
}

func TestReadOnlyGoesForward(t *testing.T) {
	f := setup(t)
	a := f.open().Messages[0].ID
	f.now = f.now.Add(24 * time.Hour)
	b := f.open().Messages[1].ID
	for _, id := range []string{b, a} {
		if err := f.k.Read(id); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.open().ReadTo; got != b {
		t.Errorf("read to %s, want %s", got, b)
	}
	if err := f.k.Read("none"); !errors.Is(err, ErrUnknownMessage) {
		t.Errorf("an unknown message: %v", err)
	}
}

func TestTheRecordIsLimited(t *testing.T) {
	f := setup(t)
	var v View
	for range maxMessages + 2 {
		v = f.open()
		f.now = f.now.Add(24 * time.Hour)
	}
	if len(v.Messages) != maxMessages || v.Messages[0].Day != "2026-12-29" {
		t.Errorf("%d messages from %s", len(v.Messages), v.Messages[0].Day)
	}
}

func TestAFailedCollectionSaysNothing(t *testing.T) {
	f := setup(t)
	f.fail = errors.New("no ledger")
	if _, err := f.k.Open(context.Background(), Handed{}); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(f.k.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a summary was recorded: %v", err)
	}
}

func TestADamagedMessageIsLeftOutAndTheRestStays(t *testing.T) {
	const good = `{"id":"ID","kind":"summary","at":"t","day":"d","facts":[]}`
	msg := func(id string) string { return strings.Replace(good, "ID", id, 1) }
	for name, c := range map[string]struct{ bad, readTo, wantRead string }{
		"no id":                    {msg(""), "a", "a"},
		"twice":                    {msg("a"), "a", "a"},
		"no time":                  {`{"id":"x","kind":"summary","facts":[]}`, "x", "a"},
		"a fact without its key":   {`{"id":"x","kind":"summary","at":"t","facts":[{"kind":"session"}]}`, "b", "b"},
		"no id, nothing read":      {msg(""), "", ""},
		"facts of another type":    {`{"id":"x","kind":"summary","at":"t","facts":{}}`, "x", "a"},
		"a message that is a text": {`"x"`, "b", "b"},
		"unsure of nothing":        {`{"id":"x","kind":"summary","at":"t","unsure":[{}]}`, "", ""},
	} {
		f := setup(t)
		f.open()
		body := `{"messages":[` + msg("a") + "," + c.bad + "," + msg("b") + `],"readTo":"` + c.readTo + `"}`
		if err := os.WriteFile(f.k.Path(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		v := f.open()
		if len(v.Messages) != 3 || v.Messages[0].ID != "a" || v.Messages[1].ID != "b" || v.ReadTo != c.wantRead {
			t.Errorf("%s: read to %q of %+v", name, v.ReadTo, v.Messages)
		}
	}
}

func TestADamagedReadMarkLeavesTheMessages(t *testing.T) {
	f := setup(t)
	id := f.open().Messages[0].ID
	b, err := os.ReadFile(f.k.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.k.Path(), []byte(strings.TrimSuffix(string(b), "}")+`,"readTo":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := f.open(); len(v.Messages) != 1 || v.Messages[0].ID != id || v.ReadTo != "" {
		t.Errorf("read to %q of %+v", v.ReadTo, v.Messages)
	}
}

func TestADamagedRecordStartsOverAndAnUnreadableOneDoesNot(t *testing.T) {
	f := setup(t)
	f.open()
	if err := os.WriteFile(f.k.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := f.open(); len(v.Messages) != 1 {
		t.Errorf("messages = %+v", v.Messages)
	}
	if err := os.Remove(f.k.Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.k.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.k.Open(context.Background(), Handed{}); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Errorf("a record that could not be read was taken for an empty one: %v", err)
	}
}

func TestHandlers(t *testing.T) {
	f := setup(t)
	post := func(h func(http.ResponseWriter, *http.Request, *Keeper), body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), f.k)
		return rec
	}
	rec := post(handleOpen, `{"facts":[{"key":"work_item:github:a#1","version":"1","kind":"work_item","reasons":["open"],"itemKind":"issue","since":"t","observedAt":"t","seen":"now"}],"sources":[]}`)
	var v View
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 || len(v.Facts) != 1 || v.Facts[0].ItemKind != "issue" {
		t.Fatalf("open: %d %s %v", rec.Code, rec.Body, err)
	}
	for body, code := range map[string]int{`{"id":` + strconv.Quote(v.Messages[0].ID) + `}`: 204, `{"id":"x"}`: 404, `{}`: 400, `{`: 400} {
		if rec := post(handleRead, body); rec.Code != code {
			t.Errorf("read %s: %d, want %d", body, rec.Code, code)
		}
	}
	if rec := post(handleOpen, `{`); rec.Code != 400 {
		t.Errorf("a broken body: %d", rec.Code)
	}
	f.fail = errors.New("secret detail")
	if rec := post(handleOpen, `{}`); rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("a failure: %d %s", rec.Code, rec.Body)
	}
}
