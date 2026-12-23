package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/watchingress"
)

const (
	wtTeam    = "11111111-2222-3333-4444-555555555555"
	wtChannel = "19:abc_DEF-1@thread.tacv2"
)

type wtFixture struct {
	*wiFixture
	news map[string][]watchingress.TeamsNews // by workspace id
}

func newWTFixture(t *testing.T) *wtFixture {
	f := &wtFixture{wiFixture: newWIFixture(t, ""), news: map[string][]watchingress.TeamsNews{}}
	f.wi.TellTeams = func(_ context.Context, ws store.Workspace, n watchingress.TeamsNews) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.news[ws.ID] = append(f.news[ws.ID], n)
		return nil
	}
	return f
}

// app gives the tenant of mv a Teams app.
func (f *wtFixture) app(mv store.MembershipView) {
	f.t.Helper()
	if err := f.st.PutTenantGitOAuth(context.Background(), store.TenantGitOAuth{ID: store.NewID(), TenantID: mv.TenantID, Provider: gitOAuthTeams,
		ClientID: "app", DirectoryID: "99999999-2222-3333-4444-555555555555"}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *wtFixture) call(mv store.MembershipView, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+f.token(mv))
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

type wtChannelAnswer struct {
	ID, URL, Subscription string
	Seq                   int64
	Maker, Live           bool
	ClientState           string `json:"client_state"`
}

func (f *wtFixture) watch(mv store.MembershipView) wtChannelAnswer {
	f.t.Helper()
	w := f.call(mv, http.MethodPut, "/internal/watch-teams", `{"channels":[{"team":"`+wtTeam+`","channel":"`+wtChannel+`"}]}`)
	var out struct{ Channels []wtChannelAnswer }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Channels) != 1 {
		f.t.Fatalf("watch: %d %s", w.Code, w.Body)
	}
	return out.Channels[0]
}

func (f *wtFixture) deliver(id, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/webhooks/teams/"+id, strings.NewReader(body)))
	return w
}

func (f *wtFixture) told(ws string, n int) []watchingress.TeamsNews {
	f.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		got := append([]watchingress.TeamsNews(nil), f.news[ws]...)
		f.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func wtChange(secret, message string) string {
	return fmt.Sprintf(`{"subscriptionId":"s1","clientState":%q,"changeType":"created","resource":"teams('%s')/channels('%s')/%s"}`,
		secret, wtTeam, wtChannel, message)
}

func TestTeamsIngressSharesOneSubscription(t *testing.T) {
	f := newWTFixture(t)
	ann, bob := f.member("acme", "ann@x", "running"), f.member("acme", "bob@x", "running")
	cat, other := f.member("acme", "cat@x", "stopped"), f.member("globex", "dan@x", "running")
	f.app(ann)
	f.app(other)
	a, b := f.watch(ann), f.watch(bob)
	f.watch(cat)
	if !a.Maker || a.URL != "https://af.example/webhooks/teams/"+a.ID || a.ClientState == "" {
		t.Fatalf("the first watcher is not told how to subscribe: %+v", a)
	}
	if b.ID != a.ID || b.Maker || b.ClientState != "" || b.URL != "" {
		t.Fatalf("the second watcher: %+v", b)
	}
	if d := f.watch(other); d.ID == a.ID || d.ClientState == a.ClientState {
		t.Fatal("two tenants share a subscription")
	}

	// Microsoft's check of the address, for a known channel only.
	token := `Validation: <b>x</b> +&=`
	r := httptest.NewRequest(http.MethodPost, "/webhooks/teams/"+a.ID+"?validationToken="+url.QueryEscape(token), nil)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != token || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("validation: %d %v %q", w.Code, w.Header(), w.Body)
	}
	if w := f.deliver("nope?validationToken=x", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("an unknown channel answered %d", w.Code)
	}

	path := "/internal/watch-teams/" + a.ID + "/subscription"
	exp := f.now.Add(time.Hour).Unix()
	hold := func(who store.MembershipView, exp int64) int {
		return f.call(who, http.MethodPut, path, fmt.Sprintf(`{"subscription":"s1","expires_at":%d}`, exp)).Code
	}
	for name, c := range map[string][2]int{
		"another member": {hold(bob, exp), http.StatusConflict}, "too long": {hold(ann, exp+3600), http.StatusBadRequest},
		"in the past": {hold(ann, 1), http.StatusBadRequest}, "the maker": {hold(ann, exp), http.StatusOK},
	} {
		if c[0] != c[1] {
			t.Errorf("record by %s = %d, want %d", name, c[0], c[1])
		}
	}

	body := `{"value":[` + strings.Join([]string{
		wtChange(a.ClientState, "messages('100')/replies('101')"),
		wtChange(a.ClientState, "messages('100')/replies('101')"),
		wtChange(a.ClientState, "messages('200')"),
		wtChange("forged", "messages('300')"),
	}, ",") + `]}`
	if w := f.deliver(a.ID, body); w.Code != http.StatusAccepted {
		t.Fatalf("delivery: %d %s", w.Code, w.Body)
	}
	// The new subscription counts as one.
	want := watchingress.TeamsNews{Channel: a.ID, From: 1, To: 4, Messages: []watchingress.TeamsMessage{{ID: "101", Root: "100"}, {ID: "200"}}}
	for _, who := range []string{"ann@x", "bob@x"} {
		if got := f.told(f.ws[who].ID, 1); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Errorf("%s was told %+v, want %+v", who, got, want)
		}
	}
	// What cannot be read as a message of this channel is counted and marked, never passed on.
	f.deliver(a.ID, `{"value":[`+strings.Replace(wtChange(a.ClientState, "messages('400')"), "19:abc", "19:zzz", 1)+`]}`)
	if got := f.told(f.ws["ann@x"].ID, 2); len(got) != 2 || !got[1].Incomplete || len(got[1].Messages) != 0 || got[1].From != 4 || got[1].To != 5 {
		t.Errorf("another channel's message: %+v", got)
	}
	if w := f.deliver(a.ID, `{"value":[`+wtChange("forged", "messages('1')")+`]}`); w.Code != http.StatusUnauthorized {
		t.Errorf("a forged delivery answered %d", w.Code)
	}
	time.Sleep(60 * time.Millisecond)
	for _, who := range []string{"cat@x", "dan@x"} {
		if got := f.told(f.ws[who].ID, 0); len(got) != 0 {
			t.Errorf("%s was told: %+v", who, got)
		}
	}
	if c := f.watch(bob); c.Seq != 5 || !c.Live {
		t.Errorf("the count is %d, want 5; live %v", c.Seq, c.Live)
	}
}

func TestTeamsIngressChangeOfHands(t *testing.T) {
	f := newWTFixture(t)
	ann, bob := f.member("acme", "ann@x", "running"), f.member("acme", "bob@x", "running")
	f.app(ann)
	a := f.watch(ann)
	f.watch(bob)
	path := "/internal/watch-teams/" + a.ID + "/subscription"
	f.call(ann, http.MethodPut, path, fmt.Sprintf(`{"subscription":"s1","expires_at":%d}`, f.now.Add(time.Hour).Unix()))
	life := func(event string) {
		t.Helper()
		if w := f.deliver(a.ID, fmt.Sprintf(`{"value":[{"subscriptionId":"s1","clientState":%q,"lifecycleEvent":%q}]}`, a.ClientState, event)); w.Code != http.StatusAccepted {
			t.Fatalf("%s: %d", event, w.Code)
		}
	}
	life("reauthorizationRequired")
	if got := f.told(f.ws["ann@x"].ID, 1); len(got) != 1 || !got[0].Renew || got[0].Incomplete || got[0].From != got[0].To {
		t.Fatalf("reauthorize: %+v", got)
	}
	if c := f.watch(bob); c.Maker {
		t.Fatal("a request to reauthorize ended the lease")
	}
	life("subscriptionRemoved")
	if got := f.told(f.ws["bob@x"].ID, 2); len(got) != 2 || !got[1].Renew || !got[1].Incomplete || got[1].To != 2 {
		t.Fatalf("removed: %+v", got)
	}
	if w := f.deliver(a.ID, `{"value":[`+wtChange(a.ClientState, "messages('1')")+`]}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("the secret of a removed subscription answered %d", w.Code)
	}
	if c := f.watch(bob); !c.Maker || c.Subscription != "" {
		t.Fatalf("nobody took over a removed subscription: %+v", c)
	}
	// Bob cannot make it, so it goes to ann, and bob is passed over.
	if w := f.call(bob, http.MethodDelete, path, ""); w.Code != http.StatusOK {
		t.Fatalf("leave: %d", w.Code)
	}
	if f.watch(bob).Maker {
		t.Fatal("a maker who gave up was asked again")
	}
	n := f.watch(ann)
	if !n.Maker {
		t.Fatal("the subscription did not go to the other member")
	}
	// What an earlier maker was given is worth nothing now.
	for secret, want := range map[string]int{a.ClientState: http.StatusUnauthorized, n.ClientState: http.StatusAccepted} {
		if w := f.deliver(a.ID, `{"value":[`+wtChange(secret, "messages('1')")+`]}`); w.Code != want {
			t.Errorf("secret of the maker (now: %v) answered %d", secret == n.ClientState, w.Code)
		}
	}
}

func TestTeamsIngressNeedsAnAddressAndAnApp(t *testing.T) {
	f := newWTFixture(t)
	ann := f.member("acme", "ann@x", "running")
	put := func(channel string) *httptest.ResponseRecorder {
		return f.call(ann, http.MethodPut, "/internal/watch-teams", `{"channels":[{"team":"`+wtTeam+`","channel":"`+channel+`"}]}`)
	}
	if w := put(wtChannel); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "teams_not_configured") {
		t.Errorf("without an app: %d %s", w.Code, w.Body)
	}
	f.app(ann)
	if w := put("48:notes"); w.Code != http.StatusBadRequest {
		t.Errorf("a chat was taken for a channel: %d", w.Code)
	}
	for _, base := range []string{"", "http://af.example"} {
		f.mgr.publicBaseURL = base
		if w := put(wtChannel); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no_public_url") {
			t.Errorf("address %q: %d %s", base, w.Code, w.Body)
		}
		if w := f.call(ann, http.MethodPut, "/internal/watch-teams", `{"channels":[]}`); w.Code != http.StatusOK {
			t.Errorf("withdrawing without an address: %d", w.Code)
		}
	}
}
