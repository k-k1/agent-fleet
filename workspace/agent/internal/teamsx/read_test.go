package teamsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	testDirectory = "2432b57b-0abd-43db-aa7b-16eadd115d34"
	testTeam      = "fbe2bf47-16c8-47cf-b4a5-4b9b187c508b"
	testChannel   = "19:4a95f7d8db4c4e7fae857bcebe0623e6@thread.tacv2"
	testMessages  = "/v1.0/teams/" + testTeam + "/channels/" + testChannel + "/messages"
)

// fakeGraph answers each path from routes and records what was asked.
type fakeGraph struct {
	// answering is held while a request is answered. A test needs it where the answer was cut off, because
	// then nothing else orders the handler before the test.
	answering sync.Mutex
	url       string
	asked     []string
	routes    map[string]http.HandlerFunc
	bridge    *bridge
}

func newFakeGraph(t *testing.T) *fakeGraph {
	t.Helper()
	f := &fakeGraph{routes: map[string]http.HandlerFunc{}, bridge: setup(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.answering.Lock()
		defer f.answering.Unlock()
		f.asked = append(f.asked, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer synthetic-access" {
			t.Errorf("%s carries no member token", r.URL.Path)
		}
		if h := f.routes[r.URL.Path]; h != nil {
			h(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"NotFound","message":"private detail"}}`))
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	old := graphBase
	graphBase = srv.URL + "/v1.0"
	t.Cleanup(func() { graphBase = old })
	update(t, func(s *secrets.Data) {
		s.Teams = &secrets.TeamsGrant{SignInID: "s", ClientID: "c", DirectoryID: testDirectory, ObjectID: "o",
			AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	})
	return f
}

func (f *fakeGraph) json(path string, v any) {
	f.routes[path] = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
}

// msg is a message sent n minutes into the thread.
func msg(id string, n int, parent, text string) map[string]any {
	m := map[string]any{"id": id, "messageType": "message", "webUrl": "https://teams.microsoft.com/l/message/c/" + id + "?groupId=g&tenantId=t",
		"createdDateTime": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute).Format("2006-01-02T15:04:05.000Z"),
		"from":            map[string]any{"user": map[string]any{"displayName": "Alice"}},
		"body":            map[string]any{"contentType": "html", "content": text}}
	if parent != "" {
		m["replyToId"] = parent
	}
	return m
}

// replies serves the replies of root 100 newest first, two to a page.
func (f *fakeGraph) replies(ms ...map[string]any) {
	slices.Reverse(ms)
	path := testMessages + "/100/replies"
	f.routes[path] = func(w http.ResponseWriter, r *http.Request) {
		at := 0
		_, _ = fmt.Sscan(r.URL.Query().Get("$skiptoken"), &at)
		end := min(at+2, len(ms))
		out := map[string]any{"value": ms[at:end]}
		if end < len(ms) {
			out["@odata.nextLink"] = fmt.Sprintf("%s%s?$skiptoken=%d", f.url, strings.Replace(path, ":", "%3a", 1), end)
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

func ask(t *testing.T, h http.HandlerFunc, q url.Values, out any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodGet, "/?"+q.Encode(), nil))
	if strings.Contains(w.Body.String(), "synthetic-") {
		t.Fatalf("the answer carries a token: %s", w.Body.String())
	}
	if out != nil {
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func refused(t *testing.T, h http.HandlerFunc, q url.Values, code, text string) {
	t.Helper()
	w := ask(t, h, q, nil)
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), `"`+code+`"`) || !strings.Contains(w.Body.String(), text) {
		t.Errorf("want %s %q, got %d %s", code, text, w.Code, w.Body.String())
	}
}

func link(message, query string) string {
	return "https://teams.microsoft.com/l/message/" + url.PathEscape(testChannel) + "/" + message + "?groupId=" + testTeam + query
}

func ids(ms []messageOut) string {
	var s []string
	for _, m := range ms {
		s = append(s, m.ID)
	}
	return strings.Join(s, " ")
}

func TestThreadHoldsEveryPageInOrderOfTime(t *testing.T) {
	f := newFakeGraph(t)
	f.json(testMessages+"/100", msg("100", 0, "", "<p>Deploy?</p>"))
	f.replies(msg("101", 1, "100", "yes"), msg("102", 2, "100", "wait"), msg("103", 3, "100", "no"), msg("104", 4, "100", "rolled back"), msg("105", 5, "100", "ok"))
	var out threadOut
	w := ask(t, HandleThread, url.Values{"link": {link("103", "&tenantId="+testDirectory+"&parentMessageId=100&createdTime=103")}}, &out)
	if out.Root.ID != "100" || out.Root.Text != "Deploy?" || ids(out.Replies) != "101 102 103 104 105" || !out.Complete || out.RepliesRead != 5 || out.Linked != "103" || out.Missing != "" {
		t.Errorf("thread = %+v", out)
	}
	if !strings.Contains(w.Body.String(), "?groupId=g&tenantId=t") {
		t.Error("an & of a link reached the model escaped")
	}
	for _, a := range f.asked {
		if !strings.HasPrefix(a, "GET "+testMessages) {
			t.Errorf("asked %s", a)
		}
	}
}

func TestThreadSaysWhatIsMissing(t *testing.T) {
	f := newFakeGraph(t)
	f.json(testMessages+"/100", msg("100", 0, "", "root"))
	q := url.Values{"team": {testTeam}, "channel": {testChannel}, "message": {"100"}}

	// Too large for one answer: the rest is read on from nextReply, and no reply falls between.
	big := strings.Repeat("a", 29_000)
	var ms []map[string]any
	for i := 1; i <= 8; i++ {
		ms = append(ms, msg(fmt.Sprint(100+i), i, "100", big))
	}
	f.replies(ms...)
	var got []messageOut
	for after, first := "", true; first || after != ""; first = false {
		var out threadOut
		q.Set("after", after)
		ask(t, HandleThread, q, &out)
		if out.Complete || out.End != (out.NextAfter == "") || (out.NextAfter != "") != strings.Contains(out.Missing, "with after") {
			t.Fatalf("part after %q: complete=%v next=%q missing=%q", after, out.Complete, out.NextAfter, out.Missing)
		}
		got = append(got, out.Replies...)
		after = out.NextAfter
	}
	if ids(got) != "101 102 103 104 105 106 107 108" {
		t.Errorf("the parts hold %s", ids(got))
	}
	// A linked reply the size limit leaves out is given on its own.
	var cut threadOut
	ask(t, HandleThread, url.Values{"link": {link("108", "&parentMessageId=100")}}, &cut)
	if cut.LinkedMessage == nil || cut.LinkedMessage.ID != "108" || cut.NextAfter == "" {
		t.Errorf("the linked reply of a large thread: %+v next=%q", cut.LinkedMessage != nil, cut.NextAfter)
	}
	q.Set("after", "999")
	refused(t, HandleThread, q, "teams_bad_request", "again without after")
	q.Del("after")

	// A page that fails: what was read is given, and marked.
	f.routes[testMessages+"/100/replies"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("$skiptoken") != "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{msg("108", 8, "100", "latest")}, "@odata.nextLink": f.url + "/v1.0/x?$skiptoken=1"})
	}
	f.routes["/v1.0/x"] = f.routes[testMessages+"/100/replies"]
	var out threadOut
	ask(t, HandleThread, q, &out)
	if out.Complete || ids(out.Replies) != "108" || !strings.Contains(out.Missing, "Not every reply") {
		t.Errorf("cut thread = %+v", out)
	}

	// Both at once: reading on would step over the older replies that failed, so it is not offered.
	first := []any{}
	for _, m := range ms {
		first = append(first, m)
	}
	f.routes[testMessages+"/100/replies"] = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"value": first, "@odata.nextLink": f.url + "/v1.0/gone"})
	}
	out = threadOut{}
	ask(t, HandleThread, q, &out)
	if out.Complete || out.NextAfter != "" || !strings.Contains(out.Missing, "again without after") {
		t.Errorf("cut and large thread: complete=%v next=%q missing=%q", out.Complete, out.NextAfter, out.Missing)
	}

	// The linked reply is given though the pages did not reach it, and its loss is not the thread's.
	link := url.Values{"link": {link("50", "&parentMessageId=100")}}
	f.routes[testMessages+"/100/replies"] = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{msg("108", 8, "100", "latest")}, "@odata.nextLink": f.url + "/v1.0/gone"})
	}
	f.json(testMessages+"/100/replies/50", msg("50", 1, "100", "linked"))
	out = threadOut{}
	ask(t, HandleThread, link, &out)
	if ids(out.Replies) != "108" || out.LinkedMessage == nil || out.LinkedMessage.Text != "linked" || out.Complete || out.End {
		t.Errorf("with the linked reply = %+v", out)
	}
	f.routes[testMessages+"/100/replies/50"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	out = threadOut{}
	ask(t, HandleThread, link, &out)
	if ids(out.Replies) != "108" || out.Complete {
		t.Errorf("without the linked reply = %+v", out)
	}
	delete(f.routes, testMessages+"/100/replies/50")
	refused(t, HandleThread, link, "teams_bad_request", "not in the thread")
}

// An edit moves a reply to the front, so the page after it repeats one reply and hides another.
func TestAThreadThatMovesIsReadAgain(t *testing.T) {
	f := newFakeGraph(t)
	f.json(testMessages+"/100", msg("100", 0, "", "root"))
	r := func(n int) any { return msg(fmt.Sprint(100+n), n, "100", "r") }
	reads, settles := 0, true
	f.routes[testMessages+"/100/replies"] = func(w http.ResponseWriter, req *http.Request) {
		out := map[string]any{}
		if req.URL.Query().Get("$skiptoken") != "" {
			out["value"] = []any{r(3), r(1)}
			if reads > 1 && settles {
				out["value"] = []any{r(2), r(1)}
			}
		} else {
			reads++
			out["value"], out["@odata.nextLink"] = []any{r(4), r(3)}, f.url+testMessages+"/100/replies?$skiptoken=2"
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	q := url.Values{"team": {testTeam}, "channel": {testChannel}, "message": {"100"}}
	var out threadOut
	ask(t, HandleThread, q, &out)
	if ids(out.Replies) != "101 102 103 104" || !out.Complete || reads != 2 {
		t.Errorf("after %d reads: %+v", reads, out)
	}
	reads, settles, out = 0, false, threadOut{}
	ask(t, HandleThread, q, &out)
	if out.Complete || reads != 2 || !strings.Contains(out.Missing, "changed while") {
		t.Errorf("a thread that keeps moving, after %d reads: %+v", reads, out)
	}

	// The second read fails at once: the first one's replies are kept.
	moving := f.routes[testMessages+"/100/replies"]
	f.routes[testMessages+"/100/replies"] = func(w http.ResponseWriter, req *http.Request) {
		if reads == 1 && req.URL.Query().Get("$skiptoken") == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		moving(w, req)
	}
	reads, out = 0, threadOut{}
	ask(t, HandleThread, q, &out)
	if ids(out.Replies) != "101 103 104" || out.Complete {
		t.Errorf("a failed second read = %+v", out)
	}
}

func TestCardText(t *testing.T) {
	for in, want := range map[string]string{
		`{"body":[{"type":"TextBlock","text":"- one\n- two <3"}]}`:                                "- one\n- two <3",
		`{"body":[{"type":"CodeBlock","codeSnippet":"if x {\n  y\n}"}]}`:                          "if x {\n  y\n}",
		`{"body":[{"type":"CodeBlock","codeSnippet":"<div>Healthy</div>"}]}`:                      "<div>Healthy</div>",
		`{"body":[{"type":"RichTextBlock","inlines":["plain",{"type":"TextRun","text":"run"}]}]}`: "plain\nrun",
		`{"title":"T","text":"a<br>b","sections":[{"facts":[{"name":"k","value":"v"}]}]}`:         "T\na\nb\nk: v",
		`not json`: "",
	} {
		if got := cardText(in); got != want {
			t.Errorf("cardText(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestLinksAreReadAsData(t *testing.T) {
	f := newFakeGraph(t)
	chat := url.PathEscape(`{"contextType":"chat"}`)
	for name, c := range map[string]struct{ link, text string }{
		"group chat":        {"https://teams.microsoft.com/l/message/19%3Aabc%40thread.v2/100?context=" + chat, "chat"},
		"one-to-one chat":   {"https://teams.microsoft.com/l/message/19%3Aa_b%40unq.gbl.spaces/100", "chat"},
		"chat context":      {link("100", "&context="+chat), "chat"},
		"another directory": {link("100", "&tenantId=00000000-0000-0000-0000-000000000000"), "another Microsoft organization"},
		"two teams":         {link("100", "&groupId="+testTeam), "more than once"},
		"no team":           {"https://teams.microsoft.com/l/message/" + url.PathEscape(testChannel) + "/100", "groupId"},
		"http":              {strings.Replace(link("100", ""), "https", "http", 1), "not a link"},
		"another host":      {strings.Replace(link("100", ""), "teams.microsoft.com", "teams.microsoft.com.example.com", 1), "not a link"},
		"user info":         {strings.Replace(link("100", ""), "teams.", "teams.microsoft.com@evil.", 1), "not a link"},
		"path in a message": {link("100%2F..%2F..", ""), "not a link"},
		"odd team":          {strings.Replace(link("100", ""), testTeam, "x%2Fy", 1), "not a link"},
		"channel link":      {"https://teams.microsoft.com/l/channel/" + url.PathEscape(testChannel) + "/General?groupId=" + testTeam, "not a link"},
	} {
		t.Run(name, func(t *testing.T) {
			refused(t, HandleThread, url.Values{"link": {c.link}}, "teams_bad_request", c.text)
		})
	}
	for _, q := range []url.Values{
		{"team": {"x"}, "channel": {testChannel}, "message": {"1"}},
		{"team": {testTeam}, "channel": {"19:abc@thread.v2"}, "message": {"1"}},
		{"team": {testTeam}, "channel": {testChannel}, "message": {"1/../2"}},
		{"link": {link("100", "")}, "team": {testTeam}},
		{},
	} {
		refused(t, HandleThread, q, "teams_bad_request", "")
	}
	refused(t, HandleChannels, url.Values{"team": {"../me/chats"}}, "teams_bad_request", "list_teams")
	refused(t, HandleMessages, url.Values{"team": {testTeam}, "channel": {testChannel}, "limit": {"201"}}, "teams_bad_request", "1 to 200")
	if len(f.asked) != 0 {
		t.Errorf("Microsoft was asked: %v", f.asked)
	}
}

func TestALinkHasToFitItsThread(t *testing.T) {
	f := newFakeGraph(t)
	f.json(testMessages+"/100", msg("100", 0, "", "root"))
	f.json(testMessages+"/101", msg("101", 1, "100", "a reply"))
	f.replies(msg("101", 1, "100", "a reply"))
	refused(t, HandleThread, url.Values{"link": {link("999", "&parentMessageId=100")}}, "teams_bad_request", "not in the thread")
	refused(t, HandleThread, url.Values{"link": {link("100", "&parentMessageId=101")}}, "teams_bad_request", "itself a reply")
	var out threadOut
	ask(t, HandleThread, url.Values{"link": {link("101", "")}}, &out)
	if out.Root.ID != "100" || out.Linked != "101" || !out.Complete {
		t.Errorf("a reply's link without its parent = %+v", out)
	}
}

func TestTheTokenStaysOnGraph(t *testing.T) {
	f := newFakeGraph(t)
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	t.Cleanup(other.Close)
	for _, next := range []string{other.URL + "/v1.0/me/joinedTeams?$skiptoken=1", f.url + "/beta/me/chats"} {
		f.json("/v1.0/me/joinedTeams", map[string]any{"value": []any{map[string]any{"id": testTeam, "displayName": "T"}}, "@odata.nextLink": next})
		refused(t, HandleTeams, nil, "teams_failed", "next page")
	}
	f.routes["/v1.0/me/joinedTeams"] = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }
	refused(t, HandleTeams, nil, "teams_unreachable", "")
	if reached || slices.Contains(f.asked, "GET /beta/me/chats") {
		t.Error("the token left the API")
	}
}

func TestThrottlingIsWaitedOutWithinTheBudget(t *testing.T) {
	f := newFakeGraph(t)
	n := 0
	f.routes["/v1.0/me/joinedTeams"] = func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"value":[{"id":"a","displayName":"T"}]}`))
	}
	var out teamsOut
	ask(t, HandleTeams, nil, &out)
	if n != 2 || len(out.Teams) != 1 || out.Teams[0].Name != "T" {
		t.Errorf("after %d requests: %+v", n, out)
	}
	f.routes["/v1.0/me/joinedTeams"] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	start := time.Now()
	refused(t, HandleTeams, nil, "teams_busy", "Try again")
	if time.Since(start) > 5*time.Second {
		t.Error("a wait longer than the budget was begun")
	}
}

func TestRefusalsAreTold(t *testing.T) {
	f := newFakeGraph(t)
	refused(t, HandleTeams, nil, "teams_not_found", "found no such")
	f.routes["/v1.0/me/joinedTeams"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"Authorization_RequestDenied","message":"private detail"}}`))
	}
	refused(t, HandleTeams, nil, "teams_forbidden", "Authorization_RequestDenied")
	graphBase = "http://127.0.0.1:1/v1.0"
	refused(t, HandleTeams, nil, "teams_unreachable", "graph.microsoft.com")
	update(t, func(s *secrets.Data) { s.Teams = nil })
	refused(t, HandleTeams, nil, "teams_not_connected", "not connected")
	if d := describe(context.DeadlineExceeded); d.code != "teams_timeout" {
		t.Errorf("timeout = %+v", d)
	}
	if d := describe(errors.New("x")); d.code != "teams_failed" {
		t.Errorf("other = %+v", d)
	}
}

func TestMessagesShowWhatWasWritten(t *testing.T) {
	f := newFakeGraph(t)
	card := msg("3", 3, "", `<attachment id="a"></attachment>`)
	card["from"] = map[string]any{"application": map[string]any{"displayName": "Alerts"}}
	card["attachments"] = []any{
		map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": `{"type":"AdaptiveCard","body":[{"type":"TextBlock","text":"CPU high"},{"type":"FactSet","facts":[{"title":"Host","value":"web-1"}]}]}`},
		map[string]any{"contentType": "reference", "name": "plan.docx", "contentUrl": "https://files.example.com/plan.docx"},
	}
	gone := msg("2", 2, "", "secret plan")
	gone["deletedDateTime"] = "2026-01-01T01:00:00Z"
	event := map[string]any{"id": "1", "messageType": "unknownFutureValue", "createdDateTime": "2026-01-01T00:01:00Z", "from": nil, "body": map[string]any{"contentType": "html", "content": "<systemEventMessage/>"}}
	f.json(testMessages, map[string]any{"value": []any{card, card, gone, event}})
	var out messagesOut
	ask(t, HandleMessages, url.Values{"team": {testTeam}, "channel": {testChannel}}, &out)
	if ids(out.Messages) != "3 2 1" {
		t.Fatalf("messages = %+v", out.Messages)
	}
	c, d, e := out.Messages[0], out.Messages[1], out.Messages[2]
	if c.From != "Alerts" || !c.App || c.Text != "[card] CPU high\nHost: web-1" || len(c.Files) != 1 || c.Files[0].Name != "plan.docx" {
		t.Errorf("card = %+v", c)
	}
	if !d.Deleted || d.Text != "" || !e.Event || e.Text != "" {
		t.Errorf("deleted = %+v, event = %+v", d, e)
	}
}

func TestHTMLText(t *testing.T) {
	for in, want := range map[string]string{
		"<p>Hello&nbsp;<at id=\"0\">Jane</at></p><p>two<br>three</p>":               "Hello @Jane\ntwo\nthree",
		"<ul><li>a</li>\n<li><strong>b</strong> c</li></ul>":                        "- a\n- b c",
		`see <a href="https://example.com/x?a=1&amp;b=2">the page</a> now`:          "see the page (https://example.com/x?a=1&b=2) now",
		`<a href="https://example.com/">https://example.com/</a>`:                   "https://example.com/",
		"<pre>if x {\n  y\n}</pre>done":                                             "if x {\n  y\n}\ndone",
		`<emoji alt="👍"></emoji> <img alt="chart" src="https://x/">`:                "👍 [image: chart]",
		"<script>alert(1)</script><style>p{}</style>1 &lt; 2":                       "1 < 2",
		"<table><tr><td>a</td><td>b</td></tr><tr><td>c</td><td>d</td></tr></table>": "a | b | \nc | d |",
	} {
		if got := htmlText(in); got != want {
			t.Errorf("htmlText(%q) = %q, want %q", in, got, want)
		}
	}
}
