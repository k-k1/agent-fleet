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

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	chatsOn    = `{"clientId":"c","directoryId":"` + testDirectory + `","post":false,"chats":true}`
	testChat   = "19:0123456789abcdef@thread.v2"
	testDirect = "19:a_b@unq.gbl.spaces"
	selfPath   = "/v1.0/chats/48:notes/messages"
)

// newChatter is a tenant that allows chats, and a member whose sign-in covers them.
func newChatter(t *testing.T) *fakeGraph {
	t.Helper()
	f := newFakeGraph(t)
	f.bridge.app = chatsOn
	update(t, func(s *secrets.Data) {
		s.Teams.ObjectID = testMember
		s.Teams.Scope = "https://graph.microsoft.com/Chat.Read https://graph.microsoft.com/ChatMessage.Send"
	})
	return f
}

func toSelf(text string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(selfIn{text})
	w := httptest.NewRecorder()
	HandleSelf(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(b))))
	return w
}

func TestAMessageToOneselfIsSentOnce(t *testing.T) {
	f := newChatter(t)
	var sent []string
	status := http.StatusCreated
	f.routes[selfPath] = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, r.URL.EscapedPath()+" "+string(b))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"7","webUrl":"https://teams.microsoft.com/l/message/48%3Anotes/7"}`))
	}
	if w := toSelf("**done** <b>"); w.Code != 200 || !strings.Contains(w.Body.String(), `"posted":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "/v1.0/chats/48%3Anotes/messages ") || !strings.Contains(sent[0], "strong") && !strings.Contains(sent[0], `\u003cb\u003edone`) {
		t.Errorf("sent %q", sent)
	}
	for code, want := range map[int]string{500: "teams_post_unknown", 404: "teams_no_self_chat", 403: "teams_post_refused"} {
		status, sent = code, nil
		if w := toSelf("x"); !strings.Contains(w.Body.String(), `"`+want+`"`) || len(sent) != 1 {
			t.Errorf("%d: %s after %d requests", code, w.Body.String(), len(sent))
		}
	}
	sent = nil
	if w := toSelf("  "); w.Code != http.StatusBadRequest || len(sent) != 0 {
		t.Errorf("an empty message: %d, %d requests", w.Code, len(sent))
	}
}

func TestChatsNeedTheSwitchAndTheScope(t *testing.T) {
	f := newChatter(t)
	f.json(selfPath, map[string]any{"value": []any{}})
	f.json("/v1.0/me/chats", map[string]any{"value": []any{}})
	offered := func() string {
		w := httptest.NewRecorder()
		HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
		var out toolsOut
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return fmt.Sprint(out.Chats, out.Self, out.ChatSend)
	}
	check := func(name, offer, code string) {
		t.Helper()
		if got := offered(); got != offer {
			t.Errorf("%s: offered %s", name, got)
		}
		f.asked = nil
		if code != "" {
			refused(t, HandleChats, nil, code, "")
			refused(t, HandleChat, url.Values{"chat": {"self"}}, code, "")
			if w := toSelf("x"); !strings.Contains(w.Body.String(), code) {
				t.Errorf("%s: %s", name, w.Body.String())
			}
			if len(f.asked) != 0 {
				t.Errorf("%s: asked %v", name, f.asked)
			}
		}
	}
	check("allowed", "true true true", "")
	f.bridge.app = strings.Replace(chatsOn, `"chats":true`, `"mentions":true`, 1)
	check("the search alone", "false false false", "teams_chats_off")
	f.bridge.app = ""
	check("no app", "false false false", "teams_chats_off")
	f.bridge.app = chatsOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Read.All" })
	check("an earlier sign-in", "false false false", "teams_chats_not_granted")
	update(t, func(s *secrets.Data) { s.Teams.Scope = "Chat.Read" })
	check("reading alone", "true false false", "")
}

func TestChatsAreListedWithoutWhatWasWritten(t *testing.T) {
	f := newChatter(t)
	person := func(name, id string) map[string]any { return map[string]any{"displayName": name, "userId": id} }
	me := person("Me", strings.ToLower(testMember))
	f.json("/v1.0/me/chats", map[string]any{"value": []any{
		map[string]any{"id": testChat, "topic": "Launch", "chatType": "group", "members": []any{me, person("Alice", "a"), person("Bob", "b")},
			"lastMessagePreview": map[string]any{"createdDateTime": "2026-01-02T00:00:00Z", "body": map[string]any{"content": "secret words"}}},
		map[string]any{"id": testDirect, "chatType": "oneOnOne", "members": []any{me, person("Carol", "c")}},
		map[string]any{"id": "19:x/../y@thread.v2", "chatType": "group"},
	}})
	var out chatsOut
	w := ask(t, HandleChats, nil, &out)
	if len(out.Chats) != 2 || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), `"Me"`) {
		t.Fatalf("%s", w.Body.String())
	}
	if c := out.Chats[0]; c.Topic != "Launch" || strings.Join(c.With, " ") != "Alice Bob" || c.LastAt == "" {
		t.Errorf("%+v", c)
	}
	for name, want := range map[string]string{"carol": testDirect, "LAUNCH": testChat, "Me": ""} {
		out = chatsOut{}
		ask(t, HandleChats, url.Values{"name": {name}}, &out)
		got := ""
		if len(out.Chats) > 0 {
			got = out.Chats[0].ID
		}
		if got != want {
			t.Errorf("%s finds %q", name, got)
		}
	}
	if ask(t, HandleChats, url.Values{"limit": {"1"}}, &out); len(out.Chats) != 1 || !out.More {
		t.Errorf("%+v", out)
	}
}

func TestAChatIsReadLatestFirst(t *testing.T) {
	f := newChatter(t)
	var query url.Values
	f.routes["/v1.0/chats/"+testChat+"/messages"] = func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		mine := msg("3", 3, "", "three")
		mine["from"] = map[string]any{"user": map[string]any{"displayName": "Alice", "id": strings.ToLower(testMember)}}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{mine, msg("2", 2, "", "two"), msg("1", 1, "", "one")}})
	}
	var out chatMessagesOut
	ask(t, HandleChat, url.Values{"chat": {testChat}, "limit": {"2"}}, &out)
	if ids(out.Messages) != ids([]messageOut{{ID: "3"}, {ID: "2"}}) || !out.More || out.NextBefore != out.Messages[1].SentAt+"/2" {
		t.Fatalf("%+v", out)
	}
	if !out.Messages[0].Own || out.Messages[1].Own {
		t.Errorf("own messages: %+v", out.Messages)
	}
	out = chatMessagesOut{}
	ask(t, HandleChat, url.Values{"chat": {testChat}, "before": {"2026-01-01T00:02:00.000Z/2"}}, &out)
	if ids(out.Messages) != ids([]messageOut{{ID: "1"}}) || out.More {
		t.Errorf("read on: %+v", out)
	}
	if query.Get("$filter") != "createdDateTime lt 2026-01-01T00:02:00.001Z" || query.Get("$orderby") != "createdDateTime desc" {
		t.Errorf("asked %v", query)
	}
	f.json(selfPath, map[string]any{"value": []any{msg("9", 1, "", "note")}})
	var own chatMessagesOut
	if ask(t, HandleChat, url.Values{"chat": {"self"}}, &own); own.Chat != "self" || len(own.Messages) != 1 || own.More {
		t.Errorf("%+v", own)
	}
}

func TestReadingOnLosesNoMessageOfTheSameTime(t *testing.T) {
	f := newChatter(t)
	at := func(id, sent string) map[string]any {
		m := msg(id, 0, "", id)
		m["createdDateTime"] = sent
		return m
	}
	all := []map[string]any{at("6", "2026-01-01T00:00:01Z"), at("5", "2026-01-01T00:00:00.1239Z"), at("4", "2026-01-01T00:00:00.1235Z"),
		at("3", "2026-01-01T00:00:00.1235Z"), at("2", "2026-01-01T00:00:00.1231Z"), at("1", "2026-01-01T00:00:00.000Z")}
	gone := ""
	f.routes["/v1.0/chats/"+testChat+"/messages"] = func(w http.ResponseWriter, r *http.Request) {
		page := []any{}
		for _, m := range all {
			before := strings.TrimPrefix(r.URL.Query().Get("$filter"), "createdDateTime lt ")
			if m["id"] != gone && (before == "" || m["createdDateTime"].(string) < before) {
				page = append(page, m)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": page})
	}
	for _, limit := range []string{"1", "2", "3"} {
		got, q := []messageOut{}, url.Values{"chat": {testChat}, "limit": {limit}}
		for range 7 {
			var out chatMessagesOut
			ask(t, HandleChat, q, &out)
			if got = append(got, out.Messages...); !out.More {
				break
			}
			q.Set("before", out.NextBefore)
		}
		if ids(got) != ids([]messageOut{{ID: "6"}, {ID: "5"}, {ID: "4"}, {ID: "3"}, {ID: "2"}, {ID: "1"}}) {
			t.Errorf("by %s: %s", limit, ids(got))
		}
	}
	gone = "4"
	var out chatMessagesOut
	if ask(t, HandleChat, url.Values{"chat": {testChat}, "before": {"2026-01-01T00:00:00.1235Z/4"}}, &out); ids(out.Messages) != ids([]messageOut{{ID: "3"}, {ID: "2"}, {ID: "1"}}) {
		t.Errorf("after a message that is gone: %s", ids(out.Messages))
	}
	refused(t, HandleChat, url.Values{"chat": {testChat}, "before": {"2026-01-01T00:00:00Z"}}, "teams_bad_request", "nextBefore")
}

func TestReadingOnPassesManyMessagesOfTheSameTime(t *testing.T) {
	f := newChatter(t)
	all := []any{}
	for i := range 130 {
		m := msg(fmt.Sprint(1000+i), 0, "", "x")
		m["createdDateTime"] = "2026-01-01T00:00:00.123Z"
		all = append(all, m)
	}
	path := "/v1.0/chats/" + testChat + "/messages"
	f.routes[path] = func(w http.ResponseWriter, r *http.Request) {
		at := 0
		_, _ = fmt.Sscan(r.URL.Query().Get("$skiptoken"), &at)
		end := min(at+chatPage, len(all))
		out := map[string]any{"value": all[at:end]}
		if end < len(all) {
			out["@odata.nextLink"] = fmt.Sprintf("%s%s?$skiptoken=%d", f.url, path, end)
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	for _, limit := range []int{7, 45} {
		got, q := map[string]bool{}, url.Values{"chat": {testChat}, "limit": {fmt.Sprint(limit)}}
		n := 0
		for range 30 {
			var out chatMessagesOut
			ask(t, HandleChat, q, &out)
			for _, m := range out.Messages {
				got[m.ID] = true
			}
			if n += len(out.Messages); !out.More {
				break
			}
			q.Set("before", out.NextBefore)
		}
		if n != 130 || len(got) != 130 {
			t.Errorf("by %d: %d messages, %d different", limit, n, len(got))
		}
	}
}

func TestChatsComeLatestFirstWithoutMicrosoftsOrder(t *testing.T) {
	f := newChatter(t)
	f.routes["/v1.0/me/chats"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("$orderby") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		chat := func(id, sent string) map[string]any {
			return map[string]any{"id": id, "lastMessagePreview": map[string]any{"createdDateTime": sent}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{map[string]any{"id": "19:none@thread.v2"},
			chat(testDirect, "2026-01-01T00:00:00Z"), chat(testChat, "2026-01-02T00:00:00Z")}})
	}
	var out chatsOut
	if ask(t, HandleChats, url.Values{"limit": {"1"}}, &out); len(out.Chats) != 1 || out.Chats[0].ID != testChat || !out.More {
		t.Errorf("%+v", out)
	}
}

func TestAChatIsNamedExactly(t *testing.T) {
	const host = "https://teams.microsoft.com/l/"
	for in, want := range map[string]string{
		"self": selfChat, testChat: testChat, testDirect: testDirect,
		host + "message/" + url.PathEscape(testChat) + "/17?context=x&tenantId=" + testDirectory: testChat,
		host + "message/48%3Anotes/17?tenantId=" + testDirectory:                                 selfChat,
		host + "chat/" + url.PathEscape(testChat) + "/conversations?context=x":                   testChat,
	} {
		if got, err := chatRef(in, testDirectory); err != nil || got != want {
			t.Errorf("%s = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "x", "../me", testChannel, "19:a/b@thread.v2", "48:calllogs",
		"https://example.com/l/message/" + url.PathEscape(testChat) + "/17",
		host + "message/" + url.PathEscape(testChat) + "/17?tenantId=00000000-0000-0000-0000-000000000000",
		host + "message/" + url.PathEscape("19:a/../b@thread.v2") + "/17",
		link("100", ""),
	} {
		if got, err := chatRef(in, testDirectory); err == nil {
			t.Errorf("%s is taken as %q", in, got)
		}
	}
}
