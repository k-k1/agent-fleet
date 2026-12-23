package teamsx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	postingOn = `{"clientId":"c","directoryId":"` + testDirectory + `","post":true}`
	newPost   = `{"tool":"post_message","team":"` + testTeam + `","channel":"` + testChannel + `","subject":"Nightly","text":"All good <at>x</at>"}`
	aReply    = `{"tool":"reply_to_thread","team":"` + testTeam + `","channel":"` + testChannel + `","message":"101","text":"Done"}`
)

// poster is a tenant that allows posting, with a member who answers each card with end.
type poster struct {
	*fakeGraph
	end    mcpreg.HoldEnd
	cards  []mcpreg.HeldPost
	args   []string
	mu     sync.Mutex
	sent   []string
	status int
	// asked runs while the card waits.
	asked func()
	// sending runs while Graph has the post and has not answered.
	sending func()
}

func newPoster(t *testing.T) *poster {
	t.Helper()
	p := &poster{fakeGraph: newFakeGraph(t), status: http.StatusCreated}
	p.bridge.app = postingOn
	update(t, func(s *secrets.Data) {
		s.Teams.Scope = "ChannelMessage.Read.All ChannelMessage.Send"
		s.Teams.Name, s.Teams.Username = "Megan", "megan@contoso.example"
	})
	p.json("/v1.0/teams/"+testTeam, map[string]any{"displayName": "Ops"})
	p.json("/v1.0/teams/"+testTeam+"/channels/"+testChannel, map[string]any{"displayName": "General", "membershipType": "shared"})
	p.json(testMessages+"/100", msg("100", 0, "", "Deploy <b>now</b>?"))
	p.json(testMessages+"/101", msg("101", 1, "100", "yes"))
	send := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		rs, _ := readRecords()
		if len(rs) == 0 || rs[len(rs)-1].State != postOpen {
			t.Errorf("sent without an open record: %+v", rs)
		}
		p.mu.Lock()
		p.sent = append(p.sent, r.URL.Path+" "+string(b))
		p.mu.Unlock()
		if p.sending != nil {
			p.sending()
		}
		if p.status == http.StatusFound {
			w.Header().Set("Location", r.URL.Path)
		}
		if p.status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(p.status)
		_, _ = w.Write([]byte(`{"id":"900","webUrl":"https://teams.microsoft.com/l/message/c/900","error":{"code":"Forbidden","message":"private detail"}}`))
	}
	p.routes[testMessages] = send
	p.routes[testMessages+"/100/replies"] = send
	old := holdPost
	holdPost = func(_ *http.Request, s mcpreg.ServerDef, tool string, args json.RawMessage, post mcpreg.HeldPost) (mcpreg.HoldEnd, mcpreg.PendingElicitation, error) {
		p.cards = append(p.cards, post)
		p.args = append(p.args, string(args))
		if p.asked != nil {
			p.asked()
		}
		return p.end, mcpreg.PendingElicitation{ID: fmt.Sprintf("e%d", len(p.cards))}, nil
	}
	t.Cleanup(func() { holdPost = old })
	return p
}

func (p *poster) post(body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	HandlePost(w, httptest.NewRequest(http.MethodPost, "/connections/teams/post", strings.NewReader(body)))
	return w
}

func (p *poster) want(t *testing.T, body, code string, sent int) {
	t.Helper()
	w := p.post(body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !strings.Contains(w.Body.String(), `"`+code+`"`) || len(p.sent) != sent || strings.Contains(w.Body.String(), "private detail") {
		t.Errorf("want %s with %d sent, got %d %s with %v", code, sent, w.Code, w.Body.String(), p.sent)
	}
}

func states(t *testing.T) string {
	t.Helper()
	rs, err := readRecords()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		out = append(out, r.State)
	}
	return strings.Join(out, " ")
}

func TestAnApprovedPostIsSentAsShown(t *testing.T) {
	p := newPoster(t)
	if w := p.post(newPost); w.Code != 200 || !strings.Contains(w.Body.String(), `"posted":true,"id":"900"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	want := mcpreg.HeldPost{TeamID: testTeam, ChannelID: testChannel, Team: "Ops", Channel: "General", Shared: true,
		Account: "Megan (megan@contoso.example)", Subject: "Nightly", Text: "All good <at>x</at>",
		HTML: "<p>All good &lt;at&gt;x&lt;/at&gt;</p>"}
	if !reflect.DeepEqual(p.cards[0], want) {
		t.Errorf("card %+v", p.cards[0])
	}
	if w := p.post(aReply); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if c := p.cards[1]; c.RootID != "100" || c.RootFrom != "Alice" || c.RootText != "Deploy now?" {
		t.Errorf("reply card %+v", c)
	}
	if got := strings.Join(p.sent, "\n"); got != testMessages+` {"subject":"Nightly","body":{"contentType":"html","content":"\u003cp\u003eAll good \u0026lt;at\u0026gt;x\u0026lt;/at\u0026gt;\u003c/p\u003e"}}`+"\n"+
		testMessages+`/100/replies {"body":{"contentType":"html","content":"\u003cp\u003eDone\u003c/p\u003e"}}` {
		t.Errorf("sent %s", got)
	}
	b, _ := os.ReadFile(recordPath())
	if s := string(b); strings.Contains(s, "All good") || strings.Contains(s, "Nightly") || strings.Contains(s, "synthetic") || !strings.Contains(s, `"messageId":"900"`) {
		t.Errorf("record %s", s)
	}
	if got := states(t); got != "sent sent" {
		t.Errorf("states %q", got)
	}
}

func TestNothingIsSentWithoutAnApproval(t *testing.T) {
	p := newPoster(t)
	for end, code := range map[mcpreg.HoldEnd]string{mcpreg.HoldDeclined: "teams_post_declined", mcpreg.HoldTimedOut: "teams_post_unanswered",
		mcpreg.HoldGone: "teams_post_cancelled", mcpreg.HoldClosed: "teams_post_closed"} {
		p.end = end
		p.want(t, newPost, code, 0)
	}
	if got := states(t); got != "" {
		t.Errorf("records %q", got)
	}
}

// What was true when the card was shown is checked again before the send.
func TestAnApprovalDoesNotOutliveWhatItWasGivenFor(t *testing.T) {
	p := newPoster(t)
	p.asked = func() { p.bridge.app = strings.Replace(postingOn, "true", "false", 1) }
	p.want(t, newPost, "teams_posting_off", 0)
	p.bridge.app = postingOn
	p.asked = func() { p.bridge.app = strings.Replace(postingOn, `"c"`, `"other"`, 1) }
	p.want(t, newPost, "teams_not_connected", 0)
	p.bridge.app = postingOn
	p.asked = func() { update(t, func(s *secrets.Data) { s.Teams.SignInID = "another" }) }
	p.want(t, newPost, "teams_post_closed", 0)
	p.asked = func() { update(t, func(s *secrets.Data) { s.Teams = nil }) }
	p.want(t, newPost, "teams_not_connected", 0)
}

func TestNobodyIsAskedAboutAPostThatCannotBe(t *testing.T) {
	p := newPoster(t)
	at := `"team":"` + testTeam + `","channel":"` + testChannel + `"`
	for _, body := range []string{
		`{"tool":"post_message",` + at + `,"text":" "}`,
		`{"tool":"post_message",` + at + `,"message":"100","text":"x"}`,
		`{"tool":"post_message","team":"me","channel":"c","text":"x"}`,
		`{"tool":"reply_to_thread",` + at + `,"text":"x"}`,
		`{"tool":"reply_to_thread",` + at + `,"message":"100","subject":"s","text":"x"}`,
		`{"tool":"list_teams",` + at + `,"text":"x"}`,
		`{"tool":"post_message",` + at + `,"text":"a\u001b[2Jb"}`,
		`{"tool":"post_message",` + at + `,"subject":"a\nb","text":"x"}`,
		`{"tool":"post_message",` + at + `,"text":"` + strings.Repeat("😀", postMaxUnits/2+1) + `"}`,
	} {
		p.want(t, body, "teams_bad_request", 0)
	}
	p.bridge.app = ""
	p.want(t, newPost, "teams_posting_off", 0)
	p.bridge.app = postingOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Read.All" })
	p.want(t, newPost, "teams_posting_not_granted", 0)
	if len(p.cards) != 0 {
		t.Errorf("asked %+v", p.cards)
	}
}

func TestOneRequestPerApproval(t *testing.T) {
	p := newPoster(t)
	for i, c := range []struct {
		status int
		code   string
	}{{403, "teams_post_refused"}, {429, "teams_post_refused"}, {500, "teams_post_unknown"}, {503, "teams_post_unknown"},
		{302, "teams_post_unknown"}, {408, "teams_post_unknown"}, {0, "teams_post_unknown"}} {
		p.status = c.status
		p.want(t, newPost, c.code, i+1)
	}
	if got := states(t); got != "failed failed unknown unknown unknown unknown unknown" {
		t.Errorf("states %q", got)
	}
	if n := unknownNotices(); n != 5 {
		t.Errorf("%d notifications", n)
	}
	// A server that was never reached got nothing.
	dead := httptest.NewServer(nil)
	dead.Close()
	p.asked = func() { graphBase = dead.URL }
	p.want(t, newPost, "teams_unreachable", 7)
	if got := states(t); !strings.HasSuffix(got, " failed") {
		t.Errorf("states %q", got)
	}
}

func unknownNotices() (n int) {
	for _, e := range notice.List() {
		if e.Kind == NoticeKindUnknown {
			n++
		}
	}
	return n
}

func TestTheSamePostWaitsOnce(t *testing.T) {
	p := newPoster(t)
	p.asked = func() {
		p.asked = nil
		p.want(t, newPost, "teams_post_waiting", 0)
	}
	if w := p.post(newPost); w.Code != 200 || len(p.sent) != 1 || len(p.cards) != 1 {
		t.Fatalf("%d %s, sent %v", w.Code, w.Body.String(), p.sent)
	}
}

func TestAPostWithoutARecordIsNotSent(t *testing.T) {
	p := newPoster(t)
	p.asked = func() {
		if err := os.MkdirAll(recordPath(), 0o700); err != nil {
			t.Error(err)
		}
	}
	p.want(t, newPost, "teams_post_not_recorded", 0)
}

func TestAPostLeftOpenIsReportedOnce(t *testing.T) {
	setup(t)
	for i, s := range []string{postSent, postOpen, postFailed} {
		if err := putRecord(postRecord{ID: fmt.Sprint(i), Directory: testDirectory, Team: testTeam, Channel: testChannel, At: time.Now().Unix(), State: s}); err != nil {
			t.Fatal(err)
		}
	}
	RecoverPosts()
	RecoverPosts()
	if got := states(t); got != "sent unknown failed" {
		t.Errorf("states %q", got)
	}
	if n := unknownNotices(); n != 1 {
		t.Errorf("%d notifications", n)
	}
	if err := putRecord(postRecord{ID: "open", State: postOpen}); err != nil {
		t.Fatal(err)
	}
	for i := range maxRecords + 5 {
		if err := putRecord(postRecord{ID: fmt.Sprintf("n%d", i), State: postSent}); err != nil {
			t.Fatal(err)
		}
	}
	if rs, _ := readRecords(); len(rs) != maxRecords || rs[0].ID != "open" || rs[len(rs)-1].ID != fmt.Sprintf("n%d", maxRecords+4) {
		t.Errorf("%d records", len(rs))
	}
}

// A notification that could not be filed leaves the record open, so the next start tries again.
func TestTheMemberIsToldOfAnUnknownPostEventually(t *testing.T) {
	p := newPoster(t)
	p.status = 500
	old := putNotice
	defer func() { putNotice = old }()
	putNotice = func(string, notice.Event) error { return errors.New("full") }
	p.want(t, newPost, "teams_post_unknown", 1)
	RecoverPosts()
	if got := states(t); got != postOpen {
		t.Errorf("states %q", got)
	}
	putNotice = old
	RecoverPosts()
	if got := states(t); got != postUnknown || unknownNotices() != 1 {
		t.Errorf("states %q, %d notifications", got, unknownNotices())
	}
}

func TestPostingIsOfferedOnlyWhereItWorks(t *testing.T) {
	p := newPoster(t)
	offered := func() bool {
		w := httptest.NewRecorder()
		HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return strings.Contains(w.Body.String(), `"post":true`)
	}
	if !offered() {
		t.Error("not offered")
	}
	p.bridge.app = strings.Replace(postingOn, "true", "false", 1)
	if offered() {
		t.Error("offered while the tenant does not allow it")
	}
	p.bridge.app = postingOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "" })
	if offered() {
		t.Error("offered without the scope")
	}
}

func TestALongThreadIsShownByItsSubjectAndAnExcerpt(t *testing.T) {
	p := newPoster(t)
	m := msg("100", 0, "", strings.Repeat("長", 2000))
	m["subject"] = "Dummy data"
	p.json(testMessages+"/100", m)
	if w := p.post(aReply); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if c := p.cards[0]; c.RootSubject != "Dummy data" || c.RootText != "Dummy data\n"+strings.Repeat("長", 100)+"…" {
		t.Errorf("card %+v", c)
	}
}

func TestPostHTML(t *testing.T) {
	link := func(u string) string { return `<a href="` + u + `">` + u + `</a>` }
	for in, want := range map[string]string{
		"one\ntwo\n\nthree":                     "<p>one<br>two</p><p>&nbsp;</p><p>three</p>",
		"# a\ntext\n\n#### b":                   "<h1>a</h1><p>text</p><p>&nbsp;</p><h3>b</h3>",
		"intro\n- a\n  - b\n- [x] c":            "<p>intro</p><ul><li>a<ul><li>b</li></ul></li><li>☑ c</li></ul>",
		"3. a\n4. b":                            `<ol start="3"><li>a</li><li>b</li></ol>`,
		"**「すべて」**です ~~x~~ *y* `a  <b>`":        "<p><strong>「すべて」</strong>です <s>x</s> <em>y</em> <code>a&nbsp; &lt;b&gt;</code></p>",
		"```go\nif a <  b {\n\n}\n```":          "<pre>if a &lt;  b {<br><br>}</pre>",
		"> quoted\n> more":                      "<blockquote><p>quoted<br>more</p></blockquote>",
		"| a | b |\n|---|---|\n| 1 | **2** |":   "<table><tr><th>a</th><th>b</th></tr><tr><td>1</td><td><strong>2</strong></td></tr></table>",
		"a\n\n---":                              "<p>a</p><p>&nbsp;</p><hr>",
		`hi <at id="0">x</at> & <b>y</b>`:       "<p>hi &lt;at id=&#34;0&#34;&gt;x&lt;/at&gt; &amp; &lt;b&gt;y&lt;/b&gt;</p>",
		"<div onclick=x>\n<at>y</at>":           "<p>&lt;div onclick=x&gt;<br>&lt;at&gt;y&lt;/at&gt;</p>",
		"<!-- a\nb -->":                         "<p>&lt;!-- a<br>b --&gt;</p>",
		`\*a\* &lt;at&gt; &amp;lt; #6850 a_b_c`: "<p>*a* &lt;at&gt; &amp;lt; #6850 a_b_c</p>",
		// Addresses in the text.
		"https://a.example/b_c?c=1&d=2\nx": "<p>" + link("https://a.example/b_c?c=1&amp;d=2") + "<br>x</p>",
		"(see https://a.example/b).":       "<p>(see " + link("https://a.example/b") + ").</p>",
		"https://a.example/b_(c)":          "<p>" + link("https://a.example/b_(c)") + "</p>",
		"見て：https://a.example/b。次":         "<p>見て：" + link("https://a.example/b") + "。次</p>",
		"**https://a.example/b**":          "<p><strong>" + link("https://a.example/b") + "</strong></p>",
		"https://a.example/日本":             "<p>https://a.example/日本</p>",
		"https://a.example/📁":              "<p>https://a.example/📁</p>",
		"https://a.example/_b_":            "<p>https://a.example/<em>b</em></p>",
		"[https://a.example/b?c[]=1]":      "<p>[" + link("https://a.example/b?c[]=1") + "]</p>",
		`https://a.example/"><b>x`:         "<p>" + link("https://a.example/") + "&#34;&gt;&lt;b&gt;x</p>",
		`https://a.example\x@b.example`:    `<p>https://a.example\x@b.example</p>`,
		"javascript:alert(1) https://":     "<p>javascript:alert(1) https://</p>",
		"<https://a.example/b> <a@b.c>":    "<p>" + link("https://a.example/b") + " a@b.c</p>",
		// Links that are written as such.
		"[the *PR*](https://a.example/b)":                          `<p><a href="https://a.example/b">the <em>PR</em></a></p>`,
		"[https://good.example](https://evil.example/)":            "<p>https://good.example (" + link("https://evil.example/") + ")</p>",
		"[https&#58;//good.example](https://evil.example/)":        "<p>https://good.example (" + link("https://evil.example/") + ")</p>",
		"[https:*//good*.example](https://evil.example/)":          "<p>https:<em>//good</em>.example (" + link("https://evil.example/") + ")</p>",
		"[www.good.example](https://evil.example/)":                "<p>www.good.example (" + link("https://evil.example/") + ")</p>",
		"[main.go](https://a.example/b)":                           `<p><a href="https://a.example/b">main.go</a></p>`,
		"[x](javascript:alert(1)) [y](//b.example)":                "<p>x (javascript:alert(1)) y (//b.example)</p>",
		"[x](https://good.example@evil.example/)":                  "<p>x (https://good.example@evil.example/)</p>",
		`[x](https://a.example/"onclick="y)`:                       `<p><a href="https://a.example/&#34;onclick=&#34;y">x</a></p>`,
		"![shot](https://a.example/s.png) ![](https://b.example/)": `<p><a href="https://a.example/s.png">shot</a> ` + link("https://b.example/") + "</p>",
	} {
		if got := postHTML(in); got != want {
			t.Errorf("postHTML(%q)\n got %s\nwant %s", in, got, want)
		}
	}
	deep := strings.Repeat("> ", 40) + "<at>x"
	if got := postHTML(deep); got != html.EscapeString(deep) {
		t.Errorf("a deep nesting = %s", got)
	}
	if got := postHTML("[a]: https://a.example"); got != "[a]: "+link("https://a.example") {
		t.Errorf("a text without a block = %s", got)
	}
}
