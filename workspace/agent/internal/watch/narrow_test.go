package watch

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"
)

// listSource has one event that stands for a growing list, one item to a version.
type listSource struct {
	fakeSource
	n int
}

func (l *listSource) Poll(context.Context, SubjectID, json.RawMessage, []string) ([]Event, json.RawMessage, Hint, error) {
	return []Event{ev("pr.merged", strconv.Itoa(l.n))}, json.RawMessage(strconv.Itoa(l.n)), Hint{After: time.Minute}, nil
}

func (l *listSource) Narrow(ev Event, cursor json.RawMessage, _ Subscription, told string) (Event, bool) {
	n, _ := strconv.Atoi(string(cursor))
	last, _ := strconv.Atoi(told)
	for i := last + 1; i <= n; i++ {
		ev.Data = append(ev.Data, DataItem{Text: strconv.Itoa(i)})
	}
	return ev, n > last
}

// What waited while the session was busy is in the next notice, and nothing is told twice.
func TestNarrowedEventCoversWhatWaited(t *testing.T) {
	src := &listSource{n: 1}
	sink := &listSink{fakeSink: fakeSink{answer: Wait}}
	e, _, c := newTestEngine(src, sink)
	if _, err := e.Subscribe(context.Background(), Request{Owner: "a", Source: "fake", Ref: "o/r#1", Types: []string{"pr.merged"}, Until: UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	tick := func(n int) {
		src.n = n
		c.add(2 * time.Minute)
		e.Tick(context.Background())
	}
	tick(1)
	tick(2)
	sink.answer = Ready
	tick(3)
	tick(3)
	tick(4)
	if want := [][]string{{"1", "2", "3"}, {"4"}}; !slices.EqualFunc(sink.lists, want, slices.Equal) {
		t.Errorf("told %v, want %v", sink.lists, want)
	}
}

type listSink struct {
	fakeSink
	lists [][]string
}

func (s *listSink) Inject(_ Subscription, evs []Event) error {
	var l []string
	for _, d := range evs[0].Data {
		l = append(l, d.Text)
	}
	s.lists = append(s.lists, l)
	return nil
}
