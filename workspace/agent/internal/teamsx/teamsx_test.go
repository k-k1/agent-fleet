package teamsx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

type bridge struct {
	// runs answers what a scheduled run asks.
	runs   http.HandlerFunc
	mu     sync.Mutex
	in     []tokenIn
	status int
	code   string
	// during runs while a request is being answered.
	during func()
	// app answers GET /internal/teams/app; "" is a tenant without the app.
	app string
}

// requests is len(b.in) for a test whose requests came from another process.
func (b *bridge) requests() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.in)
}

func setup(t *testing.T) *bridge {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	b := &bridge{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/internal/teams/app" {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.app == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"not_configured"}}`))
				return
			}
			_, _ = w.Write([]byte(b.app))
			return
		}
		if b.runs != nil && !strings.HasPrefix(r.URL.Path, "/internal/teams/oauth/") {
			b.runs(w, r)
			return
		}
		var in tokenIn
		_ = json.NewDecoder(r.Body).Decode(&in)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.in = append(b.in, in)
		if r.URL.Path != "/internal/teams/oauth/token" || r.Header.Get("Authorization") != "Bearer synthetic-bridge" {
			t.Errorf("request %s", r.URL.Path)
		}
		if b.during != nil {
			b.during()
		}
		if b.status != 0 {
			w.WriteHeader(b.status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + b.code + `","message":"m","aadsts":50076}}`))
			return
		}
		out := map[string]any{"accessToken": "synthetic-access", "refreshToken": "synthetic-refresh", "expiresIn": 3600,
			"scope": "https://graph.microsoft.com/ChannelMessage.Read.All", "clientId": "c", "directoryId": "d"}
		if in.GrantType == "authorization_code" {
			out["account"] = map[string]any{"objectId": "o-" + in.Code, "name": "Alice", "username": "alice@example.com"}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	update(t, func(s *secrets.Data) {
		s.GitOAuthBridge = &secrets.CPBridge{BaseURL: srv.URL, Token: "synthetic-bridge"}
	})
	return b
}

func update(t *testing.T, fn func(*secrets.Data)) {
	t.Helper()
	if err := secrets.Update(func(s *secrets.Data) error { fn(s); return nil }); err != nil {
		t.Error(err)
	}
}

func load(t *testing.T) *secrets.Data {
	t.Helper()
	s, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	return w
}

// confirm sends what the Control Plane signs for the member.
func confirm(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/connections/teams/confirm", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	memberorigintest.Install(t).Sign(r, []byte(body))
	w := httptest.NewRecorder()
	memberorigin.Require(ConfirmMaxRequest, http.HandlerFunc(HandleConfirm)).ServeHTTP(w, r)
	return w
}

func signIn(t *testing.T, state, code string) *httptest.ResponseRecorder {
	t.Helper()
	if w := call(HandleOAuthStart, `{"state":"`+state+`"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "codeChallenge") {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	return call(HandleOAuthCallback, `{"state":"`+state+`","code":"`+code+`"}`)
}

func TestSignInWaitsForTheMember(t *testing.T) {
	b := setup(t)
	w := signIn(t, "s1", "one")
	if w.Code != 200 || strings.Contains(w.Body.String(), "synthetic-") {
		t.Fatalf("callback: %d %s", w.Code, w.Body.String())
	}
	if b.in[0].CodeVerifier == "" || b.in[0].State != "s1" {
		t.Errorf("exchange = %+v", b.in[0])
	}
	if _, err := Token(context.Background()); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("an unconfirmed grant was handed out: %v", err)
	}
	st := StatusOf(load(t))
	if st.Connected || st.Pending == nil || st.Pending.Account.Username != "alice@example.com" {
		t.Fatalf("status = %+v", st)
	}
	if w := call(HandleConfirm, `{"signInId":"`+st.Pending.SignInID+`"}`); w.Code != http.StatusForbidden || load(t).Teams != nil {
		t.Errorf("an unsigned confirmation: %d", w.Code)
	}
	if w := confirm(t, `{"signInId":"another"}`); w.Code != http.StatusConflict {
		t.Errorf("another id: %d", w.Code)
	}
	if w := confirm(t, `{"signInId":"`+st.Pending.SignInID+`"}`); w.Code != 200 {
		t.Fatalf("confirm: %d %s", w.Code, w.Body.String())
	}
	if g, err := Token(context.Background()); err != nil || g.ObjectID != "o-one" {
		t.Fatalf("token: %+v %v", g.ObjectID, err)
	}
	// A second sign-in leaves the first in use until it is confirmed, and a discard keeps it.
	signIn(t, "s2", "two")
	if g, _ := Token(context.Background()); g.ObjectID != "o-one" {
		t.Error("an unconfirmed sign-in replaced the grant")
	}
	p := load(t).TeamsPending
	if p == nil || p.ObjectID != "o-two" {
		t.Fatal("the second sign-in is not waiting")
	}
	discard("another")
	if load(t).TeamsPending == nil {
		t.Error("a stale tab dropped a newer sign-in")
	}
	discard(p.SignInID)
	if s := load(t); s.TeamsPending != nil || s.Teams == nil {
		t.Error("discard must drop only the waiting sign-in")
	}
	signIn(t, "s3", "three")
	if s := load(t); s.TeamsPending == nil || s.Teams == nil {
		t.Fatal("nothing to disconnect")
	}
	call(HandleDisconnect, "")
	if s := load(t); s.TeamsPending != nil || s.Teams != nil {
		t.Error("disconnect must drop both")
	}
}

// Ready is what lets the Control Plane connect a sign-in without asking the member.
func TestReadyUnlessAnotherAccountIsInUse(t *testing.T) {
	setup(t)
	ready := func(state, code string) (string, bool) {
		var st Status
		w := signIn(t, state, code)
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Pending == nil {
			t.Fatalf("callback: %d %s", w.Code, w.Body.String())
		}
		return st.Pending.SignInID, st.Pending.Ready
	}
	id, ok := ready("s1", "one")
	if !ok {
		t.Error("the first account is not ready")
	}
	confirm(t, `{"signInId":"`+id+`"}`)
	if _, ok := ready("s2", "one"); !ok {
		t.Error("the same account again is not ready")
	}
	if _, ok := ready("s3", "two"); ok {
		t.Error("another account is ready")
	}
	update(t, func(s *secrets.Data) { s.Teams.DirectoryID = "elsewhere" })
	if _, ok := ready("s4", "one"); ok {
		t.Error("the same id in another directory is ready")
	}
}

func discard(id string) {
	HandleDiscard(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/?signInId="+id, nil))
}

// A sign-in still open in a tab, or whose code is being exchanged, must not come back after the
// member disconnected.
func TestDisconnectEndsOpenSignIns(t *testing.T) {
	b := setup(t)
	call(HandleOAuthStart, `{"state":"open"}`)
	call(HandleDisconnect, "")
	if w := call(HandleOAuthCallback, `{"state":"open","code":"x"}`); w.Code == 200 || len(b.in) != 0 {
		t.Errorf("open sign-in: %d", w.Code)
	}
	b.during = func() { call(HandleDisconnect, "") }
	if w := signIn(t, "s1", "one"); w.Code != http.StatusConflict || len(b.in) != 1 || load(t).TeamsPending != nil {
		t.Errorf("exchange under way: %d", w.Code)
	}
}

func TestAccountIsNeverEmpty(t *testing.T) {
	g := &secrets.TeamsGrant{ObjectID: "oid", ConnectedAt: time.Now().Unix()}
	if st := StatusOf(&secrets.Data{Teams: g, TeamsPending: g}); st.Account.Username != "oid" || st.Pending.Account.Username != "oid" {
		t.Errorf("status = %+v", st)
	}
}

// TestRenewalHelper is the second process of TestRenewalRunsOnceAcrossProcesses.
func TestRenewalHelper(t *testing.T) {
	at, err := strconv.ParseInt(os.Getenv("AF_TEAMS_RENEWAL_AT"), 10, 64)
	if err != nil {
		t.Skip("helper process")
	}
	os.Setenv("HOME", os.Getenv("AF_TEAMS_RENEWAL_HOME"))
	time.Sleep(time.Until(time.Unix(0, at)))
	if g, err := Token(context.Background()); err != nil || g.AccessToken != "synthetic-access" {
		t.Fatalf("token: %v", err)
	}
}

func TestRenewalRunsOnceAcrossProcesses(t *testing.T) {
	b := setup(t)
	seedGrant(t, -time.Hour)
	b.mu.Lock()
	b.during = func() { time.Sleep(500 * time.Millisecond) } // long enough for the others to arrive
	b.mu.Unlock()
	at := strconv.FormatInt(time.Now().Add(2*time.Second).UnixNano(), 10)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestRenewalHelper$", "-test.v")
			cmd.Env = append(os.Environ(), "AF_TEAMS_RENEWAL_AT="+at, "AF_TEAMS_RENEWAL_HOME="+os.Getenv("HOME"))
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestRenewalHelper") {
				t.Errorf("helper: %v\n%s", err, out)
			}
		}()
	}
	wg.Wait()
	if n := b.requests(); n != 1 {
		t.Errorf("renewals = %d", n)
	}
}

func TestCallbackRefusals(t *testing.T) {
	b := setup(t)
	if w := call(HandleOAuthCallback, `{"state":"never","code":"x"}`); !strings.Contains(w.Body.String(), "state_unknown") {
		t.Errorf("unknown state: %s", w.Body.String())
	}
	signIn(t, "s1", "one")
	if w := call(HandleOAuthCallback, `{"state":"s1","code":"x"}`); !strings.Contains(w.Body.String(), "state_unknown") {
		t.Errorf("reused state: %s", w.Body.String())
	}
	putLogin("old", time.Now().Add(-loginTTL-time.Second))
	if _, _, ok := takeLogin("old", time.Now()); ok {
		t.Error("an expired sign-in was finished")
	}
	n := len(b.in)
	call(HandleOAuthStart, `{"state":"s2"}`)
	if w := call(HandleOAuthCallback, `{"state":"s2","error":"abandoned"}`); w.Code == 200 || len(b.in) != n {
		t.Errorf("abandoned: %d", w.Code)
	}
	call(HandleDisconnect, "")
	b.status, b.code = 502, "id_token_invalid"
	if w := signIn(t, "s3", "x"); !strings.Contains(w.Body.String(), "id_token_invalid") || load(t).TeamsPending != nil {
		t.Errorf("refused exchange: %s", w.Body.String())
	}
	for i := range maxLogins * 2 {
		putLogin(strings.Repeat("x", i+1), time.Now())
	}
	if len(logins) > maxLogins {
		t.Errorf("logins = %d", len(logins))
	}
}

func TestUnconfirmedSignInExpires(t *testing.T) {
	setup(t)
	old := time.Now().Add(-pendingTTL - time.Minute).Unix()
	update(t, func(s *secrets.Data) {
		s.TeamsPending = &secrets.TeamsGrant{SignInID: "p", ConnectedAt: old, RefreshToken: "synthetic"}
	})
	s := load(t)
	if StatusOf(s).Pending != nil {
		t.Error("an expired sign-in is still offered")
	}
	if w := confirm(t, `{"signInId":"p"}`); w.Code != http.StatusConflict {
		t.Errorf("confirm after expiry: %d", w.Code)
	}
	DropExpiredPending(s)
	if load(t).TeamsPending != nil {
		t.Error("the expired tokens are still stored")
	}
}

func seedGrant(t *testing.T, expires time.Duration) {
	update(t, func(s *secrets.Data) {
		s.Teams = &secrets.TeamsGrant{SignInID: "g", ClientID: "c", DirectoryID: "d", AccessToken: "synthetic-old", RefreshToken: "synthetic-old-refresh",
			ExpiresAt: time.Now().Add(expires).Unix()}
	})
}

func TestRenewalRunsOnce(t *testing.T) {
	b := setup(t)
	seedGrant(t, time.Minute)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if g, err := Token(context.Background()); err != nil || g.AccessToken != "synthetic-access" {
				t.Errorf("token: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(b.in) != 1 || b.in[0].RefreshToken != "synthetic-old-refresh" || b.in[0].ClientID != "c" || b.in[0].DirectoryID != "d" {
		t.Errorf("renewals = %d", len(b.in))
	}
	if g := load(t).Teams; g.RefreshToken != "synthetic-refresh" || g.SignInID != "g" {
		t.Error("the renewed pair is not stored")
	}
}

func TestRenewalFailures(t *testing.T) {
	b := setup(t)
	for _, c := range []struct {
		status int
		code   string
		ends   bool
	}{{502, "microsoft_error", false}, {400, "app_credentials", false}, {400, "not_configured", false}, {400, "admin_consent_required", false},
		{400, "invalid_grant", true}, {400, "app_changed", true}} {
		seedGrant(t, -time.Hour)
		b.status, b.code = c.status, c.code
		_, err := Token(context.Background())
		g := load(t).Teams
		if by := map[string]string{"invalid_grant": "AADSTS50076", "app_changed": "app_changed"}[c.code]; g.EndedBy != by || (g.EndedAt != 0) != c.ends {
			t.Errorf("%s: ended by %q at %d", c.code, g.EndedBy, g.EndedAt)
		}
		if err == nil || errors.Is(err, ErrSignInAgain) != c.ends || g.SignInAgain != c.ends || (g.RefreshToken == "") != c.ends {
			t.Errorf("%s: err=%v signInAgain=%v", c.code, err, g.SignInAgain)
		}
	}
	n := len(b.in)
	if _, err := Token(context.Background()); !errors.Is(err, ErrSignInAgain) || len(b.in) != n {
		t.Error("an ended sign-in was renewed again")
	}
}

func TestRenewalOfAGrantThatIsGone(t *testing.T) {
	b := setup(t)
	seedGrant(t, -time.Hour)
	b.during = func() { update(t, func(s *secrets.Data) { s.Teams = nil }) }
	if _, err := Token(context.Background()); err == nil {
		t.Error("a token of a disconnected sign-in was handed out")
	}
	if load(t).Teams != nil {
		t.Error("the renewal brought a disconnected sign-in back")
	}
}

func TestHasScope(t *testing.T) {
	for scope, want := range map[string]bool{
		"": false, "ChannelMessage.Read.All": false, "profile ChannelMessage.Send": true,
		"https://graph.microsoft.com/ChannelMessage.Send": true, "https://graph.microsoft.com/ChannelMessage.Send.Group": false,
	} {
		if hasScope(scope, postScope) != want {
			t.Errorf("hasScope(%q) = %v", scope, !want)
		}
	}
}
