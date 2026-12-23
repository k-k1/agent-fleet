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
		return fmt.Sprint(out.Chats, out.Self)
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
	check("allowed", "true true", "")
	f.bridge.app = strings.Replace(chatsOn, `"chats":true`, `"mentions":true`, 1)
	check("the search alone", "false false", "teams_chats_off")
	f.bridge.app = ""
	check("no app", "false false", "teams_chats_off")
	f.bridge.app = chatsOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Read.All" })
	check("an earlier sign-in", "false false", "teams_chats_not_granted")
	update(t, func(s *secrets.Data) { s.Teams.Scope = "Chat.Read" })
	check("reading alone", "true false", "")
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
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{msg("3", 3, "", "three"), msg("2", 2, "", "two"), msg("1", 1, "", "one")}})
	}
	var out chatMessagesOut
	ask(t, HandleChat, url.Values{"chat": {testChat}, "limit": {"2"}}, &out)
	if ids(out.Messages) != ids([]messageOut{{ID: "3"}, {ID: "2"}}) || !out.More || out.NextBefore != out.Messages[1].SentAt {
		t.Fatalf("%+v", out)
	}
	ask(t, HandleChat, url.Values{"chat": {testChat}, "before": {out.NextBefore}}, &out)
	if query.Get("$filter") != "createdDateTime lt 2026-01-01T00:02:00.000Z" || query.Get("$orderby") != "createdDateTime desc" {
		t.Errorf("asked %v", query)
	}
	f.json(selfPath, map[string]any{"value": []any{msg("9", 1, "", "note")}})
	var own chatMessagesOut
	if ask(t, HandleChat, url.Values{"chat": {"self"}}, &own); own.Chat != "self" || len(own.Messages) != 1 || own.More {
		t.Errorf("%+v", own)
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
