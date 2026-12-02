package main

// ADR 0148 decision 2: the history route, the nickname routes and the label relay are the
// member's own, with the board on, and never cached.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

type histEnv struct {
	*ingestEnv
	api limitHistoryAPI
}

func newHistEnv(t *testing.T, st *store.SQL) *histEnv {
	e := newIngestEnv(t, st)
	return &histEnv{ingestEnv: e, api: limitHistoryAPI{memberAuth: memberAuth{&manager{store: st}}, store: st, now: func() time.Time { return limitNow }}}
}

func (e *histEnv) get(path string, mv store.MembershipView) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.api.history(w, httptest.NewRequest("GET", path, nil), store.Identity{}, mv)
	return w
}

func (e *histEnv) answer(t *testing.T, kind string) limitHistoryAnswer {
	t.Helper()
	w := e.get("/api/limit-history?kind="+kind+"&from=2026-10-01T00:00:00Z&to=2026-10-13T00:00:00Z", e.mv)
	if w.Code != 200 {
		t.Fatalf("history = %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
	}
	var a limitHistoryAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *histEnv) putLabel(body string, mv store.MembershipView) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.api.putLabel(w, httptest.NewRequest("PUT", "/api/limit-history/labels", strings.NewReader(body)), store.Identity{}, mv)
	return w
}

func (e *histEnv) deleteLabel(q string, mv store.MembershipView) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.api.deleteLabel(w, httptest.NewRequest("DELETE", "/api/limit-history/labels?"+q, nil), store.Identity{}, mv)
	return w
}

func TestLimitSeriesKeyIsTheDocumentedHash(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("af-limit-series:claude:" + ep("a")))
	if got, want := store.LimitSeriesKey("claude", ep("a")), hex.EncodeToString(sum[:])[:12]; got != want || len(got) != 12 {
		t.Fatalf("key = %q, want %q", got, want)
	}
	if store.LimitSeriesKey("claude", ep("a")) == store.LimitSeriesKey("codex", ep("a")) {
		t.Fatal("the kind is part of the key")
	}
}

func TestLimitHistoryAnswerHasOneLinePerAccountAndMarksTheCurrentOne(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		e.must(`{"source":"claude","limits":` + envelope("claude", "a", ingGenA, unitJSON("5h", 40, reset, 300, "2026-10-12T11:10:00Z", "")) + `}`)
		e.must(`{"source":"claude","limits":` + envelope("claude", "b", ingGenB, unitJSON("5h", 7, reset, 300, "2026-10-12T11:55:00Z", "")) + `}`)
		a := e.answer(t, "claude")
		if len(a.Accounts) != 2 || a.Accounts[0].Key != store.LimitSeriesKey("claude", ep("a")) || a.Accounts[0].Current ||
			a.Accounts[1].Key != store.LimitSeriesKey("claude", ep("b")) || !a.Accounts[1].Current || a.Accounts[1].Ordinal != 2 {
			t.Fatalf("accounts = %+v, want a then b, b current", a.Accounts)
		}
		if len(a.Units) != 1 || a.Units[0].Unit != "5h" || len(a.Units[0].Series) != 2 {
			t.Fatalf("units = %+v, want 5h with two series", a.Units)
		}
		raw, _ := json.Marshal(a)
		if strings.Contains(string(raw), ep("a")) || strings.Contains(string(raw), ep("b")) {
			t.Fatal("a login epoch reached the browser")
		}
		// An epoch-only switch back to a new account: it is current without runs, a never is.
		e.must(`{"source":"claude","limits":` + envelope("claude", "c", "2026-10-12T11:59:00.000000000Z") + `}`)
		a = e.answer(t, "claude")
		var cur []string
		for _, acc := range a.Accounts {
			if acc.Current {
				cur = append(cur, acc.Key)
			}
		}
		if len(cur) != 1 || cur[0] != store.LimitSeriesKey("claude", ep("c")) {
			t.Fatalf("current = %v, want only c", cur)
		}
	})
}

func TestLimitHistoryRefusesWhenTheBoardIsOffAndForAnotherKind(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		if w := e.get("/api/limit-history?kind=copilot", e.mv); w.Code != 400 {
			t.Fatalf("copilot = %d, want 400", w.Code)
		}
		if w := e.get("/api/limit-history?kind=claude&from=nope", e.mv); w.Code != 400 {
			t.Fatalf("bad from = %d, want 400", w.Code)
		}
		if err := st.SetLimitBoardEnabled(context.Background(), e.mv.TenantID, false, "2026-10-12T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
		w := e.get("/api/limit-history?kind=claude", e.mv)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "limit_board_off") {
			t.Fatalf("board off = %d %s (%q)", w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
		}
	})
}

// The route takes no membership: another member of the tenant reads their own history, which
// holds none of the first member's runs.
func TestLimitHistoryIsTheCallersOwn(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		e.must(`{"source":"claude","limits":` + envelope("claude", "a", ingGenA, unitJSON("5h", 40, reset, 300, "2026-10-12T11:10:00Z", "")) + `}`)
		bob := e.f.addMember(t, "bob")
		w := e.get("/api/limit-history?kind=claude&from=2026-10-01T00:00:00Z&to=2026-10-13T00:00:00Z", bob)
		var a limitHistoryAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		if w.Code != 200 || len(a.Accounts) != 0 || len(a.Units) != 0 {
			t.Fatalf("bob = %d %+v, want his own empty history", w.Code, a)
		}
	})
}

func TestLimitNicknamesAreOwnerOnlyWhileTheBoardIsOn(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		reset := "2026-10-12T14:00:00Z"
		e.must(`{"source":"claude","limits":` + envelope("claude", "a", ingGenA, unitJSON("5h", 40, reset, 300, "2026-10-12T11:10:00Z", "")) + `}`)
		key := store.LimitSeriesKey("claude", ep("a"))
		body := `{"kind":"claude","seriesKey":"` + key + `","nickname":"  work  "}`
		if w := e.putLabel(body, e.mv); w.Code != 204 {
			t.Fatalf("put = %d %s", w.Code, w.Body.String())
		}
		if got := e.answer(t, "claude").Accounts[0].Nickname; got != "work" {
			t.Fatalf("nickname = %q, want trimmed", got)
		}
		// Another member's nickname for the same key is their own.
		bob := e.f.addMember(t, "bob")
		if w := e.putLabel(`{"kind":"claude","seriesKey":"`+key+`","nickname":"bobs"}`, bob); w.Code != 204 {
			t.Fatalf("bob put = %d", w.Code)
		}
		if got := e.answer(t, "claude").Accounts[0].Nickname; got != "work" {
			t.Fatalf("alice's nickname became %q", got)
		}
		for name, bad := range map[string]string{
			"empty":    `{"kind":"claude","seriesKey":"` + key + `","nickname":"  "}`,
			"too long": `{"kind":"claude","seriesKey":"` + key + `","nickname":"` + strings.Repeat("x", 41) + `"}`,
			"control":  `{"kind":"claude","seriesKey":"` + key + `","nickname":"a\nb"}`,
			"bad key":  `{"kind":"claude","seriesKey":"nothex","nickname":"x"}`,
			"bad kind": `{"kind":"copilot","seriesKey":"` + key + `","nickname":"x"}`,
			"not json": `nope`,
		} {
			if w := e.putLabel(bad, e.mv); w.Code != 400 {
				t.Errorf("%s: %d, want 400", name, w.Code)
			}
		}
		if w := e.deleteLabel("kind=claude&seriesKey="+key, e.mv); w.Code != 204 {
			t.Fatalf("delete = %d", w.Code)
		}
		if got := e.answer(t, "claude").Accounts[0].Nickname; got != "" {
			t.Fatalf("nickname after delete = %q", got)
		}
		if err := st.SetLimitBoardEnabled(context.Background(), e.mv.TenantID, false, "2026-10-12T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if w := e.putLabel(body, e.mv); w.Code != 403 {
			t.Fatalf("put with the board off = %d, want 403", w.Code)
		}
		if w := e.deleteLabel("kind=claude&seriesKey="+key, e.mv); w.Code != 403 {
			t.Fatalf("delete with the board off = %d, want 403", w.Code)
		}
		if m, _ := st.ListLimitSeriesLabels(context.Background(), e.mv.MembershipID, "claude"); len(m) != 0 {
			t.Fatalf("a label was written with the board off: %v", m)
		}
	})
}

func TestLimitNicknamesAreCapped(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		for i := 0; i < limitNicknamesPerKind; i++ {
			key := store.LimitSeriesKey("claude", fmt.Sprintf("%016x", i))
			if w := e.putLabel(`{"kind":"claude","seriesKey":"`+key+`","nickname":"n"}`, e.mv); w.Code != 204 {
				t.Fatalf("put %d = %d", i, w.Code)
			}
		}
		extra := store.LimitSeriesKey("claude", "ffffffffffffffff")
		if w := e.putLabel(`{"kind":"claude","seriesKey":"`+extra+`","nickname":"n"}`, e.mv); w.Code != 409 {
			t.Fatalf("over the cap = %d, want 409", w.Code)
		}
		// An existing key can still be renamed.
		existing := store.LimitSeriesKey("claude", fmt.Sprintf("%016x", 0))
		if w := e.putLabel(`{"kind":"claude","seriesKey":"`+existing+`","nickname":"renamed"}`, e.mv); w.Code != 204 {
			t.Fatalf("rename at the cap = %d", w.Code)
		}
	})
}

func TestRekeyAccountLabelsDropsTheEpochAndUncharteredKinds(t *testing.T) {
	t.Parallel()
	out := rekeyAccountLabels(limitAccountLabels{Labels: map[string]map[string]string{
		"claude":  {ep("a"): "k1***@example.com", ep("b"): ""},
		"copilot": {ep("a"): "x***@example.com"},
		"codex":   {ep("c"): strings.Repeat("y", 101)},
	}})
	if len(out.Labels) != 2 || len(out.Labels["claude"]) != 1 || out.Labels["claude"][store.LimitSeriesKey("claude", ep("a"))] != "k1***@example.com" {
		t.Fatalf("out = %+v", out)
	}
	if len(out.Labels["codex"]) != 0 || out.Labels["copilot"] != nil {
		t.Fatalf("out = %+v", out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), ep("a")) {
		t.Fatal("an epoch reached the answer")
	}
}

func (e *histEnv) relayRes(endpoint, state string) *resolved {
	return &resolved{
		rt:    stubRuntime{endpoint: endpoint, token: "tok", state: state},
		ws:    store.Workspace{ID: "ws1", MembershipID: e.mv.MembershipID},
		ident: store.Identity{ID: "user1"},
		mv:    e.mv,
	}
}

func TestAccountLabelsRelaySignsAsTheMemberAndRekeysTheAnswer(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		var path, query, mark, auth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path, query, mark, auth = r.URL.Path, r.URL.RawQuery, r.Header.Get(memberOriginHeader), r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"labels":{"claude":{"` + ep("a") + `":"k1***@example.com"}}}`))
		}))
		defer srv.Close()
		w := httptest.NewRecorder()
		e.api.accountLabels(w, httptest.NewRequest("GET", "/api/usage/account-labels", nil), e.relayRes(srv.URL, "running"))
		if w.Code != 200 {
			t.Fatalf("got %d %s (%q)", w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
		}
		if path != "/usage/account-labels" || query != "" || auth != "Bearer tok" {
			t.Errorf("agent saw %s?%s with %q", path, query, auth)
		}
		pub := memberOriginKey(e.api.mgr.tokenSignMaster(), memberOriginKeyVersion()).Public().(ed25519.PublicKey)
		c := decodeMark(t, pub, mark)
		sum := sha256.Sum256(nil)
		if c.Method != "GET" || c.Path != "/usage/account-labels" || c.BodySHA256 != hex.EncodeToString(sum[:]) || c.Membership != e.mv.MembershipID {
			t.Errorf("claims = %+v", c)
		}
		var got limitAccountLabels
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if got.Member != limitMemberKey(e.mv.MembershipID) || got.Member == "" {
			t.Errorf("member = %q, want the caller's fingerprint", got.Member)
		}
		if got.Labels["claude"][store.LimitSeriesKey("claude", ep("a"))] != "k1***@example.com" || strings.Contains(w.Body.String(), ep("a")) {
			t.Fatalf("answer = %s", w.Body.String())
		}
	})
}

func TestAccountLabelsRelayRefusals(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		var reached int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++; _, _ = w.Write([]byte(`{"labels":{}}`)) }))
		defer srv.Close()
		run := func(res *resolved) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			e.api.accountLabels(w, httptest.NewRequest("GET", "/api/usage/account-labels", nil), res)
			return w
		}
		other := e.relayRes(srv.URL, "running")
		other.ws.MembershipID = "someone-else"
		if w := run(other); w.Code != 403 || reached != 0 {
			t.Fatalf("another member's workspace = %d (reached %d)", w.Code, reached)
		}
		if w := run(e.relayRes(srv.URL, "stopped")); w.Code != 409 || reached != 0 {
			t.Fatalf("a stopped workspace = %d (reached %d)", w.Code, reached)
		}
		if err := st.SetLimitBoardEnabled(context.Background(), e.mv.TenantID, false, "2026-10-12T12:00:00Z"); err != nil {
			t.Fatal(err)
		}
		if w := run(e.relayRes(srv.URL, "running")); w.Code != 403 || reached != 0 {
			t.Fatalf("board off = %d (reached %d)", w.Code, reached)
		}
	})
}

// An Agent error text could name an account: it is not passed on.
func TestAccountLabelsRelayDoesNotPassAnAgentErrorBody(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`boom for k1***@example.com`))
		}))
		defer srv.Close()
		w := httptest.NewRecorder()
		e.api.accountLabels(w, httptest.NewRequest("GET", "/api/usage/account-labels", nil), e.relayRes(srv.URL, "running"))
		if w.Code != 502 || strings.Contains(w.Body.String(), "example.com") {
			t.Fatalf("got %d %s", w.Code, w.Body.String())
		}
	})
}

// addMember adds a second member of the fixture's tenant and returns its membership view.
func (f *limitFixture) addMember(t *testing.T, key string) store.MembershipView {
	t.Helper()
	ctx := context.Background()
	id, _ := f.st.UpsertIdentity(ctx, key+"@example.com", key, "")
	m, _ := f.st.EnsureMembership(ctx, id.ID, f.tenant.ID, "member")
	mv := store.MembershipView{MembershipID: m.ID, TenantID: f.tenant.ID, TenantSlug: f.tenant.Slug, TenantName: f.tenant.Name}
	f.members[key], f.idents[key] = mv, id
	return mv
}

// The store's from-rounds-up rule must see a fractional bound: a run that ended in the second
// before it is outside the span.
func TestLimitHistoryKeepsASubSecondFromBound(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		e.must(`{"source":"claude","limits":` + envelope("claude", "a", ingGenA, unitJSON("5h", 40, "2026-10-12T14:00:00Z", 300, "2026-10-12T11:10:00Z", "")) + `}`)
		count := func(from string) int {
			w := e.get("/api/limit-history?kind=claude&to=2026-10-12T12:00:00Z&from="+from, e.mv)
			var a limitHistoryAnswer
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
				t.Fatalf("history = %d %s", w.Code, w.Body.String())
			}
			n := 0
			for _, u := range a.Units {
				for _, s := range u.Series {
					n += len(s.Runs)
				}
			}
			return n
		}
		if n := count("2026-10-12T11:10:00Z"); n != 1 {
			t.Fatalf("a run ending exactly at from: %d runs, want 1", n)
		}
		if n := count("2026-10-12T11:10:00.5Z"); n != 0 {
			t.Fatalf("a run ending 0.5 s before from: %d runs, want 0", n)
		}
	})
}

// A real mux with the real authentication wrapper: the refusals that come before a handler runs
// (no identity, a member of no such tenant) are no-store too. A removed member who is
// provisioned afresh is another matter; the stale-read cases are the handler tests.
func TestLimitHistoryRefusalsAreNoStoreOnTheRealMux(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		mgr := &manager{store: st, authMode: "proxy", emailHeader: "X-Email"}
		bob := e.f.addMember(t, sanitizeUser("bob@example.com"))
		mux := http.NewServeMux()
		registerLimitHistoryRoutes(mux, config{mgr: mgr})
		do := func(method, path, email, tenant, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			if email != "" {
				r.Header.Set("X-Email", email)
			}
			if tenant != "" {
				r.Header.Set("X-AF-Tenant", tenant)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		for _, c := range []struct{ method, path, email, tenant string }{
			{"GET", "/api/limit-history?kind=claude", "", ""},
			{"PUT", "/api/limit-history/labels", "", ""},
			{"DELETE", "/api/limit-history/labels?kind=claude&seriesKey=" + store.LimitSeriesKey("claude", "x"), "", ""},
			{"GET", "/api/usage/account-labels", "", ""},
			{"GET", "/api/limit-history?kind=claude", "bob@example.com", "no-such-tenant"},
			{"PUT", "/api/limit-history/labels", "bob@example.com", "no-such-tenant"},
		} {
			w := do(c.method, c.path, c.email, c.tenant, `{}`)
			if w.Code != 401 && w.Code != 403 && w.Code != 404 {
				t.Errorf("%s %s (%q, %q) = %d %s, want a refusal", c.method, c.path, c.email, c.tenant, w.Code, w.Body.String())
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s %s refusal %d: Cache-Control = %q, want no-store", c.method, c.path, w.Code, got)
			}
		}
		if w := do("GET", "/api/limit-history?kind=claude", "bob@example.com", bob.TenantSlug, ""); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("an active member = %d (%q), want 200 no-store", w.Code, w.Header().Get("Cache-Control"))
		}
	})
}

// The relay waits for the Agent. A board switched off, or a member removed, in that time wins:
// the masked names that came back are not sent.
func TestAccountLabelsRelayRechecksAfterTheAgentAnswers(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"board off", "member removed"} {
		t.Run(change, func(t *testing.T) {
			notifyDialects(t, func(t *testing.T, st *store.SQL) {
				e := newHistEnv(t, st)
				ctx := context.Background()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var err error
					if change == "board off" {
						err = st.SetLimitBoardEnabled(ctx, e.mv.TenantID, false, "2026-10-12T12:00:00Z")
					} else {
						err = st.SetMembershipStatus(ctx, e.mv.MembershipID, "inactive")
					}
					if err != nil {
						t.Error(err)
					}
					_, _ = w.Write([]byte(`{"labels":{"claude":{"` + ep("a") + `":"k1***@example.com"}}}`))
				}))
				defer srv.Close()
				w := httptest.NewRecorder()
				e.api.accountLabels(w, httptest.NewRequest("GET", "/api/usage/account-labels", nil), e.relayRes(srv.URL, "running"))
				if w.Code != 403 || strings.Contains(w.Body.String(), "example.com") {
					t.Fatalf("after %s: %d %s", change, w.Code, w.Body.String())
				}
			})
		})
	}
}

// A member removed after the history was read but before it is sent gets nothing of it.
func TestLimitHistoryRefusesAMemberRemovedBeforeItIsSent(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		e.must(`{"source":"claude","limits":` + envelope("claude", "a", ingGenA, unitJSON("5h", 40, "2026-10-12T14:00:00Z", 300, "2026-10-12T11:10:00Z", "")) + `}`)
		if err := st.SetMembershipStatus(context.Background(), e.mv.MembershipID, "inactive"); err != nil {
			t.Fatal(err)
		}
		if w := e.get("/api/limit-history?kind=claude&from=2026-10-01T00:00:00Z&to=2026-10-13T00:00:00Z", e.mv); w.Code != 403 || strings.Contains(w.Body.String(), "units") {
			t.Fatalf("removed member's history = %d %s", w.Code, w.Body.String())
		}
	})
}

// Two new nicknames racing at one below the cap: the cap holds.
func TestLimitNicknameCapHoldsUnderRace(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		ctx := context.Background()
		for i := 0; i < limitNicknamesPerKind-1; i++ {
			if ok, err := st.PutLimitSeriesLabel(ctx, e.mv.MembershipID, "claude", store.LimitSeriesKey("claude", fmt.Sprintf("%016x", i)), "n", "2026-10-12T12:00:00Z", limitNicknamesPerKind); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
		codes := make([]int, 2)
		var wg sync.WaitGroup
		for j := range codes {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				codes[j] = e.putLabel(fmt.Sprintf(`{"kind":"claude","seriesKey":%q,"nickname":"race"}`, store.LimitSeriesKey("claude", fmt.Sprintf("%016x", 1000+j))), e.mv).Code
			}(j)
		}
		wg.Wait()
		m, _ := st.ListLimitSeriesLabels(ctx, e.mv.MembershipID, "claude")
		if len(m) != limitNicknamesPerKind {
			t.Fatalf("%d nicknames after the race (codes %v), want exactly %d", len(m), codes, limitNicknamesPerKind)
		}
	})
}

// The member fingerprint keys the Console's name cache: stable for one membership, different for
// another, and not the membership id.
func TestLimitHistoryCarriesAnOpaqueMemberKey(t *testing.T) {
	t.Parallel()
	notifyDialects(t, func(t *testing.T, st *store.SQL) {
		e := newHistEnv(t, st)
		bob := e.f.addMember(t, "bob")
		get := func(mv store.MembershipView) string {
			w := e.get("/api/limit-history?kind=claude&from=2026-10-01T00:00:00Z&to=2026-10-13T00:00:00Z", mv)
			var a limitHistoryAnswer
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &a) != nil {
				t.Fatalf("history = %d %s", w.Code, w.Body.String())
			}
			return a.Member
		}
		a1, a2, b := get(e.mv), get(e.mv), get(bob)
		if len(a1) != 12 || a1 != a2 || a1 == b || strings.Contains(a1, e.mv.MembershipID) {
			t.Fatalf("member keys = %q %q %q", a1, a2, b)
		}
	})
}
