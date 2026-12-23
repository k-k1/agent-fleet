package teamsx

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const testMember = "0a0b0c0d-1111-2222-3333-4444444444AA"

const searchOn = `{"clientId":"c","directoryId":"` + testDirectory + `","post":false,"mentions":true}`

// newSearcher is a tenant that allows the search, and a member whose sign-in covers it.
func newSearcher(t *testing.T) *fakeGraph {
	t.Helper()
	f := newFakeGraph(t)
	f.bridge.app = searchOn
	update(t, func(s *secrets.Data) {
		s.Teams.ObjectID = testMember
		s.Teams.Scope = "https://graph.microsoft.com/ChannelMessage.Read.All https://graph.microsoft.com/Chat.Read"
	})
	return f
}

func searchFor(t *testing.T, f *fakeGraph, bodies *[]string, pages ...[]any) {
	t.Helper()
	f.routes["/v1.0/search/query"] = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n := len(*bodies)
		*bodies = append(*bodies, string(b))
		hits := []any{}
		for _, h := range pages[n] {
			hits = append(hits, map[string]any{"summary": "secret chat words", "resource": h})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{map[string]any{"hitsContainers": []any{
			map[string]any{"hits": hits, "moreResultsAvailable": n < len(pages)-1}}}}})
	}
}

func hit(id string, more map[string]any) map[string]any {
	h := map[string]any{"id": id, "createdDateTime": "2026-01-01T00:00:00Z", "subject": "secret chat words", "channelIdentity": map[string]any{}}
	for k, v := range more {
		h[k] = v
	}
	return h
}

func TestMentionsComeFromChannelsOnly(t *testing.T) {
	f := newSearcher(t)
	in := map[string]any{"channelIdentity": map[string]any{"teamId": testTeam, "channelId": testChannel}}
	replyLink := "https://teams.microsoft.com/l/message/" + url.PathEscape(testChannel) + "/201?groupId=" + testTeam + "&tenantId=" + testDirectory + "&parentMessageId=200"
	var bodies []string
	searchFor(t, f, &bodies,
		[]any{hit("1", map[string]any{"chatId": "19:x@thread.v2"}), hit("200", in), hit("200", in)},
		[]any{
			hit("201", map[string]any{"webUrl": replyLink}),
			hit("202", in),
			hit("203", map[string]any{"channelIdentity": map[string]any{"channelId": testChannel}}),
		})
	root := msg("200", 0, "", "<at>Megan</at> ok?")
	root["mentions"] = []any{map[string]any{"mentioned": map[string]any{"user": map[string]any{"id": strings.ToLower(testMember)}}}}
	f.json(testMessages+"/200", root)
	f.json(testMessages+"/200/replies/201", msg("201", 1, "200", "<at>General</at> look"))
	f.json(strings.TrimSuffix(testMessages, "/messages"), map[string]any{"displayName": "General"})

	v, err := searchMentions(t.Context(), mustGraph(t), url.Values{"since": {"2026-01-01"}})
	if err != nil {
		t.Fatal(err)
	}
	out := v.(mentionsOut)
	if len(out.Messages) != 3 || out.ChatsLeftOut != 1 || out.Unplaced != 1 || out.More || out.Cut != "" {
		t.Fatalf("%+v", out)
	}
	if m := out.Messages[0]; m.ID != "200" || m.Text != "@Megan ok?" || !m.Direct || m.ChannelName != "General" || m.Unread != "" {
		t.Errorf("direct mention %+v", m)
	}
	if m := out.Messages[1]; m.ID != "201" || m.Text != "@General look" || m.Direct {
		t.Errorf("reply that mentions the channel %+v", m)
	}
	if m := out.Messages[2]; m.ID != "202" || m.Unread == "" || m.SentAt == "" {
		t.Errorf("message that cannot be read %+v", m)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), "secret") {
		t.Errorf("the answer carries text of a hit: %s", b)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], `"queryString":"mentions:0a0b0c0d1111222233334444444444aa sent\u003e2025-12-30"`) || !strings.Contains(bodies[1], `"from":3,`) {
		t.Errorf("asked %q", bodies)
	}
}

// A search names a reply by its id alone, in a link without team and thread, and Graph has no message
// under that id. The shape of the hit is Microsoft's, seen 2026-12-23.
func TestAMentionInAReplyIsReadFromItsThread(t *testing.T) {
	f := newSearcher(t)
	bare := func(id string) string {
		return "https://teams.microsoft.com/l/message/" + strings.ReplaceAll(url.PathEscape(testChannel), ":", "%3a") + "/" + id
	}
	reply := func(id string, n int) map[string]any {
		return hit(id, map[string]any{"webLink": bare(id), "createdDateTime": time.Date(2026, 1, 1, 0, n, 3, 0, time.UTC).Format(time.RFC3339),
			"channelIdentity": map[string]any{"teamId": testTeam, "channelId": testChannel}})
	}
	thread := func(id string, n int, more string, replies ...any) map[string]any {
		m := msg(id, n, "", "root")
		m["replies"] = replies
		if more != "" {
			m["replies@odata.nextLink"] = more
		}
		return m
	}
	// 901 and 902 are on the second page, 903 past the replies included, 904 nowhere.
	pages := []map[string]any{
		{"value": []any{thread("800", 1, "", msg("801", 60, "800", "x")), thread("700", 2, "more", msg("701", 50, "700", "x"))}},
		{"value": []any{thread("900", 3, "", msg("901", 40, "900", "<at>Megan</at> beef bowl"), msg("902", 41, "900", "again"))}},
		{"value": []any{thread("600", 4, "")}},
		{"value": []any{thread("500", 1, "")}},
	}
	read := 0
	f.routes[testMessages] = func(w http.ResponseWriter, r *http.Request) {
		if read == 0 && r.URL.Query().Get("$expand") != "replies" {
			t.Errorf("asked %s", r.URL)
		}
		p := pages[read]
		if read++; read < len(pages) {
			p["@odata.nextLink"] = fmt.Sprintf("%s%s?$skiptoken=%d", f.url, strings.Replace(testMessages, ":", "%3a", 1), read)
		}
		_ = json.NewEncoder(w).Encode(p)
	}
	f.json(testMessages+"/700/replies/903", msg("903", 45, "700", "far down"))
	var bodies []string
	searchFor(t, f, &bodies, []any{reply("901", 40), reply("902", 41), reply("903", 45), reply("904", 44)})
	v, err := searchMentions(t.Context(), mustGraph(t), url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	out := v.(mentionsOut)
	if len(out.Messages) != 4 || out.Unplaced != 0 {
		t.Fatalf("%+v", out)
	}
	for i, text := range []string{"@Megan beef bowl", "again", "far down"} {
		if m := out.Messages[i]; m.Text != text || m.Unread != "" || m.Link == "" || m.Link == bare(m.ID) {
			t.Errorf("reply %d: %+v", i, m)
		}
	}
	if m := out.Messages[3]; m.ID != "904" || m.Unread != string(errNoThread) || m.Link != bare("904") {
		t.Errorf("a reply in no thread read: %+v", m)
	}
	// The third page is quiet since before 903 and 904 were sent, so nothing older can hold them.
	if read != 3 {
		t.Errorf("%d pages read", read)
	}
}

// A page whose threads look old, but for an edit or for replies that are not included, says nothing
// about what follows it.
func TestAThreadThatOnlyLooksQuietDoesNotEndTheSearch(t *testing.T) {
	edited := msg("801", 2, "800", "x")
	edited["lastModifiedDateTime"] = "2026-01-01T09:00:00Z"
	for name, first := range map[string]map[string]any{
		"an edited reply":      {"replies": []any{edited}},
		"replies not included": {"replies": []any{msg("801", 2, "800", "x")}, "replies@odata.nextLink": "more"},
	} {
		f := newSearcher(t)
		root := msg("800", 1, "", "root")
		for k, v := range first {
			root[k] = v
		}
		second := msg("900", 1, "", "root")
		second["replies"] = []any{msg("901", 400, "900", "found")}
		f.routes[testMessages] = func(w http.ResponseWriter, r *http.Request) {
			p := map[string]any{"value": []any{second}}
			if !r.URL.Query().Has("$skiptoken") {
				p = map[string]any{"value": []any{root}, "@odata.nextLink": f.url + strings.Replace(testMessages, ":", "%3a", 1) + "?$skiptoken=1"}
			}
			_ = json.NewEncoder(w).Encode(p)
		}
		var bodies []string
		searchFor(t, f, &bodies, []any{hit("901", map[string]any{"createdDateTime": "2026-01-01T06:40:03Z",
			"channelIdentity": map[string]any{"teamId": testTeam, "channelId": testChannel}})})
		v, err := searchMentions(t.Context(), mustGraph(t), url.Values{})
		if err != nil {
			t.Fatal(err)
		}
		if out := v.(mentionsOut); len(out.Messages) != 1 || out.Messages[0].Text != "found" {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

func TestMentionsStopAtTheLimit(t *testing.T) {
	f := newSearcher(t)
	in := map[string]any{"channelIdentity": map[string]any{"teamId": testTeam, "channelId": testChannel}}
	var bodies []string
	searchFor(t, f, &bodies, []any{hit("200", in), hit("201", in)})
	v, err := searchMentions(t.Context(), mustGraph(t), url.Values{"limit": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	if out := v.(mentionsOut); len(out.Messages) != 1 || !out.More || out.NextAfter != "1" {
		t.Errorf("%+v", out)
	}
	searchFor(t, f, &bodies, nil, []any{hit("201", in)})
	if v, err = searchMentions(t.Context(), mustGraph(t), url.Values{"after": {"1"}}); err != nil {
		t.Fatal(err)
	}
	if out := v.(mentionsOut); len(out.Messages) != 1 || out.Messages[0].ID != "201" || out.More || out.NextAfter != "" || !strings.Contains(bodies[1], `"from":1,`) {
		t.Errorf("%+v %q", out, bodies)
	}
}

func TestMentionsStartAtTheLocalDay(t *testing.T) {
	// Set before the servers start and put back after they stopped: they read it.
	old := time.Local
	time.Local = time.FixedZone("JST", 9*3600)
	t.Cleanup(func() { time.Local = old })
	f := newSearcher(t)
	at := func(id, sent string) any {
		return hit(id, map[string]any{"createdDateTime": sent, "channelIdentity": map[string]any{"teamId": testTeam, "channelId": testChannel}})
	}
	var bodies []string
	searchFor(t, f, &bodies, []any{at("2", "2026-01-01T15:00:00Z"), at("1", "2026-01-01T14:59:59Z")})
	v, err := searchMentions(t.Context(), mustGraph(t), url.Values{"since": {"2026-01-02"}})
	if err != nil {
		t.Fatal(err)
	}
	if out := v.(mentionsOut); len(out.Messages) != 1 || out.Messages[0].ID != "2" {
		t.Errorf("%+v", out)
	}
}

func TestAMentionNeverLinksElsewhere(t *testing.T) {
	f := newSearcher(t)
	link := func(id string) string {
		return "https://teams.microsoft.com/l/message/" + url.PathEscape(testChannel) + "/" + id + "?groupId=" + testTeam + "&tenantId=" + testDirectory
	}
	in := map[string]any{"teamId": testTeam, "channelId": testChannel}
	other := map[string]any{"teamId": testTeam, "channelId": "19:other@thread.tacv2"}
	var bodies []string
	searchFor(t, f, &bodies, []any{
		hit("1", map[string]any{"channelIdentity": in, "webUrl": link("9")}),
		hit("2", map[string]any{"channelIdentity": in, "webUrl": link("9"), "webLink": link("2")}),
		hit("3", map[string]any{"channelIdentity": other, "webUrl": link("3")}),
	})
	v, err := searchMentions(t.Context(), mustGraph(t), url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if out := v.(mentionsOut); len(out.Messages) != 2 || out.Messages[0].Link != "" || out.Messages[1].Link != link("2") || out.Unplaced != 1 {
		t.Errorf("%+v", out)
	}
}

func TestMentionsRefused(t *testing.T) {
	f := newSearcher(t)
	f.routes["/v1.0/search/query"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"Forbidden","message":"private detail"}}`))
	}
	_, err := searchMentions(t.Context(), mustGraph(t), url.Values{})
	if e := describe(err); e.code != "teams_forbidden" || !strings.Contains(e.msg, "search") || strings.Contains(e.msg, "private") {
		t.Errorf("%+v", e)
	}
	if _, err := searchMentions(t.Context(), mustGraph(t), url.Values{"since": {"yesterday"}}); describe(err).code != "teams_bad_request" {
		t.Errorf("since = %v", err)
	}
}

func mustGraph(t *testing.T) *graph {
	t.Helper()
	g, err := newGraph(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestMentionsSayWhereTheSearchEnds(t *testing.T) {
	f := newSearcher(t)
	var bodies []string
	pages := make([][]any, searchPages+1)
	for i := range pages {
		pages[i] = []any{hit("1", map[string]any{"chatId": "19:x@thread.v2"})}
	}
	searchFor(t, f, &bodies, pages...)
	v, err := searchMentions(t.Context(), mustGraph(t), url.Values{"after": {"5000"}})
	if err != nil {
		t.Fatal(err)
	}
	if out := v.(mentionsOut); !out.More || out.NextAfter != "" || !strings.Contains(out.Cut, "does not go further") {
		t.Errorf("%+v", out)
	}
}

func TestMentionsNeedTheSwitchAndTheScope(t *testing.T) {
	f := newSearcher(t)
	var bodies []string
	searchFor(t, f, &bodies, nil)
	offered := func() bool {
		w := httptest.NewRecorder()
		HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return strings.Contains(w.Body.String(), `"mentions":true`)
	}
	try := func() string {
		if _, err := searchMentions(t.Context(), mustGraph(t), url.Values{}); err != nil {
			return describe(err).code
		}
		return ""
	}
	if !offered() || try() != "" || len(bodies) != 1 {
		t.Errorf("allowed: offered %v, %d requests", offered(), len(bodies))
	}
	for app, want := range map[string]string{
		strings.Replace(searchOn, `"mentions":true`, `"mentions":false`, 1): "teams_search_off",
		postingOn: "teams_search_off", // an older Control Plane says nothing of it
		"":        "teams_search_off",
		strings.Replace(searchOn, `"clientId":"c"`, `"clientId":"other"`, 1): "teams_not_connected",
	} {
		f.bridge.app = app
		if got := try(); got != want || offered() {
			t.Errorf("%s: %q, offered %v", app, got, offered())
		}
	}
	f.bridge.app = searchOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Read.All" })
	if got := try(); got != "teams_search_not_granted" || offered() {
		t.Errorf("without the scope: %q, offered %v", got, offered())
	}
	if len(bodies) != 1 {
		t.Errorf("Microsoft was asked %d times", len(bodies))
	}
}
