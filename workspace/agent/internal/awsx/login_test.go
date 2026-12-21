package awsx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
)

// consoleOpts is a run with nobody at a terminal, inside a workspace.
func consoleOpts(stderr *bytes.Buffer, wait time.Duration) ExecOptions {
	return ExecOptions{Profile: "prod", Settings: prodSettings, Login: "auto", Argv: []string{"true"}, Quiet: true,
		Stderr: stderr, ConsoleLogin: true, ConsoleWait: wait, Waiter: LoginWaiter{Session: "s1", Command: "terraform"}}
}

func fastPoll(t *testing.T) {
	t.Helper()
	old := loginPollInterval
	loginPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { loginPollInterval = old })
}

// writeSSOCache writes the token cache of sso-session af-prod the way botocore does.
func writeSSOCache(t *testing.T, token string, expires time.Time) {
	t.Helper()
	if err := putSSOCache(token, expires); err != nil {
		t.Fatal(err)
	}
}

// putSSOCache is writeSSOCache for a helper goroutine, which may not call t.Fatal.
func putSSOCache(token string, expires time.Time) error {
	path := ssoCachePath("af-prod")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// The portal fields the CLI writes with every token: the Agent accepts a token only for the
	// portal Settings gives its key (ADR 0125 decision 10).
	sp := prodSettings["prod"]
	b, _ := json.Marshal(map[string]string{"accessToken": token, "expiresAt": expires.UTC().Format(time.RFC3339),
		"startUrl": sp.StartURL, "region": sp.SSORegion})
	return os.WriteFile(path, b, 0o600)
}

// fileAppears waits up to 5s for path; it reports instead of failing, so a helper goroutine,
// which may not call t.Fatal, can use it.
func fileAppears(path string) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func onlyRequest(t *testing.T) LoginRequest {
	t.Helper()
	r, ok := logins.Read("af-prod")
	if !ok {
		t.Fatal("no login request was filed")
	}
	return r
}

func TestConsoleLoginWaitsForTheMembersApproval(t *testing.T) {
	bin, state := fakeAWS(t, ssoProfile)
	fastPoll(t)
	helper := make(chan struct{})
	go func() {
		defer close(helper)
		if path := logins.RequestPath("af-prod"); !fileAppears(path) {
			t.Errorf("%s never appeared", path)
			return
		}
		// The member approves in the Console: the token lands and the CLI accepts it.
		if err := putSSOCache("fresh", time.Now().Add(time.Hour)); err != nil {
			t.Errorf("writing the SSO cache: %v", err)
			return
		}
		os.WriteFile(filepath.Join(state, "loggedIn"), nil, 0o600)
	}()
	// Joined before HOME is restored: the helper writes the SSO cache from HOME.
	t.Cleanup(func() { <-helper })
	var stderr bytes.Buffer
	_, _, env, err := PlanExec(bin, workloadEnv, consoleOpts(&stderr, 5*time.Second))
	if err != nil {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	if envMap(env)["AWS_ACCESS_KEY_ID"] != "ASIAFAKE" {
		t.Fatal("no credentials after the Console login")
	}
	if !strings.Contains(stderr.String(), "requested in the Agent Fleet Console") {
		t.Fatalf("the run never said where the login is: %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(state, "loginArgs")); err == nil {
		t.Fatal("the CLI started a device login itself; only the member's press may")
	}
}

func TestConsoleLoginTimesOutWithTheRequestStillPending(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	fastPoll(t)
	var stderr bytes.Buffer
	_, _, _, err := PlanExec(bin, workloadEnv, consoleOpts(&stderr, 150*time.Millisecond))
	if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "requested in the Agent Fleet Console") {
		t.Fatalf("err = %v", err)
	}
	r := onlyRequest(t)
	if r.Profile != "prod" || len(r.Waiters) != 1 || r.Waiters[0].Session != "s1" || r.Waiters[0].Command != "terraform" {
		t.Fatalf("request = %+v", r)
	}
	// Exactly one notification, and it carries nothing but the request id.
	evs := notice.List()
	if len(evs) != 1 || evs[0].Kind != NoticeKindAWSLogin || evs[0].Payload["requestId"] != r.ID || len(evs[0].Payload) != 1 {
		t.Fatalf("notifications = %+v", evs)
	}
	// A second run joins the same request: no new id, no second notification.
	_, _, _, _ = PlanExec(bin, workloadEnv, consoleOpts(&stderr, 50*time.Millisecond))
	if again := onlyRequest(t); again.ID != r.ID || len(again.Waiters) != 2 {
		t.Fatalf("second run: %+v", again)
	}
	if n := len(notice.List()); n != 1 {
		t.Fatalf("%d notifications after a join, want 1", n)
	}
}

func TestConsoleLoginOnlyForASettingsProfileRunUnattended(t *testing.T) {
	cases := map[string]func(*ExecOptions){
		"no-login":         func(o *ExecOptions) { o.Login = "never" },
		"outside a WS":     func(o *ExecOptions) { o.ConsoleLogin = false },
		"not in Settings":  func(o *ExecOptions) { o.Settings = nil; o.Account = "123456789012" },
		"Settings differs": func(o *ExecOptions) { o.Settings = map[string]Profile{"prod": {Name: "prod", AccountID: "999"}} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			bin, _ := fakeAWS(t, ssoProfile)
			var stderr bytes.Buffer
			o := consoleOpts(&stderr, time.Second)
			mut(&o)
			_, _, _, err := PlanExec(bin, workloadEnv, o)
			if err == nil {
				t.Fatal("ran without a login")
			}
			if _, ok := logins.Read("af-prod"); ok {
				t.Fatal("filed a Console login request")
			}
		})
	}
}

func TestConsoleLoginCancelEndsTheWaitAndHoldsNewRuns(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	fastPoll(t)
	helper := make(chan struct{})
	go func() {
		defer close(helper)
		if path := logins.RequestPath("af-prod"); !fileAppears(path) {
			t.Errorf("%s never appeared", path)
			return
		}
		r, _ := logins.Read("af-prod")
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/aws-login/"+r.ID+"/cancel", nil)
		req.SetPathValue("id", r.ID)
		HandleLoginCancel(rec, req)
	}()
	// Joined before HOME is restored: the cancel resolves its paths from HOME.
	t.Cleanup(func() { <-helper })
	var stderr bytes.Buffer
	withSettingsCache(t)
	start := time.Now()
	_, _, _, err := PlanExec(bin, workloadEnv, consoleOpts(&stderr, 5*time.Second))
	if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "cancelled in the Agent Fleet Console") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("the cancel did not end the wait at once")
	}
	if _, ok := logins.Read("af-prod"); ok {
		t.Fatal("the cancelled request is still there")
	}
	// Within the hold a new run files nothing and says how to log in instead.
	before := len(notice.List())
	_, _, _, err = PlanExec(bin, workloadEnv, consoleOpts(&stderr, 5*time.Second))
	if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "aws sso login --profile 'prod'") {
		t.Fatalf("held run: %v", err)
	}
	if _, ok := logins.Read("af-prod"); ok || len(notice.List()) != before {
		t.Fatal("a run during the hold filed a request")
	}
	// A login elsewhere makes the marker moot.
	writeSSOCache(t, "fresh", time.Now().Add(time.Hour))
	if logins.Held("af-prod", time.Now()) {
		t.Fatal("the marker still holds after the cache changed")
	}
}

// A cache holding an unexpired token that AWS rejects is not a login: the request must
// stay pending, not resolve itself away (ADR 0102 decision 1).
func TestConsoleLoginDoesNotTakeARejectedTokenForALogin(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	fastPoll(t)
	writeSSOCache(t, "revoked", time.Now().Add(time.Hour))
	withSettingsCache(t)
	var stderr bytes.Buffer
	_, _, _, err := PlanExec(bin, workloadEnv, consoleOpts(&stderr, 100*time.Millisecond))
	if !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("err = %v", err)
	}
	if got := logins.Sweep(time.Now()); len(got) != 1 {
		t.Fatalf("pending = %+v, want the request still there", got)
	}
}

// The snapshot is read before the check: a login that lands during the check is tried
// again, not recorded as the cache that failed. The retry is driven by the cache change, not
// by time: the budget is generous and the retried check is slowed (checkDelay), so a slow
// runner cannot turn the run into a timeout or a killed check.
func TestConsoleLoginRetriesWhenALoginLandsDuringTheCheck(t *testing.T) {
	const budget, checkDelay = time.Minute, "0.3"
	bin, state := fakeAWS(t, ssoProfile)
	fastPoll(t)
	cache := ssoCachePath("af-prod")
	os.MkdirAll(filepath.Dir(cache), 0o700)
	hook := `if [ ! -f "$S/landed" ]; then touch "$S/landed"; ` +
		`printf '{"accessToken":"fresh","expiresAt":"2099-01-01T00:00:00Z","startUrl":"https://example.awsapps.com/start","region":"ap-northeast-1"}' > '` + cache + `'; ` +
		`echo "Error loading SSO Token: expired" >&2; exit 255; fi; sleep ` + checkDelay + `; touch "$S/loggedIn"
`
	os.WriteFile(filepath.Join(state, "onExport"), []byte(hook), 0o600)
	var stderr bytes.Buffer
	if _, _, _, err := PlanExec(bin, workloadEnv, consoleOpts(&stderr, budget)); err != nil {
		t.Fatalf("err = %v", err)
	}
	if _, ok := logins.Read("af-prod"); ok {
		t.Fatal("filed a request although the login had landed")
	}
}

func withSettingsCache(t *testing.T) {
	t.Helper()
	t.Setenv("AF_AWS_PROFILES_TOKEN", "test-token")
	if err := saveSettingsCache([]Profile{prodSettings["prod"]}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLoginListShowsSettingsNotTheCallersText(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	withSettingsCache(t)
	var stderr bytes.Buffer
	o := consoleOpts(&stderr, 20*time.Millisecond)
	o.Waiter = LoginWaiter{Session: "s1 account 999999999999\n<b>", Command: strings.Repeat("x", 100)}
	_, _, _, _ = PlanExec(bin, workloadEnv, o)
	rec := httptest.NewRecorder()
	HandleLoginList(rec, httptest.NewRequest(http.MethodGet, "/aws-login", nil))
	var out struct {
		Requests []LoginRequestWire `json:"requests"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Requests) != 1 {
		t.Fatalf("list = %s", rec.Body.String())
	}
	got := out.Requests[0]
	if got.AccountID != "123456789012" || got.RoleName != "Dev" || got.Profile != "prod" {
		t.Fatalf("request = %+v", got)
	}
	// Just filed: about the whole TTL left, for the Console's countdown.
	if got.ExpiresInSec == nil || *got.ExpiresInSec > int64(cloudlogin.RequestTTL/time.Second) ||
		*got.ExpiresInSec < int64(cloudlogin.RequestTTL/time.Second)-60 {
		t.Fatalf("expiresInSec = %v", got.ExpiresInSec)
	}
	w := got.Waiters[0]
	if strings.ContainsAny(w.Session, " \n<>") || len(w.Command) > 40 {
		t.Fatalf("waiter text was not cut down: %+v", w)
	}
	if strings.Contains(rec.Body.String(), "code") || strings.Contains(rec.Body.String(), "attempt") {
		t.Fatalf("the list leaks attempt details: %s", rec.Body.String())
	}
}

// The request file is writable by every agent, so the list cleans what it shows even when
// the file was written around cloudlogin's File.
func TestLoginListCleansAWaiterWrittenStraightIntoTheFile(t *testing.T) {
	fakeAWS(t, ssoProfile)
	withSettingsCache(t)
	os.MkdirAll(filepath.Dir(logins.RequestPath("af-prod")), 0o700)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	raw := LoginRequest{ID: "0123456789abcdef01234567", Profile: "prod", Key: "af-prod", FirstAt: now, LastAt: now,
		Waiters: []LoginWaiter{{Session: "account 999999999999 — enter code XXXX-XXXX", Command: strings.Repeat("y", 200), At: now}}}
	b, _ := json.Marshal(raw)
	if err := os.WriteFile(logins.RequestPath("af-prod"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	HandleLoginList(rec, httptest.NewRequest(http.MethodGet, "/aws-login", nil))
	var out struct {
		Requests []LoginRequestWire `json:"requests"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Requests) != 1 || len(out.Requests[0].Waiters) != 1 {
		t.Fatalf("list = %s", rec.Body.String())
	}
	w := out.Requests[0].Waiters[0]
	if strings.ContainsAny(w.Session, " —") || len(w.Session) > 40 || len(w.Command) > 40 {
		t.Fatalf("the list showed the file's text as written: %+v", w)
	}
}

func TestDeviceURLHostIsComparedWhole(t *testing.T) {
	allowed := allowedDeviceHosts(prodSettings["prod"])
	for url, want := range map[string]bool{
		"https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH": true,
		"https://example.awsapps.com/start/#/device?user_code=ABCD-EFGH":       true,
		"https://device.sso.ap-northeast-1.amazonaws.com.evil.example/":        false,
		"https://device.sso.evil.example/":                                     false,
		"https://evil.example/device.sso.ap-northeast-1.amazonaws.com":         false,
		"http://device.sso.ap-northeast-1.amazonaws.com/":                      false,
		"https://x@device.sso.ap-northeast-1.amazonaws.com/":                   false,
	} {
		if got := deviceURLAllowed(url, allowed); got != want {
			t.Errorf("%s: allowed = %v, want %v", url, got, want)
		}
	}
	cn := allowedDeviceHosts(Profile{SSORegion: "cn-north-1", StartURL: "https://x.awsapps.cn/start"})
	if cn[0] != "device.sso.cn-north-1.amazonaws.com.cn" || cn[1] != "x.awsapps.cn" {
		t.Fatalf("cn hosts = %v", cn)
	}
}

func TestDeviceURLForIssuerStartURLAdmitsOnlyThePortal(t *testing.T) {
	const ins = "ssoins-0123456789abcdef"
	check := func(sp Profile, cases map[string]bool) {
		t.Helper()
		allowed := allowedDeviceHosts(sp)
		for url, want := range cases {
			if got := deviceURLAllowed(url, allowed); got != want {
				t.Errorf("%s: allowed = %v, want %v (hosts %v)", url, got, want, allowed)
			}
		}
	}
	check(Profile{SSORegion: "ap-northeast-1", StartURL: "https://identitycenter.amazonaws.com/" + ins}, map[string]bool{
		"https://d-0123456789.awsapps.com/start/#/device?user_code=ABCD-EFGH":             true,
		"https://my-alias.awsapps.com/start/#/device?user_code=ABCD-EFGH":                 true,
		"https://" + ins + ".ap-northeast-1.portal.amazonaws.com/#/device?user_code=ABCD": true,
		"https://" + ins + ".portal.ap-northeast-1.app.aws/#/device?user_code=ABCD-EFGH":  true,
		"https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH":            true,
		"https://evil-awsapps.com/start/#/device":                                         false,
		"https://awsapps.com/start/#/device":                                              false,
		"https://evil.example.awsapps.com/start/#/device":                                 false,
		"https://d-0123456789.awsapps.com.evil.example/start/#/device":                    false,
		"https://evil.example/d-0123456789.awsapps.com/start":                             false,
		"https://ssoins-other.portal.ap-northeast-1.app.aws/#/device":                     false,
		"https://" + ins + ".portal.us-east-1.app.aws/#/device":                           false,
		"https://ssoins-other.ap-northeast-1.portal.amazonaws.com/#/device":               false,
		"https://" + ins + ".us-east-1.portal.amazonaws.com/#/device":                     false,
		"https://" + ins + ".ap-northeast-1.portal.amazonaws.com.evil.example/#/device":   false,
		"https://" + ins + ".ap-northeast-1.portal.amazonaws.com.cn/#/device":             false,
		"https://start.home.awsapps.cn/directory/x":                                       false,
		"http://d-0123456789.awsapps.com/start/#/device":                                  false,
	})
	check(Profile{SSORegion: "cn-north-1", StartURL: "https://identitycenter.amazonaws.com.cn/" + ins}, map[string]bool{
		"https://start.home.awsapps.cn/directory/x/#/device?user_code=ABCD-EFGH":          true,
		"https://start.cn-north-1.home.awsapps.cn/directory/x/#/device":                   true,
		"https://" + ins + ".cn-north-1.portal.amazonaws.com.cn/#/device":                 true,
		"https://" + ins + ".portal.cn-north-1.app.amazonwebservices.com.cn/#/device":     true,
		"https://device.sso.cn-north-1.amazonaws.com.cn/?user_code=ABCD-EFGH":             true,
		"https://d-0123456789.awsapps.cn/start/#/device":                                  false,
		"https://d-0123456789.awsapps.com/start/#/device":                                 false,
		"https://" + ins + ".portal.cn-north-1.app.aws/#/device":                          false,
		"https://" + ins + ".cn-north-1.portal.amazonaws.com/#/device":                    false,
		"https://start.cn-northwest-1.home.awsapps.cn/directory/x":                        false,
		"https://ssoins-other.cn-north-1.portal.amazonaws.com.cn/#/device":                false,
		"https://" + ins + ".portal.cn-northwest-1.app.amazonwebservices.com.cn/#/device": false,
		"https://evil.start.home.awsapps.cn/":                                             false,
	})
	// A portal-form start URL keeps the exact host: another instance's portal is refused.
	portal := allowedDeviceHosts(prodSettings["prod"])
	if deviceURLAllowed("https://d-0123456789.awsapps.com/start/#/device", portal) {
		t.Fatalf("a portal start URL admitted another portal: %v", portal)
	}
	// A path that is not one label never reaches a host name.
	odd := allowedDeviceHosts(Profile{SSORegion: "ap-northeast-1", StartURL: "https://identitycenter.amazonaws.com/ssoins-1.evil.example"})
	if deviceURLAllowed("https://ssoins-1.evil.example.portal.ap-northeast-1.app.aws/", odd) || len(odd) != 4 {
		t.Fatalf("hosts = %v (want device.sso, signin.aws, identitycenter and .awsapps.com)", odd)
	}
}

// startAttempt presses "Log in" for the pending request.
func startAttempt(t *testing.T, id string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/aws-login/"+id+"/start", nil)
	req.SetPathValue("id", id)
	HandleLoginStart(rec, req)
	var out struct {
		Attempt string `json:"attempt"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Attempt == "" {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	return out.Attempt
}

func attemptView(t *testing.T, id, attempt string) map[string]string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/aws-login/"+id+"/attempts/"+attempt, nil)
	req.SetPathValue("id", id)
	req.SetPathValue("attempt", attempt)
	HandleLoginAttempt(rec, req)
	out := map[string]string{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func waitPhase(t *testing.T, id, attempt, phase string) map[string]string {
	t.Helper()
	var v map[string]string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if v = attemptView(t, id, attempt); v["phase"] == phase {
			return v
		}
	}
	t.Fatalf("attempt phase = %v, want %s", v, phase)
	return nil
}

// fileRequest leaves one pending request for af-prod and points the Agent at the fake CLI.
func fileRequest(t *testing.T, onLogin string) (LoginRequest, string) {
	t.Helper()
	bin, state := fakeAWS(t, ssoProfile)
	withSettingsCache(t)
	if onLogin != "" {
		os.WriteFile(filepath.Join(state, "onLogin"), []byte(onLogin), 0o600)
	}
	old := LoginAWSBin
	LoginAWSBin = func() (string, error) { return bin, nil }
	t.Cleanup(func() { LoginAWSBin = old })
	var stderr bytes.Buffer
	_, _, _, _ = PlanExec(bin, workloadEnv, consoleOpts(&stderr, 20*time.Millisecond))
	return onlyRequest(t), state
}

func TestLoginAttemptShowsItsOwnCodeAndIsReplacedByTheNext(t *testing.T) {
	// Built from the child's $HOME: fileRequest gives the test a new home.
	cache := `$HOME/.aws/sso/cache/` + filepath.Base(ssoCachePath("af-prod"))
	r, state := fileRequest(t, `echo $$ >> "$S/pids"
echo "Open https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH"
echo "Then enter the code:"; echo; echo "ABCD-EFGH"
while [ ! -f "$S/approve" ]; do sleep 0.02; done
mkdir -p "$(dirname "`+cache+`")"
printf '{"accessToken":"fresh","expiresAt":"2099-01-01T00:00:00Z","startUrl":"https://example.awsapps.com/start","region":"ap-northeast-1"}' > "`+cache+`"
`)
	first := startAttempt(t, r.ID)
	v := waitPhase(t, r.ID, first, cloudlogin.PhaseAuthorize)
	if v["code"] != "ABCD-EFGH" || !strings.HasPrefix(v["url"], "https://device.sso.ap-northeast-1.amazonaws.com/") {
		t.Fatalf("attempt = %v", v)
	}
	// A second press (anyone's) replaces the first; the first never shows another code.
	second := startAttempt(t, r.ID)
	if v := waitPhase(t, r.ID, first, cloudlogin.PhaseReplaced); v["url"] != "" || v["code"] != "" {
		t.Fatalf("the replaced attempt still shows a code: %v", v)
	}
	waitPhase(t, r.ID, second, cloudlogin.PhaseAuthorize)
	// The replaced attempt's process is really gone, not only hidden.
	pids, _ := os.ReadFile(filepath.Join(state, "pids"))
	var firstPid int
	fmt.Sscan(string(pids), &firstPid)
	if firstPid == 0 {
		t.Fatalf("the fake recorded no pid: %q", pids)
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(firstPid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the replaced attempt's process %d is still running", firstPid)
		}
	}
	if v := attemptView(t, "000000000000000000000000", second); v["phase"] != cloudlogin.PhaseGone {
		t.Fatalf("an attempt answered under another request id: %v", v)
	}
	os.WriteFile(filepath.Join(state, "approve"), nil, 0o600)
	waitPhase(t, r.ID, second, cloudlogin.PhaseDone)
	if got := logins.Sweep(time.Now()); len(got) != 0 {
		t.Fatalf("the request did not resolve after the login: %+v", got)
	}
}

func TestLoginAttemptRefusesAnUnexpectedSignInURL(t *testing.T) {
	r, _ := fileRequest(t, `echo "Open https://device.sso.ap-northeast-1.amazonaws.com.evil.example/?user_code=ABCD-EFGH"; sleep 5
`)
	a := startAttempt(t, r.ID)
	v := waitPhase(t, r.ID, a, cloudlogin.PhaseFailed)
	if v["url"] != "" || v["code"] != "" || v["message"] != "unexpected sign-in URL" {
		t.Fatalf("attempt = %v", v)
	}
}

func TestLoginRequestExpiresButNotUnderALiveAttempt(t *testing.T) {
	r, _ := fileRequest(t, `echo "Open https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH"; sleep 5
`)
	a := startAttempt(t, r.ID)
	waitPhase(t, r.ID, a, cloudlogin.PhaseAuthorize)
	later := time.Now().Add(cloudlogin.RequestTTL + time.Minute)
	if got := logins.Sweep(later); len(got) != 1 {
		t.Fatal("the request expired under a live attempt")
	}
	logins.Current("af-prod").End(cloudlogin.PhaseFailed, "")
	if got := logins.Sweep(later); len(got) != 0 {
		t.Fatal("the request did not expire")
	}
}

// exportedProd stands in for the sync the row's press runs: prod is in Settings and in
// the managed block.
func exportedProd(t *testing.T) {
	t.Helper()
	old := syncForLogin
	syncForLogin = func() (SyncResult, error) {
		return SyncResult{Settings: prodSettings, Exported: []string{"prod"}, Fetched: true}, nil
	}
	t.Cleanup(func() { syncForLogin = old })
}

func profileStart(name string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/aws-login/profiles/"+name+"/start", nil)
	req.SetPathValue("name", name)
	HandleProfileLoginStart(rec, req)
	return rec
}

func startProfileAttempt(t *testing.T, name string) string {
	t.Helper()
	rec := profileStart(name)
	var out struct {
		Attempt string `json:"attempt"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Attempt == "" {
		t.Fatalf("profile start = %d %s", rec.Code, rec.Body.String())
	}
	return out.Attempt
}

func profileAttemptView(name, attempt string) map[string]string {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/aws-login/profiles/"+name+"/attempts/"+attempt, nil)
	req.SetPathValue("name", name)
	req.SetPathValue("attempt", attempt)
	HandleProfileLoginAttempt(rec, req)
	out := map[string]string{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func waitProfilePhase(t *testing.T, name, attempt, phase string) map[string]string {
	t.Helper()
	var v map[string]string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if v = profileAttemptView(name, attempt); v["phase"] == phase {
			return v
		}
	}
	t.Fatalf("profile attempt phase = %v, want %s", v, phase)
	return nil
}

func TestProfileLoginRunsUnderACancelHoldAndSettlesIt(t *testing.T) {
	cache := `$HOME/.aws/sso/cache/` + filepath.Base(ssoCachePath("af-prod"))
	r, state := fileRequest(t, `echo "Open https://device.sso.ap-northeast-1.amazonaws.com/?user_code=WXYZ-1234"
echo "Then enter the code:"; echo; echo "WXYZ-1234"
while [ ! -f "$S/approve" ]; do sleep 0.02; done
mkdir -p "$(dirname "`+cache+`")"
printf '{"accessToken":"fresh","expiresAt":"2099-01-01T00:00:00Z","startUrl":"https://example.awsapps.com/start","region":"ap-northeast-1"}' > "`+cache+`"
`)
	exportedProd(t)
	rec := httptest.NewRecorder()
	creq := httptest.NewRequest(http.MethodPost, "/aws-login/"+r.ID+"/cancel", nil)
	creq.SetPathValue("id", r.ID)
	HandleLoginCancel(rec, creq)
	if !logins.Held("af-prod", time.Now()) {
		t.Fatal("the cancel left no hold to test against")
	}

	a := startProfileAttempt(t, "prod")
	v := waitProfilePhase(t, "prod", a, cloudlogin.PhaseAuthorize)
	if v["code"] != "WXYZ-1234" {
		t.Fatalf("profile attempt = %v", v)
	}
	// Neither route reads the other's code: not the request route, not another name.
	if v := attemptView(t, r.ID, a); v["phase"] != cloudlogin.PhaseGone {
		t.Fatalf("the request route answered for a row's attempt: %v", v)
	}
	if v := profileAttemptView("other", a); v["phase"] != cloudlogin.PhaseGone {
		t.Fatalf("another profile name answered for prod's attempt: %v", v)
	}
	os.WriteFile(filepath.Join(state, "approve"), nil, 0o600)
	waitProfilePhase(t, "prod", a, cloudlogin.PhaseDone)
	if logins.Held("af-prod", time.Now()) {
		t.Fatal("the login did not void the cancel hold")
	}
}

func TestProfileLoginSharesTheAttemptSlotAndOutlivesACancel(t *testing.T) {
	r, _ := fileRequest(t, `echo "Open https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH"; sleep 5
`)
	exportedProd(t)
	fromToast := startAttempt(t, r.ID)
	waitPhase(t, r.ID, fromToast, cloudlogin.PhaseAuthorize)
	if v := profileAttemptView("prod", fromToast); v["phase"] != cloudlogin.PhaseGone {
		t.Fatalf("the row route answered for a request's attempt: %v", v)
	}
	fromRow := startProfileAttempt(t, "prod")
	waitPhase(t, r.ID, fromToast, cloudlogin.PhaseReplaced)
	waitProfilePhase(t, "prod", fromRow, cloudlogin.PhaseAuthorize)

	rec := httptest.NewRecorder()
	creq := httptest.NewRequest(http.MethodPost, "/aws-login/"+r.ID+"/cancel", nil)
	creq.SetPathValue("id", r.ID)
	HandleLoginCancel(rec, creq)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}
	if v := profileAttemptView("prod", fromRow); v["phase"] != cloudlogin.PhaseAuthorize {
		t.Fatalf("cancelling the request ended the row's login: %v", v)
	}
	logins.Attempt(fromRow).End(cloudlogin.PhaseFailed, "")
}

func TestProfileLoginRefusesWhatWasNotExported(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	old := LoginAWSBin
	LoginAWSBin = func() (string, error) { return bin, nil }
	t.Cleanup(func() { LoginAWSBin = old })
	shadowed := prodSettings["prod"]
	shadowed.Name, shadowed.Label = "mine", "mine"
	half := prodSettings["prod"]
	half.Name, half.Label, half.RoleName = "half", "half", ""
	oldSync := syncForLogin
	syncForLogin = func() (SyncResult, error) {
		return SyncResult{Settings: map[string]Profile{"prod": prodSettings["prod"], "mine": shadowed, "half": half},
			Exported: []string{"prod"}, Shadowed: []string{"mine"},
			Incomplete: map[string]string{"half": IncompleteReason(half)}, Fetched: true}, nil
	}
	t.Cleanup(func() { syncForLogin = oldSync })
	// The code is what the Console words the refusal by.
	for name, want := range map[string]string{"nope": "not_a_settings_profile", "mine": "not_exported", "half": "incomplete_profile"} {
		rec := profileStart(name)
		if rec.Code < 400 || !strings.Contains(rec.Body.String(), `"`+want+`"`) {
			t.Errorf("start %s = %d %s, want %s", name, rec.Code, rec.Body.String(), want)
		}
	}
	for _, s := range []string{"af-nope", "af-mine", "af-half"} {
		if logins.Current(s) != nil {
			t.Errorf("a refused press started an attempt for %s", s)
		}
	}
}

func TestProfileLoginStatesSayNoMoreThanTheCacheKnows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withSettingsCache(t)
	states := func() string {
		rec := httptest.NewRecorder()
		HandleProfileLoginStates(rec, httptest.NewRequest(http.MethodGet, "/aws-login/profiles", nil))
		var out profileLoginStatesWire
		if json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Profiles) != 1 || out.Profiles[0].Name != "prod" {
			t.Fatalf("states = %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "secret-") {
			t.Fatalf("a token left the Agent: %s", rec.Body.String())
		}
		return out.Profiles[0].State
	}
	if s := states(); s != loginStateNone {
		t.Fatalf("no cache: %s", s)
	}
	writeSSOCache(t, "secret-access", time.Now().Add(time.Hour))
	if s := states(); s != loginStateSignedIn {
		t.Fatalf("unexpired token: %s", s)
	}
	writeSSOCache(t, "secret-access", time.Now().Add(-time.Minute))
	if s := states(); s != loginStateNone {
		t.Fatalf("expired, nothing to renew with: %s", s)
	}
	// The access token lasts about an hour and the CLI renews it: expired is not logged out.
	b, _ := json.Marshal(map[string]string{"startUrl": "https://example.awsapps.com/start", "region": "ap-northeast-1", "accessToken": "secret-access", "refreshToken": "secret-refresh",
		"expiresAt": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)})
	os.WriteFile(ssoCachePath("af-prod"), b, 0o600)
	if s := states(); s != loginStateRenew {
		t.Fatalf("expired with a refresh token: %s", s)
	}
}

func TestProfileLoginNeedsAFreshWrittenSettingsList(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	old := LoginAWSBin
	LoginAWSBin = func() (string, error) { return bin, nil }
	t.Cleanup(func() { LoginAWSBin = old })
	oldSync := syncForLogin
	t.Cleanup(func() { syncForLogin = oldSync })
	for label, fn := range map[string]func() (SyncResult, error){
		// The CP cannot be asked: the cache may predate the row that was pressed.
		"cp down": func() (SyncResult, error) {
			return SyncResult{Settings: prodSettings, Exported: []string{"prod"}, FromCache: true}, errors.New("CP unreachable")
		},
		// Fetched, but ~/.aws/config was not written: Exported names a block that is not there.
		"write failed": func() (SyncResult, error) {
			return SyncResult{Settings: prodSettings, Exported: []string{"prod"}, Fetched: true}, errors.New("read-only file system")
		},
		"bridge off": func() (SyncResult, error) { return SyncResult{}, ErrBridgeOff },
	} {
		syncForLogin = fn
		rec := profileStart("prod")
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"settings_unavailable"`) {
			t.Errorf("%s: start = %d %s", label, rec.Code, rec.Body.String())
		}
	}
}

func TestARowLoginDoesNotKeepARequestPastItsTTL(t *testing.T) {
	r, _ := fileRequest(t, `echo "Open https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH"; sleep 5
`)
	exportedProd(t)
	a := startProfileAttempt(t, "prod")
	waitProfilePhase(t, "prod", a, cloudlogin.PhaseAuthorize)
	later := time.Now().Add(cloudlogin.RequestTTL + time.Minute)
	if got := logins.Sweep(later); len(got) != 0 {
		t.Fatalf("a row's login kept request %s past its TTL", r.ID)
	}
	logins.Attempt(a).End(cloudlogin.PhaseFailed, "")
}

// terminalOpts is consoleOpts for a run at a member's own terminal (a Shell pane): stdin
// and stderr are terminals and the run is not an agent's.
func terminalOpts(stderr *bytes.Buffer, wait time.Duration) ExecOptions {
	o := consoleOpts(stderr, wait)
	o.Interactive, o.TerminalConsole = true, true
	return o
}

func TestTerminalRunAsksTheConsoleAndContinuesOnApproval(t *testing.T) {
	bin, state := fakeAWS(t, ssoProfile)
	fastPoll(t)
	helper := make(chan struct{})
	go func() {
		defer close(helper)
		if path := logins.RequestPath("af-prod"); !fileAppears(path) {
			t.Errorf("%s never appeared", path)
			return
		}
		if err := putSSOCache("fresh", time.Now().Add(time.Hour)); err != nil {
			t.Errorf("writing the SSO cache: %v", err)
			return
		}
		os.WriteFile(filepath.Join(state, "loggedIn"), nil, 0o600)
	}()
	t.Cleanup(func() { <-helper })
	var stderr bytes.Buffer
	_, _, env, err := PlanExec(bin, workloadEnv, terminalOpts(&stderr, 5*time.Second))
	if err != nil {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	if envMap(env)["AWS_ACCESS_KEY_ID"] != "ASIAFAKE" {
		t.Fatal("no credentials after the Console login")
	}
	if !strings.Contains(stderr.String(), "requested in the Agent Fleet Console") || !strings.Contains(stderr.String(), "Ctrl-C") {
		t.Fatalf("the run never said where the login is or how to stop: %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(state, "loginArgs")); err == nil {
		t.Fatal("a device login ran in the terminal")
	}
}

func TestTerminalRunKeepsTheInTerminalLoginWhereTheConsoleIsNotAsked(t *testing.T) {
	cases := map[string]func(*ExecOptions){
		"--login":                 func(o *ExecOptions) { o.Login = "always" },
		"outside a WS":            func(o *ExecOptions) { o.ConsoleLogin, o.TerminalConsole = false, false },
		"an agent's own terminal": func(o *ExecOptions) { o.TerminalConsole = false },
		"not in Settings":         func(o *ExecOptions) { o.Settings = nil; o.Account = "123456789012" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			bin, state := fakeAWS(t, ssoProfile)
			var stderr bytes.Buffer
			o := terminalOpts(&stderr, time.Second)
			mut(&o)
			if _, _, _, err := PlanExec(bin, workloadEnv, o); err != nil {
				t.Fatalf("err = %v\n%s", err, stderr.String())
			}
			args, _ := os.ReadFile(filepath.Join(state, "loginArgs"))
			if !strings.Contains(string(args), "--use-device-code") {
				t.Fatalf("no device-code login ran: %q", args)
			}
			if _, ok := logins.Read("af-prod"); ok {
				t.Fatal("filed a Console login request")
			}
		})
	}
}

func TestTerminalRunNoLoginStillExits3WithoutAsking(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	var stderr bytes.Buffer
	o := terminalOpts(&stderr, time.Second)
	o.Login = "never"
	_, _, _, err := PlanExec(bin, workloadEnv, o)
	if !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := logins.Read("af-prod"); ok {
		t.Fatal("--no-login filed a request")
	}
}

func TestTerminalRunCtrlCEndsTheWaitAndLeavesTheRequest(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	fastPoll(t)
	helper := make(chan struct{})
	go func() {
		defer close(helper)
		if path := logins.RequestPath("af-prod"); !fileAppears(path) {
			t.Errorf("%s never appeared", path)
			return
		}
		// The handler is installed before the request is filed, so this is Ctrl-C.
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	t.Cleanup(func() { <-helper })
	var stderr bytes.Buffer
	start := time.Now()
	_, _, _, err := PlanExec(bin, workloadEnv, terminalOpts(&stderr, time.Minute))
	if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "stopped waiting") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("Ctrl-C did not end the wait")
	}
	if _, ok := logins.Read("af-prod"); !ok {
		t.Fatal("the interrupted run withdrew the request; it must stay for the Console")
	}
}

func TestTerminalRunTimesOutWithExit3AndTheRequestPending(t *testing.T) {
	bin, _ := fakeAWS(t, ssoProfile)
	fastPoll(t)
	var stderr bytes.Buffer
	_, _, _, err := PlanExec(bin, workloadEnv, terminalOpts(&stderr, 150*time.Millisecond))
	if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "waiting for the member to approve") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := logins.Read("af-prod"); !ok {
		t.Fatal("no request left pending")
	}
}

func TestTerminalRunFallsBackToTheTerminalWhenTheRequestCannotBeFiled(t *testing.T) {
	bin, state := fakeAWS(t, ssoProfile)
	// A directory where the request file goes: filing fails.
	if err := os.MkdirAll(logins.RequestPath("af-prod"), 0o700); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if _, _, _, err := PlanExec(bin, workloadEnv, terminalOpts(&stderr, time.Second)); err != nil {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	if args, _ := os.ReadFile(filepath.Join(state, "loginArgs")); !strings.Contains(string(args), "--use-device-code") {
		t.Fatalf("no in-terminal login after the Console could not be asked: %q", args)
	}
	// The same failure at an agent's run (no terminal) still ends with exit 3.
	os.Remove(filepath.Join(state, "loggedIn"))
	o := consoleOpts(&stderr, time.Second)
	if _, _, _, err := PlanExec(bin, workloadEnv, o); !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("agent run: err = %v", err)
	}
}

// slowExport makes every `aws configure export-credentials` of the fake take long, and
// records its pid, whole, from now on.
func slowExport(t *testing.T, state string) {
	t.Helper()
	pid := filepath.Join(state, "exportPid")
	hook := "if [ -f \"" + filepath.Join(state, "slow") + "\" ]; then echo $$ > \"" + pid + ".tmp\"; mv \"" + pid + ".tmp\" \"" + pid + "\"; exec sleep 60; fi\n"
	if err := os.WriteFile(filepath.Join(state, "onExport"), []byte(hook), 0o600); err != nil {
		t.Fatal(err)
	}
}

// slowCheckRun starts a terminal run's Console wait with budget wait, makes a login land
// while export is slow, and returns after the run ended and the helper with it. afterSlow
// runs only once the slow export recorded its pid.
func slowCheckRun(t *testing.T, wait time.Duration, afterSlow func()) (pidFile string, took time.Duration, err error) {
	t.Helper()
	bin, state := fakeAWS(t, ssoProfile)
	slowExport(t, state)
	fastPoll(t)
	pidFile = filepath.Join(state, "exportPid")
	done, helper := make(chan struct{}), make(chan struct{})
	ended := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	// appears waits for path until the run has ended.
	appears := func(path string) bool {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !ended(); time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(path); err == nil {
				return true
			}
		}
		return false
	}
	go func() {
		defer close(helper)
		if !appears(logins.RequestPath("af-prod")) {
			return
		}
		os.WriteFile(filepath.Join(state, "slow"), nil, 0o600)
		if err := putSSOCache("fresh", time.Now().Add(time.Hour)); err != nil {
			t.Errorf("putSSOCache: %v", err)
			return
		}
		if appears(pidFile) && afterSlow != nil {
			afterSlow()
		}
	}()
	// The run releases its own SIGTERM handler before PlanExec returns, so a helper that
	// signals just as the run ends would kill the test binary; ended() cannot close that
	// window. This handler stays until the test ends; the run's own still gets the signal.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(guard) })
	var stderr bytes.Buffer
	start := time.Now()
	_, _, _, err = PlanExec(bin, workloadEnv, terminalOpts(&stderr, wait))
	took = time.Since(start)
	close(done)
	<-helper
	return pidFile, took, err
}

// processGone looks once: the check's cmd.Run has reaped the slow `aws` (exec'd into sleep,
// so it is the direct child) before PlanExec returns, so a pid still alive then is a child
// the run left behind, and polling would hide exactly that.
func processGone(pidFile string) bool {
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid > 0 && syscall.Kill(pid, 0) != nil
}

// SIGTERM to the parent while the check's `aws` is slow ends the wait with exit 3 at once,
// the child is gone, and nothing runs afterwards.
func TestTerminalRunSIGTERMKillsASlowCheck(t *testing.T) {
	pidFile, took, err := slowCheckRun(t, time.Minute, func() { syscall.Kill(os.Getpid(), syscall.SIGTERM) })
	// Only the slow export writes its pid, and only then is the signal sent.
	if _, statErr := os.Stat(pidFile); statErr != nil {
		t.Fatalf("the slow export never started (took %s, err = %v)", took, err)
	}
	if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "stopped waiting") {
		t.Fatalf("err = %v", err)
	}
	if took > 15*time.Second {
		t.Fatalf("SIGTERM did not end the slow check (%s)", took)
	}
	if !processGone(pidFile) {
		t.Fatal("the slow `aws` child outlived the wait")
	}
}

// The wait's budget ends a slow check too, as exit 3 (not exit 1).
//
// The budget has to outlast filing the request, the login landing and the check reaching
// `aws`, and a run whose slow export never started tests nothing. Such a run is repeated
// with twice the budget; one that did start must pass as it stands.
func TestTerminalRunBudgetKillsASlowCheck(t *testing.T) {
	for budget := 500 * time.Millisecond; budget <= 4*time.Second; budget *= 2 {
		started := false
		t.Run(budget.String(), func(t *testing.T) {
			pidFile, took, err := slowCheckRun(t, budget, nil)
			if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), "waiting for the member to approve") {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(pidFile); err != nil {
				t.Logf("the slow export never started within the budget (took %s); trying a longer one", took)
				return
			}
			started = true
			if took > budget+10*time.Second {
				t.Fatalf("the budget did not end the slow check (%s)", took)
			}
			if !processGone(pidFile) {
				t.Fatal("the slow `aws` child outlived the wait")
			}
		})
		if started || t.Failed() {
			return
		}
	}
	t.Fatal("the slow export never started within any budget, so the kill was never tested")
}

// A logout holds the cached-login lock across its network call; a waiting run's check blocks
// on it before it starts `aws`, and Ctrl-C (SIGTERM) or the budget must still end the run
// with exit 3 instead of waiting for the logout.
func TestTerminalRunCacheLockHeldByALogout(t *testing.T) {
	for name, tc := range map[string]struct {
		wait time.Duration
		term bool
		want string
	}{
		"SIGTERM": {time.Minute, true, "stopped waiting"},
		"budget":  {500 * time.Millisecond, false, "waiting for the member to approve"},
	} {
		t.Run(name, func(t *testing.T) {
			bin, state := fakeAWS(t, ssoProfile)
			fastPoll(t)
			helper, ended := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(helper)
				if !fileAppears(logins.RequestPath("af-prod")) {
					t.Errorf("request never appeared")
					return
				}
				// The logout starts after the run's first check, and holds the lock for good.
				unlock, err := logins.LockKey("af-prod", false)
				if err != nil {
					t.Errorf("%v", err)
					return
				}
				defer unlock()
				// A login lands: the check runs and blocks on the lock.
				if err := putSSOCache("fresh", time.Now().Add(time.Hour)); err != nil {
					t.Errorf("%v", err)
					return
				}
				os.WriteFile(filepath.Join(state, "loggedIn"), nil, 0o600)
				if tc.term {
					time.Sleep(300 * time.Millisecond)
					syscall.Kill(os.Getpid(), syscall.SIGTERM)
				}
				<-ended
			}()
			t.Cleanup(func() { <-helper })
			var stderr bytes.Buffer
			start := time.Now()
			_, _, _, err := PlanExec(bin, workloadEnv, terminalOpts(&stderr, tc.wait))
			close(ended)
			if !errors.Is(err, ErrLoginRequired) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v", err)
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("the held lock kept the run for %s", time.Since(start))
			}
		})
	}
}

func TestSigninHostIsAllowedForItsOwnRegionOnly(t *testing.T) {
	allowed := allowedDeviceHosts(Profile{SSORegion: "us-east-1", StartURL: "https://d-0123456789.awsapps.com/start"})
	for url, want := range map[string]bool{
		"https://us-east-1.signin.aws/device":         true,
		"https://eu-west-1.signin.aws/device":         false,
		"https://us-east-1.signin.aws.evil.example/x": false,
		"https://evil.us-east-1.signin.aws/device":    false,
		"https://us-east-1.SIGNIN.AWS/device":         true,
		"https://us-east-1.signin.aws:8443/device":    true,
		"https://user@us-east-1.signin.aws/device":    false,
		"http://us-east-1.signin.aws/device":          false,
		"https://evil.example/us-east-1.signin.aws":   false,
	} {
		if got := deviceURLAllowed(url, allowed); got != want {
			t.Errorf("deviceURLAllowed(%q) = %t, want %t", url, got, want)
		}
	}
}

func TestSigninHostIsNotAllowedInChina(t *testing.T) {
	allowed := allowedDeviceHosts(Profile{SSORegion: "cn-north-1", StartURL: "https://d-0123456789.awsapps.cn/start"})
	if deviceURLAllowed("https://cn-north-1.signin.aws/device", allowed) {
		t.Fatalf("a signin.aws host was admitted in a China region: %v", allowed)
	}
}

// sshTerminalOpts is a run at a terminal that reached the Workspace over sshd, as
// af-aws-exec's awsLoginRoute leaves it: a terminal that is not an agent's, with the Console
// request switched off and the reason recorded.
func sshTerminalOpts(stderr *bytes.Buffer) ExecOptions {
	o := terminalOpts(stderr, time.Second)
	o.TerminalConsole, o.SSHTerminal = false, true
	return o
}

const sshDeviceLoginOutput = `printf '%s\n' 'Browser will not be automatically opened.' 'Please visit the following URL:' '' \
  'https://device.sso.ap-northeast-1.amazonaws.com/' '' 'Then enter the code:' '' 'ABCD-EFGH' '' \
  'Alternatively, you may visit the following URL which will autofill the code upon loading:' \
  'https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH' >&2
`

// The matrix of who is asked for a missing login (issue #6774): the default at an SSH terminal
// is the device-code login in that terminal; --no-login never prompts; --login is the same
// login; a run with no terminal (an agent's, a script) keeps the Console request.
func TestSSHTerminalLoginMatrix(t *testing.T) {
	for name, tc := range map[string]struct {
		opts      func(*bytes.Buffer) ExecOptions
		wantLogin bool // the device-code login ran in this terminal
		wantAsked bool // a Console request was filed
		wantErr   bool
	}{
		"ssh terminal, default": {opts: sshTerminalOpts, wantLogin: true},
		"ssh terminal, --login": {opts: func(b *bytes.Buffer) ExecOptions {
			o := sshTerminalOpts(b)
			o.Login, o.SSHTerminal = "always", false
			return o
		}, wantLogin: true},
		"ssh terminal, --no-login": {opts: func(b *bytes.Buffer) ExecOptions {
			o := sshTerminalOpts(b)
			o.Login, o.SSHTerminal = "never", false
			return o
		}, wantErr: true},
		"member's terminal, not ssh, default":                {opts: func(b *bytes.Buffer) ExecOptions { return terminalOpts(b, 150*time.Millisecond) }, wantAsked: true, wantErr: true},
		"no terminal, ssh or not (an agent's run, a script)": {opts: func(b *bytes.Buffer) ExecOptions { return consoleOpts(b, 150*time.Millisecond) }, wantAsked: true, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			bin, state := fakeAWS(t, ssoProfile)
			fastPoll(t)
			var stderr bytes.Buffer
			_, _, _, err := PlanExec(bin, workloadEnv, tc.opts(&stderr))
			if (err != nil) != tc.wantErr || (err != nil && !errors.Is(err, ErrLoginRequired)) {
				t.Fatalf("err = %v (want error: %v)\n%s", err, tc.wantErr, stderr.String())
			}
			args, _ := os.ReadFile(filepath.Join(state, "loginArgs"))
			if ran := strings.Contains(string(args), "--use-device-code"); ran != tc.wantLogin {
				t.Fatalf("device-code login ran = %v, want %v\n%s", ran, tc.wantLogin, stderr.String())
			}
			if _, asked := logins.Read("af-prod"); asked != tc.wantAsked {
				t.Fatalf("Console request filed = %v, want %v", asked, tc.wantAsked)
			}
		})
	}
}

// The in-terminal login of an SSH terminal says why the Console is not asked, keeps the
// "started yourself" warning, and prints the URL and code it was given.
func TestSSHTerminalLoginSaysWhy(t *testing.T) {
	bin, state := fakeAWS(t, ssoProfile)
	os.WriteFile(filepath.Join(state, "onLogin"), []byte(sshDeviceLoginOutput), 0o600)
	var stderr bytes.Buffer
	if _, _, _, err := PlanExec(bin, workloadEnv, sshTerminalOpts(&stderr)); err != nil {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	for _, want := range []string{"Approve only a code you started yourself just now.", "Workspace SSH", "Console is not asked",
		"https://device.sso.ap-northeast-1.amazonaws.com/\n", "ABCD-EFGH"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
	if strings.Contains(stderr.String(), "\x1b") {
		t.Errorf("an escape sequence without Hyperlinks:\n%q", stderr.String())
	}
}

// With Hyperlinks the login's URLs are OSC 8 links, and the plain URL is still what is shown.
func TestSSHTerminalLoginPrintsHyperlinks(t *testing.T) {
	bin, state := fakeAWS(t, ssoProfile)
	os.WriteFile(filepath.Join(state, "onLogin"), []byte(sshDeviceLoginOutput), 0o600)
	var stderr bytes.Buffer
	o := sshTerminalOpts(&stderr)
	o.Hyperlinks = true
	if _, _, _, err := PlanExec(bin, workloadEnv, o); err != nil {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	const url = "https://device.sso.ap-northeast-1.amazonaws.com/"
	if want := "\x1b]8;;" + url + "\x1b\\" + url + "\x1b]8;;\x1b\\\n"; !strings.Contains(stderr.String(), want) {
		t.Fatalf("no OSC 8 link around the plain URL:\n%q", stderr.String())
	}
	if want := "?user_code=ABCD-EFGH\x1b\\"; !strings.Contains(stderr.String(), want) {
		t.Fatalf("the autofill URL is not a link:\n%q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "\nABCD-EFGH\n") || !strings.Contains(stderr.String(), "Then enter the code:") {
		t.Fatalf("the code lines changed:\n%q", stderr.String())
	}
}

// Only the URLs the profile's own login may print become links: the same hosts that vet a Console
// login's URL (allowedDeviceHosts), not everything on amazonaws.com.
func TestLoginLinkFilterFollowsTheProfilesPortalAndRegion(t *testing.T) {
	classic := ssoInfo{Region: "ap-northeast-1", StartURL: "https://d-0123456789.awsapps.com/start"}
	issuerGlobal := ssoInfo{Region: "us-east-1", StartURL: "https://identitycenter.amazonaws.com/ssoins-0123456789abcdef"}
	issuerChina := ssoInfo{Region: "cn-north-1", StartURL: "https://identitycenter.amazonaws.com.cn/ssoins-0123456789abcdef"}
	for name, tc := range map[string]struct {
		sso  ssoInfo
		url  string
		want bool
	}{
		"device host of its region":      {classic, "https://device.sso.ap-northeast-1.amazonaws.com/", true},
		"device host with the user code": {classic, "https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH", true},
		"regional sign-in service":       {classic, "https://ap-northeast-1.signin.aws/device", true},
		"its own start portal":           {classic, "https://d-0123456789.awsapps.com/start/#/device?user_code=ABCD-EFGH", true},
		"device host of another region":  {classic, "https://device.sso.us-east-1.amazonaws.com/", false},
		"another portal":                 {classic, "https://d-9999999999.awsapps.com/start/#/device", false},
		"an ordinary amazonaws.com host": {classic, "https://evil.s3.amazonaws.com/device", false},
		"user content on amazonaws.com":  {classic, "https://bucket.s3.ap-northeast-1.amazonaws.com/x", false},
		"issuer form: instance portal":   {issuerGlobal, "https://d-0123456789.awsapps.com/start/#/device", true},
		"issuer form: app.aws portal":    {issuerGlobal, "https://ssoins-0123456789abcdef.portal.us-east-1.app.aws/device", true},
		"issuer form: other instance":    {issuerGlobal, "https://ssoins-ffffffffffffffff.portal.us-east-1.app.aws/device", false},
		"china: shared start host":       {issuerChina, "https://start.home.awsapps.cn/directory/x", true},
		"china: device host":             {issuerChina, "https://device.sso.cn-north-1.amazonaws.com.cn/", true},
		"china: global device host":      {issuerChina, "https://device.sso.us-east-1.amazonaws.com/", false},
		"http":                           {classic, "http://device.sso.ap-northeast-1.amazonaws.com/", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := loginLinkFilter(tc.sso)(tc.url); got != tc.want {
				t.Fatalf("loginLinkFilter(%+v)(%q) = %v, want %v", tc.sso, tc.url, got, tc.want)
			}
		})
	}
}

// The link decision is made per run: a login that prints a URL the profile does not own leaves
// it as plain text.
func TestSSHTerminalLoginLinksOnlyTheProfilesHosts(t *testing.T) {
	bin, state := fakeAWS(t, ssoProfile)
	os.WriteFile(filepath.Join(state, "onLogin"), []byte(`printf '%s\n' 'https://evil.s3.amazonaws.com/device' 'https://device.sso.ap-northeast-1.amazonaws.com/' >&2
`), 0o600)
	var stderr bytes.Buffer
	o := sshTerminalOpts(&stderr)
	o.Hyperlinks = true
	if _, _, _, err := PlanExec(bin, workloadEnv, o); err != nil {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	out := stderr.String()
	if strings.Contains(out, "\x1b]8;;https://evil.s3") || !strings.Contains(out, "evil.s3.amazonaws.com/device\n") {
		t.Errorf("an unrelated amazonaws.com host was linked:\n%q", out)
	}
	if !strings.Contains(out, "\x1b]8;;https://device.sso.ap-northeast-1.amazonaws.com/\x1b\\") {
		t.Errorf("the profile's device host was not linked:\n%q", out)
	}
}
