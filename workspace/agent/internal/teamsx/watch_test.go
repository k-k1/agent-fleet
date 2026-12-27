package teamsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

const testBase = "/v1.0/teams/" + testTeam + "/channels/" + testChannel

// watchFixture is a channel watched by the member "o", with a fake Control Plane and Graph.
type watchFixture struct {
	*fakeGraph
	t      *testing.T
	w      *MentionWatch
	now    time.Time
	cursor json.RawMessage
	sub    watch.Subscription
	poked  int

	refuse string // the Control Plane's error code, "" for none
	answer map[string]any
	calls  []string
	leases []leaseIn
	made   []subscriptionIn
	gone   []string
	status int // of the creation
}

func newWatchFixture(t *testing.T) *watchFixture {
	f := &watchFixture{fakeGraph: newFakeGraph(t), t: t, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), status: http.StatusCreated}
	f.answer = map[string]any{"id": "c1", "team": testTeam, "channel": testChannel, "seq": 0, "maker": true,
		"url": "https://af.example/n/c1", "client_state": "secret-1"}
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-watch" {
			t.Errorf("%s without the watch token", r.URL.Path)
		}
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if f.refuse != "" {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `{"error":{"code":%q}}`, f.refuse)
			return
		}
		if r.URL.Path == "/internal/watch-teams" {
			var in watchTeamsIn
			_ = json.NewDecoder(r.Body).Decode(&in)
			out := []any{}
			if len(in.Channels) > 0 {
				out = append(out, f.answer)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"channels": out})
			return
		}
		if r.Method == http.MethodPut {
			var in leaseIn
			_ = json.NewDecoder(r.Body).Decode(&in)
			f.leases = append(f.leases, in)
			if in.Subscription != "" {
				f.answer["subscription"], f.answer["live"], f.answer["seq"] = in.Subscription, true, f.answer["seq"].(int)+1
			}
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(cp.Close)
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_CP_INTERNAL_URL", "")
	t.Setenv("AF_WATCH_TOKEN", "synthetic-watch")
	f.json("/v1.0/teams/"+testTeam, map[string]any{"displayName": "Support"})
	f.json(testBase, map[string]any{"displayName": "Questions", "webUrl": "https://teams.microsoft.com/l/channel/x"})
	f.json(testMessages, map[string]any{"value": []any{}})
	f.routes["/v1.0/subscriptions"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"value":[{"id":"stale","notificationUrl":"https://af.example/n/c1"},{"id":"foreign","notificationUrl":"https://other.example/"}]}`))
			return
		}
		var in subscriptionIn
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.made = append(f.made, in)
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"id":"s1","error":{"code":"Refused"}}`))
	}
	for _, id := range []string{"stale", "foreign", "s1"} {
		f.routes["/v1.0/subscriptions/"+id] = func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				f.gone = append(f.gone, id)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}
	}
	f.w = NewMentionWatch()
	f.w.Now = func() time.Time { return f.now }
	f.w.Poke = func(watch.SubjectID) { f.poked++ }
	return f
}

// start makes the watch and lets the subscription settle.
func (f *watchFixture) start() {
	f.t.Helper()
	res, err := f.w.Resolve(context.Background(), testTeam+"/"+testChannel, "")
	if err != nil {
		f.t.Fatal(err)
	}
	f.cursor = f.w.SeedCursor(nil, res.Seed)
	f.sub = watch.Subscription{Subject: res.Subject, Created: f.now}
	f.sync()
	f.sync()
	f.poll()
}

func (f *watchFixture) sync() { f.w.Sync(context.Background(), []watch.SubjectID{f.sub.Subject}) }

// poll reads as the engine does and returns the notice's event, if there is one.
func (f *watchFixture) poll() (watch.Event, bool) {
	f.t.Helper()
	evs, cursor, _, err := f.w.Poll(context.Background(), f.sub.Subject, f.cursor, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.cursor = cursor
	if len(evs) == 0 {
		return watch.Event{}, false
	}
	return f.w.Narrow(evs[0], cursor, f.sub, f.sub.Told[EventMention])
}

func (f *watchFixture) told(ev watch.Event) {
	f.sub.Told = map[string]string{EventMention: ev.Version}
}

func (f *watchFixture) news(from, to int, extra string, ms ...string) int {
	list := []string{}
	for _, m := range ms {
		id, root, _ := strings.Cut(m, "@")
		list = append(list, fmt.Sprintf(`{"id":%q,"root":%q}`, id, root))
	}
	return call(f.w.HandleNews, fmt.Sprintf(`{"channel":"c1","from":%d,"to":%d,"messages":[%s]%s}`, from, to, strings.Join(list, ","), extra)).Code
}

func by(m map[string]any, user string, mentions ...string) map[string]any {
	m["from"] = map[string]any{"user": map[string]any{"id": user, "displayName": user}}
	list := []any{}
	for _, id := range mentions {
		list = append(list, map[string]any{"mentioned": map[string]any{"user": map[string]any{"id": id}}})
	}
	m["mentions"] = list
	return m
}

// The card counts its items, so an author without a readable name still takes one.
func TestCardKeepsAMentionWithABlankName(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	f.json(testMessages+"/100", by(msg("100", 1, "", "a"), "  ", "o"))
	f.now = f.now.Add(2 * time.Minute)
	f.news(1, 2, "", "100")
	f.poll() // reads the message; it is told once the channel was quiet
	f.now = f.now.Add(2 * time.Minute)
	ev, ok := f.poll()
	if c := watch.Card(f.sub, ev); !ok || len(c.Items) != 1 || c.Items[0].Text != "?" {
		t.Errorf("told %v, card %+v", ok, c)
	}
}

func TestWatchMentionsTogether(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	if len(f.made) != 1 || !slices.Equal(f.gone, []string{"stale"}) {
		t.Fatalf("made %v, ended %v", f.made, f.gone)
	}
	f.json(testMessages+"/100", by(msg("100", 1, "", "a"), "bob", "O"))
	f.json(testMessages+"/100/replies/101", by(msg("101", 2, "100", "b"), "carol", "x", "o"))
	f.json(testMessages+"/200", by(msg("200", 2, "", "c"), "bob", "o"))
	f.json(testMessages+"/201", by(msg("201", 2, "", "own"), "o", "o"))
	f.json(testMessages+"/202", by(msg("202", 2, "", "nobody"), "bob"))
	f.now = f.now.Add(2 * time.Minute)
	f.poked = 0
	if code := f.news(1, 3, "", "100", "200"); code != http.StatusAccepted || f.poked != 1 {
		t.Fatalf("news answered %d, poked %d", code, f.poked)
	}
	if _, ok := f.poll(); ok {
		t.Fatal("told before the channel was quiet")
	}
	f.now = f.now.Add(50 * time.Second)
	f.news(3, 6, "", "101@100", "201", "202")
	if _, ok := f.poll(); ok {
		t.Fatal("told right after another mention")
	}
	f.now = f.now.Add(time.Minute)
	ev, ok := f.poll()
	if !ok || len(ev.Data) != 3 || !strings.Contains(ev.Summary, "3 times in 2 threads") {
		t.Fatalf("event %+v", ev)
	}
	if !strings.HasPrefix(ev.Data[0].Text, "thread 1: bob") || !strings.HasPrefix(ev.Data[1].Text, "thread 1: carol") || !strings.HasPrefix(ev.Data[2].Text, "thread 2: bob") {
		t.Errorf("not by thread: %+v", ev.Data)
	}
	if c := watch.Card(f.sub, ev); len(c.Items) != 3 || c.Result != "" || c.Items[1].Role != watch.RoleMention || c.Items[1].Text != "carol" ||
		c.Items[1].URL != ev.Data[1].URL || c.Items[1].At == "" || !strings.HasSuffix(ev.Data[1].Text, strings.NewReplacer("T", " ").Replace(c.Items[1].At[:16])+" UTC") {
		t.Errorf("card %+v", c)
	}
	if strings.Contains(fmt.Sprint(ev), "own") {
		t.Error("the notice carries text")
	}
	f.told(ev)
	// The same message again, edited, is not news.
	f.news(6, 7, "", "100")
	f.now = f.now.Add(2 * time.Minute)
	if ev, ok := f.poll(); ok {
		t.Fatalf("told twice: %+v", ev)
	}
}

func TestWatchWaitsNoLongerThanFiveMinutes(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	for i := range 6 {
		f.now = f.now.Add(50 * time.Second)
		id := fmt.Sprint(300 + i)
		f.json(testMessages+"/"+id, by(msg(id, 0, "", "a"), "bob", "o"))
		f.news(1+i, 2+i, "", id)
		if _, ok := f.poll(); ok {
			t.Fatalf("told after %d mentions", i+1)
		}
	}
	f.now = f.now.Add(50 * time.Second)
	if ev, ok := f.poll(); !ok || len(ev.Data) != 6 {
		t.Fatalf("after five minutes: %+v", ev)
	}
}

func TestWatchLeavesTheRestForTheNextNotice(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	var ids []string
	for i := range 14 {
		id := fmt.Sprint(400 + i)
		ids = append(ids, id)
		f.json(testMessages+"/"+id, by(msg(id, 0, "", "a"), "bob", "o"))
	}
	f.news(1, 15, "", ids...)
	f.poll()
	f.now = f.now.Add(time.Minute)
	seen := map[string]bool{}
	for range 3 {
		ev, ok := f.poll()
		if !ok {
			break
		}
		for _, d := range ev.Data {
			if seen[d.URL] {
				t.Errorf("%s was told twice", d.URL)
			}
			seen[d.URL] = true
		}
		f.told(ev)
	}
	if len(seen) != 14 {
		t.Errorf("%d of 14 mentions were told", len(seen))
	}
}

func TestWatchReadsThreadsAfterAGap(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	f.asked = nil
	f.poll()
	if len(f.asked) != 0 {
		t.Fatalf("read without news: %v", f.asked)
	}
	old := by(msg("50", -600, "", "old"), "bob", "o")
	old["replies"] = []any{by(msg("150", 1, "50", "new"), "bob", "o")}
	f.json(testMessages, map[string]any{"value": []any{old}})
	f.now = f.now.Add(2 * time.Minute)
	f.news(5, 6, "", "777")
	f.poll()
	f.now = f.now.Add(time.Minute)
	ev, ok := f.poll()
	if !ok || len(ev.Data) != 1 || !strings.Contains(ev.Data[0].URL, "/150?") {
		t.Fatalf("event %+v", ev)
	}
	if n := len(f.asked); n != 1 {
		t.Errorf("a gap took %d reads: %v", n, f.asked)
	}
	// A restart finds that nothing changed, and one that missed something finds that.
	for _, c := range []struct{ seq, reads int }{{6, 0}, {8, 1}} {
		f.answer["seq"], f.asked = c.seq, nil
		f.w = NewMentionWatch()
		f.w.Now = func() time.Time { return f.now }
		f.sync()
		f.asked = nil
		f.poll()
		if len(f.asked) != c.reads {
			t.Errorf("count %d: read %v", c.seq, f.asked)
		}
	}
}

func TestWatchSaysWhatCouldNotBeRead(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	f.json(testMessages+"/100", by(msg("100", 1, "", "a"), "bob", "o"))
	f.now = f.now.Add(2 * time.Minute)
	f.news(1, 3, "", "100", "999")
	f.poll()
	f.now = f.now.Add(time.Minute)
	if ev, ok := f.poll(); !ok || !strings.Contains(ev.Summary, "may be missing") {
		t.Fatalf("event %+v", ev)
	}
}

func TestWatchFailedReadIsNotLost(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	f.routes[testMessages+"/100"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
	f.now = f.now.Add(2 * time.Minute)
	f.news(1, 2, "", "100")
	if _, _, _, err := f.w.Poll(context.Background(), f.sub.Subject, f.cursor, nil); err == nil {
		t.Fatal("no error")
	}
	f.json(testMessages+"/100", by(msg("100", 1, "", "a"), "bob", "o"))
	f.poll()
	f.now = f.now.Add(time.Minute)
	if _, ok := f.poll(); !ok {
		t.Fatal("the mention was lost")
	}
}

func TestWatchLeaseOutlivesTheSubscription(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	if len(f.leases) != 2 || f.leases[0].Subscription != "" || f.leases[1].Subscription != "s1" {
		t.Fatalf("leases %+v", f.leases)
	}
	in := f.made[0]
	end, err := time.Parse(time.RFC3339, in.Expires)
	if err != nil || f.leases[0].ExpiresAt <= end.Unix() || end.Sub(f.now) > time.Hour {
		t.Errorf("subscription until %s, lease until %d", in.Expires, f.leases[0].ExpiresAt)
	}
	if in.Resource != "teams/"+testTeam+"/channels/"+testChannel+"/messages" || in.ClientState != "secret-1" || in.Lifecycle != in.Notification || in.ChangeType != "created,updated" {
		t.Errorf("subscription %+v", in)
	}
	f.asked = nil
	f.sync()
	if len(f.asked) != 0 {
		t.Fatalf("asked again: %v", f.asked)
	}
	f.now = f.now.Add(31 * time.Minute)
	f.sync()
	if !slices.Equal(f.asked, []string{"PATCH /v1.0/subscriptions/s1"}) || len(f.leases) != 3 {
		t.Errorf("renewal asked %v, leases %+v", f.asked, f.leases)
	}
	f.asked = nil
	f.news(1, 1, `,"renew":true`)
	f.sync()
	if !slices.Contains(f.asked, "PATCH /v1.0/subscriptions/s1") {
		t.Errorf("not renewed when asked: %v", f.asked)
	}
}

func TestWatchEndsItsSubscription(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	f.gone = nil
	f.w.Sync(context.Background(), nil)
	if !slices.Equal(f.gone, []string{"s1"}) || !slices.Contains(f.calls, "DELETE /internal/watch-teams/c1/subscription") {
		t.Errorf("ended %v, calls %v", f.gone, f.calls)
	}
	n := len(f.calls)
	f.w.Sync(context.Background(), nil)
	if len(f.calls) != n {
		t.Error("asked the Control Plane without a watch")
	}
}

func TestWatchGivesUpTheLeaseOnlyWhenRefused(t *testing.T) {
	for status, left := range map[int]bool{http.StatusForbidden: true, http.StatusConflict: true, http.StatusBadGateway: false} {
		f := newWatchFixture(t)
		f.status = status
		if _, err := f.w.Resolve(context.Background(), testTeam+"/"+testChannel, ""); err != nil {
			t.Fatal(err)
		}
		f.sub.Subject = mentionSubject(messageRef{Team: testTeam, Channel: testChannel})
		f.sync()
		if got := slices.Contains(f.calls, "DELETE /internal/watch-teams/c1/subscription"); got != left {
			t.Errorf("%d: gave up the lease: %v", status, got)
		}
		if _, _, _, err := f.w.Poll(context.Background(), f.sub.Subject, nil, nil); err == nil {
			t.Errorf("%d: the watch shows no error", status)
		}
		n := len(f.made)
		f.sync()
		if len(f.made) != n {
			t.Errorf("%d: tried again at once", status)
		}
	}
}

func TestWatchResolve(t *testing.T) {
	f := newWatchFixture(t)
	link := "https://teams.microsoft.com/l/channel/19%3A4a95f7d8db4c4e7fae857bcebe0623e6%40thread.tacv2/Questions?groupId=" + testTeam + "&tenantId=" + testDirectory
	res, err := f.w.Resolve(context.Background(), link, "")
	if err != nil || res.Name != "Support > Questions" || !watch.TokenOK(string(res.Subject)) {
		t.Fatalf("%+v %v", res, err)
	}
	if ref, ok := parseSubject(res.Subject); !ok || ref.Team != testTeam || ref.Channel != testChannel {
		t.Errorf("the subject names %+v", ref)
	}
	if WatchKindFor(link, nil) != WatchKind || WatchKindFor("x", []string{"teams.*"}) != WatchKind || WatchKindFor("o/r#1", []string{"pr.*"}) != "" {
		t.Error("WatchKindFor")
	}
	refused := func(ref, want string) {
		t.Helper()
		var r *watch.ErrRefused
		if _, err := f.w.Resolve(context.Background(), ref, ""); !errors.As(err, &r) || !strings.Contains(r.Reason, want) {
			t.Errorf("%s: %v", ref, err)
		}
	}
	refused("support", "ref must be")
	refused(strings.Replace(link, testDirectory, testTeam, 1), "another Microsoft organization")
	f.refuse = "no_public_url"
	refused(link, "no public https address")
}

func TestChannelNewsRefusesOtherIDs(t *testing.T) {
	f := newWatchFixture(t)
	if code := f.news(0, 1, "", "../x"); code != http.StatusBadRequest {
		t.Errorf("answered %d", code)
	}
}

func TestWatchDoesNotLeaveWhileASubscriptionMayBeThere(t *testing.T) {
	f := newWatchFixture(t)
	subs := f.routes["/v1.0/subscriptions"]
	f.routes["/v1.0/subscriptions"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		subs(w, r)
	}
	f.sub.Subject = mentionSubject(messageRef{Team: testTeam, Channel: testChannel})
	f.sync()
	if len(f.made) != 0 || len(f.leases) != 0 || slices.Contains(f.calls, "DELETE /internal/watch-teams/c1/subscription") {
		t.Errorf("made %v, leases %v, calls %v", f.made, f.leases, f.calls)
	}
}

func TestWatchRenewalThatFails(t *testing.T) {
	for _, c := range []struct {
		patch, end   int
		left, leases int
	}{{http.StatusNotFound, 0, 0, 3}, {http.StatusForbidden, http.StatusNoContent, 1, 1}, {http.StatusForbidden, http.StatusForbidden, 0, 1}, {http.StatusBadGateway, 0, 0, 2}} {
		f := newWatchFixture(t)
		f.start()
		f.routes["/v1.0/subscriptions/s1"] = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(map[string]int{http.MethodPatch: c.patch, http.MethodDelete: c.end}[r.Method])
		}
		f.now = f.now.Add(40 * time.Minute)
		f.leases, f.calls = nil, nil
		f.sync()
		f.now = f.now.Add(2 * time.Minute)
		f.sync()
		left := 0
		for _, call := range f.calls {
			if strings.HasPrefix(call, "DELETE") {
				left++
			}
		}
		if left != c.left || len(f.leases) != c.leases {
			t.Errorf("%+v: left %d times, leases %+v", c, left, f.leases)
		}
	}
}

func TestWatchTakesAMentionAddedByAnEdit(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	old := by(msg("50", -600, "", "a"), "bob", "o")
	f.json(testMessages+"/50", old)
	f.now = f.now.Add(2 * time.Minute)
	f.news(1, 2, "", "50") // a reaction
	f.poll()
	f.now = f.now.Add(time.Minute)
	if _, ok := f.poll(); ok {
		t.Fatal("an old mention was told")
	}
	old["lastEditedDateTime"] = f.now.Format(time.RFC3339)
	f.news(2, 3, "", "50")
	f.poll()
	f.now = f.now.Add(time.Minute)
	if ev, ok := f.poll(); !ok || len(ev.Data) != 1 {
		t.Fatalf("event %+v", ev)
	}
}

func TestWatchTellsOfAGapWithoutAMention(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	f.now = f.now.Add(2 * time.Minute)
	f.news(1, 2, "", "999")
	f.poll()
	f.now = f.now.Add(time.Minute)
	ev, ok := f.poll()
	if !ok || len(ev.Data) != 0 || !strings.HasPrefix(ev.Summary, "Some messages could not be read") {
		t.Fatalf("event %+v", ev)
	}
	f.told(ev)
	if _, ok := f.poll(); ok {
		t.Fatal("told twice")
	}
}

func TestWatchSaysThatMentionsWereDropped(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cur := mentionCursor{Start: now}
	take := func(i int) {
		var m graphMessage
		b, _ := json.Marshal(by(msg(fmt.Sprint(1000+i), 1, "", "a"), "bob", "o"))
		_ = json.Unmarshal(b, &m)
		cur.take(m, "o", now)
	}
	for i := range keptMentions + 1 {
		take(i)
	}
	take(0)
	if cur.N != keptMentions+1 {
		t.Fatalf("a dropped mention was taken again: %d", cur.N)
	}
	cur.Out = cur.N
	raw, _ := json.Marshal(cur)
	for told, want := range map[string]bool{"": true, "1": false} {
		ev, ok := NewMentionWatch().Narrow(watch.Event{}, raw, watch.Subscription{Created: now}, told)
		if !ok || strings.Contains(ev.Summary, "may be missing") != want {
			t.Errorf("told %q: %+v", told, ev.Summary)
		}
	}
}

func TestWatchTellsNoMentionAgainHoweverMany(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cur := mentionCursor{Start: now}
	take := func(i int, edited string) {
		at := now.Add(time.Duration(i) * time.Second)
		m := by(msg(fmt.Sprint(at.UnixMilli()), 0, "", "a"), "bob", "o")
		m["createdDateTime"], m["lastEditedDateTime"] = at.Format(time.RFC3339), edited
		var g graphMessage
		b, _ := json.Marshal(m)
		_ = json.Unmarshal(b, &g)
		cur.take(g, "o", now.Add(time.Hour))
	}
	n := keptMentions + keptIDs + 5
	for i := range n {
		take(i, "")
	}
	for i := range n {
		take(i, now.Add(time.Hour).Format(time.RFC3339))
	}
	if cur.N != n {
		t.Errorf("%d mentions of %d messages", cur.N, n)
	}
}

// The sign-in can end while a channel is watched. The member is told once, the watch shows why, and
// what was reported meanwhile is read after the next sign-in.
func TestWatchSaysThatTheSignInEnded(t *testing.T) {
	f := newWatchFixture(t)
	f.start()
	var told []string
	ids := map[string]bool{}
	old := putNotice
	putNotice = func(key string, ev notice.Event) error {
		told = append(told, key+" "+ev.Kind+" "+ev.TargetType)
		ids[ev.ID] = true
		return nil
	}
	t.Cleanup(func() { putNotice = old })
	expire := func() {
		update(t, func(s *secrets.Data) { s.Teams.ExpiresAt = 1 })
		f.now = f.now.Add(signInEvery)
		f.poked = 0
		f.sync()
	}
	f.bridge.status, f.bridge.code = http.StatusBadGateway, "microsoft_error"
	expire()
	if f.poll(); len(told) != 0 {
		t.Fatalf("told of a failure that passes: %v", told)
	}
	f.bridge.status, f.bridge.code = http.StatusBadRequest, "invalid_grant"
	expire()
	f.now = f.now.Add(signInEvery)
	f.sync()
	if want := []string{"teams-signin-ended:s teams-signin-ended workspace"}; !slices.Equal(told, want) || f.poked != 1 {
		t.Fatalf("told %v, poked %d", told, f.poked)
	}
	// An Agent that stopped before the notification was marked files the same one.
	f.w.told = ""
	f.now = f.now.Add(signInEvery)
	f.sync()
	if len(told) != 2 || len(ids) != 1 {
		t.Fatalf("filed %d times with %d ids", len(told), len(ids))
	}
	f.json(testMessages+"/100", by(msg("100", 1, "", "a"), "bob", "o"))
	f.news(1, 2, "", "100")
	_, _, _, err := f.w.Poll(context.Background(), f.sub.Subject, f.cursor, nil)
	var again *watch.ErrRateLimited
	if err == nil || !strings.HasPrefix(err.Error(), "the Microsoft Teams sign-in has ended") {
		t.Fatalf("the watch shows %v", err)
	}
	if !errors.As(err, &again) || !again.Until.Equal(f.now.Add(time.Minute)) {
		t.Fatalf("the engine would back off: %v", err)
	}
	f.bridge.status = 0
	update(t, func(s *secrets.Data) {
		s.Teams = &secrets.TeamsGrant{SignInID: "s2", ClientID: "c", DirectoryID: testDirectory, ObjectID: "o",
			AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	})
	f.now = f.now.Add(signInEvery)
	f.poked = 0
	f.sync()
	f.poll()
	f.now = f.now.Add(2 * time.Minute)
	if ev, ok := f.poll(); !ok || len(ev.Data) != 1 || f.poked == 0 || len(told) != 2 {
		t.Fatalf("after signing in: %+v, poked %d, told %v", ev, f.poked, told)
	}
}
