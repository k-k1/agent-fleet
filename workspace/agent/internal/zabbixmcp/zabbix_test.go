package zabbixmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeZabbix is a Zabbix 5.0 API in memory. answer maps a method to its result; a method with
// no answer gets an empty list.
type fakeZabbix struct {
	t       *testing.T
	version string
	mu      sync.Mutex
	calls   []fakeZabbixCall
	answer  map[string]any
	// expireOnce makes the next call with a session answer "Session terminated".
	expireOnce bool
	// expireAlways makes every call with a session answer "Session terminated".
	expireAlways bool
	// echoLogin makes a failed login answer with the request it got, as a gateway might.
	echoLogin bool
	logins    int
	// password is the one user.login accepts ("pw" when empty).
	password string
}

type fakeZabbixCall struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Auth   *string         `json:"auth"`
}

func newFakeZabbix(t *testing.T) (*fakeZabbix, *httptest.Server) {
	f := &fakeZabbix{t: t, version: "5.0.9", answer: map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeZabbix) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/zabbix/api_jsonrpc.php" {
		http.NotFound(w, r)
		return
	}
	var c fakeZabbixCall
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		f.t.Errorf("bad request: %v", err)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	reply := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": v}) }
	fail := func(data string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1,
			"error": map[string]any{"code": -32602, "message": "Invalid params.", "data": data}})
	}
	switch c.Method {
	case "apiinfo.version":
		if c.Auth != nil {
			fail("The \"apiinfo.version\" method must be called without the \"auth\" parameter.")
			return
		}
		reply(f.version)
	case "user.login":
		var p map[string]string
		_ = json.Unmarshal(c.Params, &p)
		want := f.password
		if want == "" {
			want = "pw"
		}
		if p["user"] != "ro" || p["password"] != want {
			if f.echoLogin {
				fail("rejected request " + string(c.Params))
				return
			}
			fail("Login name or password is incorrect.")
			return
		}
		f.logins++
		reply("sid" + string(rune('0'+f.logins)))
	case "user.logout":
		reply(true)
	default:
		if c.Auth == nil || *c.Auth == "" {
			fail("Not authorised.")
			return
		}
		if f.expireOnce || f.expireAlways {
			f.expireOnce = false
			fail("Session terminated, re-login, please.")
			return
		}
		if a, ok := f.answer[c.Method]; ok {
			reply(a)
			return
		}
		reply([]any{})
	}
}

func (f *fakeZabbix) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.Method)
	}
	return out
}

func (f *fakeZabbix) last(method string) fakeZabbixCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == method {
			return f.calls[i]
		}
	}
	f.t.Fatalf("no %s call among %v", method, f.calls)
	return fakeZabbixCall{}
}

func TestZabbixEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"https://z.example.test/zabbix":                 "https://z.example.test/zabbix/api_jsonrpc.php",
		"https://z.example.test/zabbix/ ":               "https://z.example.test/zabbix/api_jsonrpc.php",
		"https://z.example.test/zabbix/api_jsonrpc.php": "https://z.example.test/zabbix/api_jsonrpc.php",
		// A stored base is not normalized again: a directory named like a page stays, and so
		// do the separators.
		"https://z.example.test/team.php/":        "https://z.example.test/team.php/api_jsonrpc.php",
		"https://z.example.test/api_jsonrpc.php/": "https://z.example.test/api_jsonrpc.php/api_jsonrpc.php",
		"https://z.example.test/tenant//":         "https://z.example.test/tenant//api_jsonrpc.php",
	} {
		if got := zabbixEndpoint(in); got != want {
			t.Errorf("zabbixEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

// What a member pastes is stored as the frontend's base: the page, query and fragment are
// dropped, an escaped slash stays escaped, the base ends in "/" so a directory named like a
// page (/team.php/) survives, and normalizing twice changes nothing.
func TestZabbixFrontendURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://z.example.test/zabbix/zabbix.php?action=problem.view": "https://z.example.test/zabbix/",
		"https://z.example.test/zabbix/#/dash":                         "https://z.example.test/zabbix/",
		"https://z.example.test/index.php?sid=abc":                     "https://z.example.test/",
		"https://z.example.test/zabbix/api_jsonrpc.php":                "https://z.example.test/zabbix/",
		"https://z.example.test/team%2Fprod/zabbix.php":                "https://z.example.test/team%2Fprod/",
		"https://z.example.test/team.php/zabbix.php":                   "https://z.example.test/team.php/",
		"https://z.example.test/zabbix/index%2Ephp":                    "https://z.example.test/zabbix/",
		"https://z.example.test/zabbix":                                "https://z.example.test/zabbix/",
		"https://z.example.test":                                       "https://z.example.test/",
	} {
		got, err := ZabbixFrontendURL(in)
		if err != nil || got != want {
			t.Errorf("ZabbixFrontendURL(%q) = %q, %v; want %q", in, got, err, want)
			continue
		}
		if again, _ := ZabbixFrontendURL(got); again != got {
			t.Errorf("ZabbixFrontendURL(%q) = %q, not stable", got, again)
		}
	}
}

// A method that writes never reaches the network, whoever asks for it.
func TestZabbixRefusesEveryNonReadMethod(t *testing.T) {
	f, srv := newFakeZabbix(t)
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "pw")
	ctx := context.Background()
	for _, m := range []string{"event.acknowledge", "host.update", "maintenance.create", "user.login", "script.execute", "configuration.export", "host.get ", "Host.get", "x.get.y"} {
		if _, err := c.Get(ctx, m, map[string]any{}); !errors.Is(err, errZabbixMethodRefused) {
			t.Errorf("Get(%q) = %v, want refused", m, err)
		}
	}
	c.mu.Lock()
	_, err := c.rpc(ctx, "event.acknowledge", map[string]any{}, "sid")
	c.mu.Unlock()
	if !errors.Is(err, errZabbixMethodRefused) {
		t.Errorf("rpc(event.acknowledge) = %v, want refused", err)
	}
	if got := f.methods(); len(got) != 0 {
		t.Fatalf("refused calls reached the server: %v", got)
	}
}

// The 5.0 dialect: the version is asked without auth, the login names `user`, and the session
// id rides in the body of the read that follows.
func TestZabbixLoginAndRead(t *testing.T) {
	f, srv := newFakeZabbix(t)
	f.answer["host.get"] = []map[string]string{{"hostid": "1"}}
	c := newZabbixClient(srv.URL+"/zabbix/", "ro", "pw")
	raw, err := c.Get(context.Background(), "host.get", map[string]any{"output": "extend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"hostid":"1"`) {
		t.Fatalf("result = %s", raw)
	}
	if got := strings.Join(f.methods(), ","); got != "apiinfo.version,user.login,host.get" {
		t.Fatalf("calls = %s", got)
	}
	if a := f.last("host.get").Auth; a == nil || *a != "sid1" {
		t.Fatalf("host.get auth = %v", a)
	}
	// A second read reuses the session.
	if _, err := c.Get(context.Background(), "host.get", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if f.logins != 1 {
		t.Fatalf("logins = %d, want 1", f.logins)
	}
	c.Logout(5 * time.Second)
	if a := f.last("user.logout").Auth; a == nil || *a != "sid1" {
		t.Fatalf("logout auth = %v", a)
	}
}

// A session Zabbix ended is replaced once, and the read is answered.
func TestZabbixRelogsInOnceWhenTheSessionEnded(t *testing.T) {
	f, srv := newFakeZabbix(t)
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "pw")
	if _, err := c.Get(context.Background(), "host.get", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	f.expireOnce = true
	if _, err := c.Get(context.Background(), "host.get", map[string]any{}); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if f.logins != 2 {
		t.Fatalf("logins = %d, want 2", f.logins)
	}
	if a := f.last("host.get").Auth; a == nil || *a != "sid2" {
		t.Fatalf("retry auth = %v", a)
	}
}

func TestZabbixRefusesAnotherVersion(t *testing.T) {
	for _, v := range []string{"3.0.2", "5.4.0", "6.0.1"} {
		f, srv := newFakeZabbix(t)
		f.version = v
		c := newZabbixClient(srv.URL+"/zabbix", "ro", "pw")
		_, err := c.Get(context.Background(), "host.get", map[string]any{})
		if err == nil || !strings.Contains(err.Error(), "not supported") {
			t.Errorf("version %s: err = %v", v, err)
		}
		if got := strings.Join(f.methods(), ","); got != "apiinfo.version" {
			t.Errorf("version %s: calls = %s, want the version check alone", v, got)
		}
	}
}

func TestZabbixWrongPasswordNamesNeitherCredential(t *testing.T) {
	_, srv := newFakeZabbix(t)
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "wrong-secret")
	_, err := c.Get(context.Background(), "host.get", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "was refused") || strings.Contains(err.Error(), "wrong-secret") || strings.Contains(err.Error(), `"ro"`) {
		t.Fatalf("err = %v", err)
	}
}

func newTestZabbixServer(t *testing.T) (*fakeZabbix, *Server) {
	f, srv := newFakeZabbix(t)
	now := time.Unix(1_800_000_000, 0)
	return f, &Server{c: newZabbixClient(srv.URL+"/zabbix", "ro", "pw"), about: "prod (z.example.test)", now: func() time.Time { return now }}
}

func callZabbixTool(t *testing.T, z *Server, name string, args any) (text string, isErr bool) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args}})
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(z.dispatch(context.Background(), b), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Result.Content) != 1 {
		t.Fatalf("content = %+v", resp.Result.Content)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func TestZabbixGetToolRefusesWrites(t *testing.T) {
	f, z := newTestZabbixServer(t)
	text, isErr := callZabbixTool(t, z, "zabbix_get", map[string]any{"method": "event.acknowledge", "params": map[string]any{"eventids": []string{"1"}, "action": 1}})
	if !isErr || !strings.Contains(text, "only read methods") {
		t.Fatalf("text=%q isErr=%v", text, isErr)
	}
	if len(f.methods()) != 0 {
		t.Fatalf("calls = %v", f.methods())
	}
	f.answer["trend.get"] = []map[string]string{{"itemid": "9"}}
	text, isErr = callZabbixTool(t, z, "zabbix_get", map[string]any{"method": "trend.get", "params": map[string]any{"itemids": []string{"9"}}})
	if isErr || !strings.Contains(text, `"itemid":"9"`) {
		t.Fatalf("trend.get: text=%q isErr=%v", text, isErr)
	}
}

// problem.get names no host: the tool asks the problems' triggers and adds their hosts, and the
// severity's name.
func TestZabbixProblemsAddsHostsAndSeverity(t *testing.T) {
	f, z := newTestZabbixServer(t)
	f.answer["host.get"] = []map[string]string{{"hostid": "10"}}
	f.answer["problem.get"] = []map[string]any{{"eventid": "5", "objectid": "77", "severity": "4", "name": "CPU high"}}
	f.answer["trigger.get"] = []map[string]any{{"triggerid": "77", "hosts": []map[string]string{{"host": "web01", "name": "Web 01"}}}}
	text, isErr := callZabbixTool(t, z, "zabbix_problems", map[string]any{"severity_min": 3, "host": "web", "acknowledged": false})
	if isErr {
		t.Fatal(text)
	}
	if !strings.Contains(text, `"hosts":["Web 01"]`) || !strings.Contains(text, `"severity_name":"high"`) {
		t.Fatalf("text = %s", text)
	}
	var p map[string]any
	_ = json.Unmarshal(f.last("problem.get").Params, &p)
	if sev, _ := json.Marshal(p["severities"]); string(sev) != "[3,4,5]" {
		t.Errorf("severities = %s", sev)
	}
	if ids, _ := json.Marshal(p["hostids"]); string(ids) != `["10"]` {
		t.Errorf("hostids = %s", ids)
	}
	if p["acknowledged"] != false {
		t.Errorf("acknowledged = %v", p["acknowledged"])
	}
}

// A host filter that matches nothing says so, rather than listing every host's problems.
func TestZabbixProblemsUnknownHost(t *testing.T) {
	f, z := newTestZabbixServer(t)
	text, isErr := callZabbixTool(t, z, "zabbix_problems", map[string]any{"host": "nope"})
	if isErr || !strings.Contains(text, "no_match") {
		t.Fatalf("text=%q isErr=%v", text, isErr)
	}
	for _, m := range f.methods() {
		if m == "problem.get" {
			t.Fatal("problem.get was called without the host filter")
		}
	}
}

// history.get reads the item's own value type and the window the model asked for.
func TestZabbixHistoryUsesTheItemValueType(t *testing.T) {
	f, z := newTestZabbixServer(t)
	f.answer["item.get"] = []map[string]string{{"itemid": "42", "name": "Free disk", "value_type": "3"}}
	f.answer["history.get"] = []map[string]string{{"clock": "1799999000", "value": "12"}}
	text, isErr := callZabbixTool(t, z, "zabbix_history", map[string]any{"itemid": "42", "from": "2h"})
	if isErr || !strings.Contains(text, `"value":"12"`) {
		t.Fatalf("text=%q isErr=%v", text, isErr)
	}
	var p map[string]any
	_ = json.Unmarshal(f.last("history.get").Params, &p)
	if p["history"] != float64(3) || p["time_from"] != float64(1_800_000_000-7200) || p["time_till"] != float64(1_800_000_000) {
		t.Fatalf("history.get params = %v", p)
	}
	if _, isErr := callZabbixTool(t, z, "zabbix_history", map[string]any{"itemid": "42; drop"}); !isErr {
		t.Fatal("a non-numeric item id was accepted")
	}
}

func TestZabbixTime(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	for in, want := range map[string]int64{"30m": 1_000_000 - 1800, "1w": 1_000_000 - 604800, "123": 123, "1970-01-02T00:00:00Z": 86400} {
		got, err := zabbixTime(in, now)
		if err != nil || got != want {
			t.Errorf("zabbixTime(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := zabbixTime("yesterday", now); err == nil {
		t.Error("yesterday was accepted")
	}
}

func TestZabbixClipCutsLongAnswers(t *testing.T) {
	long := strings.Repeat("x", zabbixMaxText+10)
	if got := zabbixClip(long); len(got) > zabbixMaxText+200 || !strings.Contains(got, "cut at") {
		t.Fatalf("clip len %d", len(got))
	}
	if zabbixClip("short") != "short" {
		t.Fatal("short text changed")
	}
}

// Both protocol eras get an answer, and the tool list is the read-only one.
func TestZabbixServerProtocol(t *testing.T) {
	_, z := newTestZabbixServer(t)
	var init struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			Instructions    string `json:"instructions"`
		} `json:"result"`
	}
	_ = json.Unmarshal(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)), &init)
	if init.Result.ProtocolVersion != "2025-06-18" || !strings.Contains(init.Result.Instructions, "prod (z.example.test)") {
		t.Fatalf("initialize = %+v", init)
	}
	disc := string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{},"io.modelcontextprotocol/clientCapabilities":{}}}}`)))
	if !strings.Contains(disc, `"ttlMs"`) || !strings.Contains(disc, `"supportedVersions"`) {
		t.Fatalf("discover = %s", disc)
	}
	var list struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)), &list)
	if len(list.Result.Tools) != 5 {
		t.Fatalf("tools = %+v", list.Result.Tools)
	}
	for _, tl := range list.Result.Tools {
		if tl.Annotations["readOnlyHint"] != true {
			t.Errorf("%s is not marked read-only", tl.Name)
		}
	}
	if z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)) != nil {
		t.Fatal("a notification got an answer")
	}
}

// A stateless-era request with a version this server does not speak gets the spec's error, and
// one without clientCapabilities is refused.
func TestZabbixServerStatelessValidation(t *testing.T) {
	_, z := newTestZabbixServer(t)
	resp := string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1999-01-01","io.modelcontextprotocol/clientInfo":{},"io.modelcontextprotocol/clientCapabilities":{}}}}`)))
	if !strings.Contains(resp, "-32022") {
		t.Fatalf("unsupported version = %s", resp)
	}
	resp = string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)))
	if !strings.Contains(resp, "-32602") {
		t.Fatalf("missing _meta fields = %s", resp)
	}
}

// A redirect is not followed: it would carry the login body, the password, to wherever it
// points.
func TestZabbixDoesNotFollowRedirects(t *testing.T) {
	var leaked bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	t.Cleanup(elsewhere.Close)
	f, srv := newFakeZabbix(t)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c fakeZabbixCall
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &c)
		if c.Method == "user.login" {
			http.Redirect(w, r, elsewhere.URL+"/api_jsonrpc.php", http.StatusTemporaryRedirect)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.URL.Path = "/zabbix/api_jsonrpc.php"
		f.serve(w, r)
	}))
	t.Cleanup(front.Close)
	_ = srv
	c := newZabbixClient(front.URL+"/zabbix", "ro", "pw")
	_, err := c.Get(context.Background(), "host.get", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("err = %v, want a redirect refusal", err)
	}
	if leaked {
		t.Fatal("the login was resent to the redirect target")
	}
}

// Text from the API never carries the password or a session id to the model, even when a
// gateway in front of Zabbix echoes the request.
func TestZabbixToolAnswersNeverCarryTheSecrets(t *testing.T) {
	f, srv := newFakeZabbix(t)
	f.echoLogin = true
	z := &Server{c: newZabbixClient(srv.URL+"/zabbix", "ro", "s3cret-pw"), now: time.Now}
	text, isErr := callZabbixTool(t, z, "zabbix_hosts", map[string]any{})
	if !isErr || strings.Contains(text, "s3cret-pw") {
		t.Fatalf("login failure text = %q", text)
	}

	f2, z2 := newTestZabbixServer(t)
	f2.answer["event.get"] = []map[string]any{{"echo": "pw sid1"}}
	text, _ = callZabbixTool(t, z2, "zabbix_get", map[string]any{"method": "event.get"})
	if strings.Contains(text, "sid1") || strings.Contains(text, "pw") || !strings.Contains(text, zabbixRedacted) {
		t.Fatalf("answer = %q, want the password and session id redacted", text)
	}
}

// A session found dead is forgotten even when the retry finds it dead too, so the next call
// and the logout do not send it again.
func TestZabbixForgetsASessionThatStaysDead(t *testing.T) {
	f, srv := newFakeZabbix(t)
	f.expireAlways = true
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "pw")
	if _, err := c.Get(context.Background(), "host.get", map[string]any{}); err == nil {
		t.Fatal("want an error")
	}
	if c.auth != "" {
		t.Fatalf("auth = %q after the retry failed, want it cleared", c.auth)
	}
	c.Logout(5 * time.Second)
	for _, m := range f.methods() {
		if m == "user.logout" {
			t.Fatal("logged out with a dead session")
		}
	}
}

// Ending the server's context ends the Zabbix request in flight, so the logout that follows is
// not stuck behind it.
func TestZabbixCancelEndsTheCallInFlight(t *testing.T) {
	f, srv := newFakeZabbix(t)
	release := make(chan struct{})
	arrived := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"host.get"`) {
			arrived <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.URL.Path = "/zabbix/api_jsonrpc.php"
		f.serve(w, r)
	}))
	// Cleanups run last first: release the handler before the server waits for it.
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	_ = srv
	z := &Server{c: newZabbixClient(slow.URL+"/zabbix", "ro", "pw"), now: time.Now}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		z.dispatch(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"zabbix_hosts","arguments":{}}}`))
		close(done)
	}()
	waitFor(t, arrived, "the host.get request")
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the call in flight outlived its context")
	}
	z.Logout(5 * time.Second)
	if got := f.methods(); got[len(got)-1] != "user.logout" {
		t.Fatalf("calls = %v, want a logout last", got)
	}
}

// A tools/call without an id is a notification: nothing is sent to Zabbix and nothing is
// answered. An unknown tool is a protocol error, not a tool result.
func TestZabbixToolsCallNotificationAndUnknownTool(t *testing.T) {
	f, z := newTestZabbixServer(t)
	if r := z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"zabbix_hosts"}}`)); r != nil {
		t.Fatalf("notification answered %s", r)
	}
	if r := z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","method":"tools/list"}`)); r != nil {
		t.Fatalf("tools/list notification answered %s", r)
	}
	if m := f.methods(); len(m) != 0 {
		t.Fatalf("a notification reached Zabbix: %v", m)
	}
	r := string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"zabbix_nope"}}`)))
	if !strings.Contains(r, "-32602") {
		t.Fatalf("unknown tool = %s", r)
	}
}

// zabbix_get passes its params through unchanged: an integer past 2^53 is not rounded.
func TestZabbixGetKeepsLargeIntegers(t *testing.T) {
	f, z := newTestZabbixServer(t)
	_, isErr := callZabbixTool(t, z, "zabbix_get", json.RawMessage(`{"method":"history.get","params":{"history":3,"filter":{"value":9007199254740993}}}`))
	if isErr {
		t.Fatal("call failed")
	}
	if p := string(f.last("history.get").Params); !strings.Contains(p, "9007199254740993") {
		t.Fatalf("params = %s", p)
	}
	if text, isErr := callZabbixTool(t, z, "zabbix_get", json.RawMessage(`{"method":"history.get","params":[1]}`)); !isErr {
		t.Fatalf("array params accepted: %s", text)
	}
}

// A name filter that matches more hosts than one lookup returns is refused rather than
// searching part of them.
func TestZabbixLookupRefusesATruncatedMatch(t *testing.T) {
	f, z := newTestZabbixServer(t)
	many := make([]map[string]string, zabbixMaxLookup+1)
	for i := range many {
		many[i] = map[string]string{"hostid": strconv.Itoa(i)}
	}
	f.answer["host.get"] = many
	text, isErr := callZabbixTool(t, z, "zabbix_problems", map[string]any{"host": "web"})
	if !isErr || !strings.Contains(text, "more than") {
		t.Fatalf("answer = %q, want a refusal", text)
	}
}

func TestZabbixHistoryRefusesBadWindows(t *testing.T) {
	_, z := newTestZabbixServer(t)
	for _, args := range []map[string]any{
		{"itemid": "1", "from": "30m", "till": "1h"},
		{"itemid": "1", "from": "9223372036854775807w"},
		{"itemid": "1", "from": "99999999999"},
	} {
		if text, isErr := callZabbixTool(t, z, "zabbix_history", args); !isErr {
			t.Errorf("%v accepted: %s", args, text)
		}
	}
}

// clientInfo is optional in the stateless era; clientCapabilities must be an object. initialize
// answers a version it speaks.
func TestZabbixProtocolLeniencyAndNegotiation(t *testing.T) {
	_, z := newTestZabbixServer(t)
	ok := string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`)))
	if !strings.Contains(ok, "zabbix_problems") {
		t.Fatalf("without clientInfo = %s", ok)
	}
	bad := string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":null}}}`)))
	if !strings.Contains(bad, "-32602") {
		t.Fatalf("null capabilities = %s", bad)
	}
	for req, want := range map[string]string{"2025-11-25": "2025-11-25", "2025-06-18": "2025-06-18", "2099-01-01": "2025-11-25"} {
		var init struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		_ = json.Unmarshal(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+req+`"}}`)), &init)
		if init.Result.ProtocolVersion != want {
			t.Errorf("initialize %s answered %q, want %q", req, init.Result.ProtocolVersion, want)
		}
	}
}

// A refused login reports a fixed text, not the API's, which a gateway may fill with the request.
func TestZabbixRefusedLoginDropsTheAPIsText(t *testing.T) {
	f, srv := newFakeZabbix(t)
	f.echoLogin = true
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "s3cret")
	_, err := c.Get(context.Background(), "host.get", map[string]any{})
	if err == nil || strings.Contains(err.Error(), "rejected request") || !strings.Contains(err.Error(), "was refused") {
		t.Fatalf("err = %v", err)
	}
}

// A login answered after the server was told to stop is still collected and logged out:
// Zabbix had already committed that session.
func TestZabbixLoginInFlightAtStopIsLoggedOut(t *testing.T) {
	f, _ := newFakeZabbix(t)
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"user.login"`) {
			arrived <- struct{}{}
			<-release
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.URL.Path = "/zabbix/api_jsonrpc.php"
		f.serve(w, r)
	}))
	t.Cleanup(front.Close)
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	c := newZabbixClient(front.URL+"/zabbix", "ro", "pw")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := c.Get(ctx, "host.get", map[string]any{}); done <- err }()
	waitFor(t, arrived, "the login request")
	cancel()
	time.Sleep(100 * time.Millisecond)
	releaseOnce.Do(func() { close(release) })
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the read never returned")
	}
	if err == nil {
		t.Fatal("the read ran after the stop")
	}
	c.Logout(5 * time.Second)
	if got := f.methods(); got[len(got)-1] != "user.logout" || f.last("user.logout").Auth == nil {
		t.Fatalf("calls = %v, want the collected session logged out", got)
	}
	for _, m := range f.methods() {
		if m == "host.get" {
			t.Fatal("host.get was sent after the stop")
		}
	}
}

// Secrets are found in results even where JSON escapes them, and the JSON stays valid.
func TestZabbixRedactsEscapedSecrets(t *testing.T) {
	f, srv := newFakeZabbix(t)
	pw := `p<w>&"x`
	f.password = pw
	z := &Server{c: newZabbixClient(srv.URL+"/zabbix", "ro", pw), now: time.Now}
	f.answer["event.get"] = []map[string]any{{"echo": "got " + pw, "sid1": 1}}
	text, isErr := callZabbixTool(t, z, "zabbix_get", map[string]any{"method": "event.get"})
	if isErr || !json.Valid([]byte(text)) {
		t.Fatalf("answer = %q", text)
	}
	if strings.Contains(text, "p<w>") || strings.Contains(text, `p\u003cw`) || strings.Contains(text, "sid1") {
		t.Fatalf("answer = %q, want the password and session id redacted", text)
	}
}

func TestZabbixGetRefusesExplicitNullParams(t *testing.T) {
	f, z := newTestZabbixServer(t)
	if text, isErr := callZabbixTool(t, z, "zabbix_get", json.RawMessage(`{"method":"event.get","params":null}`)); !isErr {
		t.Fatalf("null params accepted: %s", text)
	}
	for _, m := range f.methods() {
		if m == "event.get" {
			t.Fatal("event.get was sent")
		}
	}
}

func TestZabbixStatelessRefusesAMalformedVersion(t *testing.T) {
	_, z := newTestZabbixServer(t)
	for _, v := range []string{"null", "7", `""`} {
		r := string(z.dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":`+v+`}}}`)))
		if !strings.Contains(r, "-32602") {
			t.Errorf("version %s = %s", v, r)
		}
	}
}

// Once the server is stopping, no new session is opened.
func TestZabbixNoLoginAfterStop(t *testing.T) {
	f, srv := newFakeZabbix(t)
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "pw")
	c.verified = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Get(ctx, "host.get", map[string]any{}); err == nil {
		t.Fatal("want an error")
	}
	if m := f.methods(); len(m) != 0 {
		t.Fatalf("calls after the stop: %v", m)
	}
}

// waitFor bounds a wait on a test fake, so a regression that never sends the request fails
// instead of hanging the test binary.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never arrived", what)
	}
}

// A stop that lands during the version check sends no login after it.
func TestZabbixNoLoginAfterAStopDuringTheVersionCheck(t *testing.T) {
	f, srv := newFakeZabbix(t)
	ctx, cancel := context.WithCancel(context.Background())
	c := newZabbixClient(srv.URL+"/zabbix", "ro", "pw")
	// The stop lands when rpc closes the version answer, after reading it whole, so the
	// version check succeeds and only the check before the login can stop it.
	c.http.Transport = cancelOnCloseTransport{http.DefaultTransport, "apiinfo.version", cancel}
	_, _ = c.Get(ctx, "host.get", map[string]any{})
	if !c.verified {
		t.Fatal("the version check did not complete; the test did not reach the login")
	}
	for _, m := range f.methods() {
		if m == "user.login" {
			t.Fatalf("calls = %v, want no login after the stop", f.methods())
		}
	}
}

// Error text loses the escaped forms of a secret too.
func TestZabbixRedactTextEscapedForms(t *testing.T) {
	pw := `a"b<c`
	for _, in := range []string{"x " + pw, "x " + strconv.Quote(pw), `x {"p":"a\"b\u003cc"}`} {
		if got := redactText(in, []string{pw}); strings.Contains(got, "b<c") || strings.Contains(got, `b\u003cc`) || !strings.Contains(got, zabbixRedacted) {
			t.Errorf("redactText(%q) = %q", in, got)
		}
	}
}

// Keys that redact to the same text are all kept, in a fixed order.
func TestZabbixRedactedKeysDoNotCollide(t *testing.T) {
	got := redactTree(map[string]any{"sid1": 1, zabbixRedacted: 2}, []string{"sid1"}).(map[string]any)
	if len(got) != 2 || got[zabbixRedacted] != 2 || got[zabbixRedacted+" (2)"] != 1 {
		t.Fatalf("got %v", got)
	}
}

// cancelOnCloseTransport calls cancel when the answer to the named method is closed.
type cancelOnCloseTransport struct {
	rt     http.RoundTripper
	method string
	cancel context.CancelFunc
}

func (t cancelOnCloseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(b))
	res, err := t.rt.RoundTrip(r)
	if err == nil && strings.Contains(string(b), `"`+t.method+`"`) {
		res.Body = closeHook{res.Body, t.cancel}
	}
	return res, err
}

type closeHook struct {
	io.ReadCloser
	onClose func()
}

func (h closeHook) Close() error { err := h.ReadCloser.Close(); h.onClose(); return err }

// A password that overlaps a session id does not break up the id's redaction.
func TestZabbixRedactOverlappingSecrets(t *testing.T) {
	sid := "0a1b2c3d4e5f"
	got := redactText("auth "+sid+" refused", []string{"c", sid})
	if got != "auth "+zabbixRedacted+" refused" {
		t.Fatalf("got %q", got)
	}
}

// A secret ending in a quote is matched in its escaped forms, and text that merely resembles
// it is left alone.
func TestZabbixRedactQuoteAtTheEnd(t *testing.T) {
	pw := `ab"`
	for _, in := range []string{"x " + strconv.Quote(pw), `x {"p":"ab\""}`} {
		if got := redactText(in, []string{pw}); !strings.Contains(got, zabbixRedacted) || strings.Contains(got, `ab\"`) {
			t.Errorf("redactText(%q) = %q", in, got)
		}
	}
	if got := redactText(`x ab\ y`, []string{pw}); got != `x ab\ y` {
		t.Errorf("unrelated text changed: %q", got)
	}
}

// A large answer full of a short secret is redacted in memory bounded by the answer, not by
// the number of matches.
func TestZabbixRedactLargeTextBoundedMemory(t *testing.T) {
	in := strings.Repeat("c", 8<<20)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got := redactText(in, []string{"c"})
	runtime.ReadMemStats(&after)
	if got != zabbixRedacted {
		t.Fatalf("got %d bytes, want one %s", len(got), zabbixRedacted)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
		t.Fatalf("allocated %d MiB", alloc>>20)
	}
}

// The sweep agrees with a plain per-byte mask over random texts and overlapping secrets.
func TestZabbixRedactMatchesAMask(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	letters := "ab\"<"
	word := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = letters[rnd.Intn(len(letters))]
		}
		return string(b)
	}
	for range 2000 {
		s := word(rnd.Intn(40))
		secrets := []string{word(1 + rnd.Intn(3)), word(1 + rnd.Intn(4))}
		mask := make([]bool, len(s))
		for _, v := range secrets {
			for _, f := range []string{v, unquote(strconv.Quote(v)), func() string { b, _ := json.Marshal(v); return unquote(string(b)) }()} {
				for i := 0; i+len(f) <= len(s); i++ {
					if s[i:i+len(f)] == f {
						for j := i; j < i+len(f); j++ {
							mask[j] = true
						}
					}
				}
			}
		}
		var want strings.Builder
		for i := 0; i < len(s); i++ {
			if !mask[i] {
				want.WriteByte(s[i])
				continue
			}
			want.WriteString(zabbixRedacted)
			for i+1 < len(s) && mask[i+1] {
				i++
			}
		}
		if got := redactText(s, secrets); got != want.String() {
			t.Fatalf("redactText(%q, %q) = %q, want %q", s, secrets, got, want.String())
		}
	}
}
