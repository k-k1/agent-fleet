package teamsx

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const otherDirectory = "99999999-0000-4000-8000-000000000009"

func person(name, id, directory string) map[string]any {
	return map[string]any{"displayName": name, "email": strings.ToLower(id) + "@contoso.example", "userId": id, "tenantId": directory}
}

// newChatSender is a poster whose tenant allows chats alone, with one group chat.
func newChatSender(t *testing.T) *poster {
	t.Helper()
	p := newPoster(t)
	p.bridge.app = chatsOn
	update(t, func(s *secrets.Data) {
		s.Teams.ObjectID, s.Teams.DirectoryID = testMember, testDirectory
		s.Teams.Scope = "Chat.Read ChatMessage.Send"
	})
	base := "/v1.0/chats/" + testChat
	p.json(base, map[string]any{"topic": "Launch", "chatType": "group"})
	p.json(base+"/members", map[string]any{"value": []any{
		person("Me", strings.ToLower(testMember), testDirectory), person("Bob", "b", testDirectory), person("Alice", "a", testDirectory)}})
	quoted := msg("7", 1, "", "Shall we <b>go</b>?")
	p.json(base+"/messages/7", quoted)
	sent := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.sent = append(p.sent, r.Method+" "+r.URL.Path+" "+string(b))
		if p.status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(p.status)
		_, _ = w.Write([]byte(`{"id":"900"}`))
	}
	p.routes[base+"/messages"], p.routes[base+"/messages/replyWithQuote"] = sent, sent
	return p
}

func (p *poster) toChat(chat, quote, text string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(chatIn{chat, quote, text})
	w := httptest.NewRecorder()
	HandleChatSend(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(b))))
	return w
}

func (p *poster) wantChat(t *testing.T, chat, quote, code string, cards, sent int) {
	t.Helper()
	p.cards, p.sent = nil, nil
	w := p.toChat(chat, quote, "hi")
	p.answering.Lock()
	defer p.answering.Unlock()
	if !strings.Contains(w.Body.String(), `"`+code+`"`) || len(p.cards) != cards || len(p.sent) != sent {
		t.Errorf("%s %s: want %s after %d cards and %d requests, got %d %s after %d and %v", chat, quote, code, cards, sent, w.Code, w.Body.String(), len(p.cards), p.sent)
	}
}

func TestAChatMessageIsSentAsShown(t *testing.T) {
	p := newChatSender(t)
	if w := p.toChat(testChat, "", "**ok** <at>x</at>"); w.Code != 200 || !strings.Contains(w.Body.String(), `"posted":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	c := p.cards[0]
	want := &mcpreg.HeldChat{Topic: "Launch", People: []string{"Alice (a@contoso.example)", "Bob (b@contoso.example)"}}
	if !reflect.DeepEqual(c.Chat, want) || c.TeamID != "chat" || c.ChannelID != testChat || c.Channel != "Launch: Alice (a@contoso.example), Bob (b@contoso.example)" || c.Account == "" || c.RootID != "" {
		t.Errorf("card %+v %+v", c, c.Chat)
	}
	var body struct {
		Body struct{ Content string } `json:"body"`
	}
	path, raw, _ := strings.Cut(strings.TrimPrefix(p.sent[0], "POST "), " ")
	if err := json.Unmarshal([]byte(raw), &body); err != nil || path != "/v1.0/chats/"+testChat+"/messages" || body.Body.Content != c.HTML || strings.Contains(c.HTML, "<at>") {
		t.Errorf("sent %q for %q (%v)", p.sent, c.HTML, err)
	}
	if got := states(t); got != postSent {
		t.Errorf("records %s", got)
	}
}

func TestAChatMessageCanQuoteOne(t *testing.T) {
	p := newChatSender(t)
	if w := p.toChat("https://teams.microsoft.com/l/message/"+testChat+"/7?tenantId="+testDirectory, "7", "Yes"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if c := p.cards[0]; c.RootID != "7" || c.RootText != "Shall we go?" || c.RootFrom == "" {
		t.Errorf("card %+v", c)
	}
	var body struct {
		IDs   []string `json:"messageIds"`
		Reply struct {
			Body struct{ ContentType, Content string } `json:"body"`
		} `json:"replyMessage"`
	}
	path, raw, _ := strings.Cut(strings.TrimPrefix(p.sent[0], "POST "), " ")
	if err := json.Unmarshal([]byte(raw), &body); err != nil || path != "/v1.0/chats/"+testChat+"/messages/replyWithQuote" ||
		fmt.Sprint(body.IDs) != "[7]" || body.Reply.Body.Content != p.cards[0].HTML || body.Reply.Body.ContentType != "html" {
		t.Errorf("sent %q (%v)", p.sent, err)
	}
	p.asked = func() { p.json("/v1.0/chats/"+testChat+"/messages/7", msg("7", 1, "", "Shall we delete it?")) }
	p.wantChat(t, testChat, "7", "teams_chat_changed", 1, 0)
	p.asked = nil
	gone := msg("8", 1, "", "")
	gone["deletedDateTime"] = "2026-01-02T00:00:00Z"
	p.json("/v1.0/chats/"+testChat+"/messages/8", gone)
	p.wantChat(t, testChat, "8", "teams_bad_request", 0, 0)
	p.wantChat(t, testChat, "9", "teams_not_found", 0, 0)
	p.wantChat(t, testChat, "../7", "teams_bad_request", 0, 0)
}

func TestTheCardNamesEverybodyInTheChat(t *testing.T) {
	p := newChatSender(t)
	members := []any{person("Me", testMember, testDirectory), person("", "z", testDirectory), person("Eve", "e", otherDirectory)}
	for i := range maxChatPeople {
		members = append(members, person(fmt.Sprintf("A%02d", i), fmt.Sprint(i), testDirectory))
	}
	p.json("/v1.0/chats/"+testChat+"/members", map[string]any{"value": members})
	p.toChat(testChat, "", "hi")
	c := p.cards[0].Chat
	if len(c.People) != maxChatPeople || c.More != 2 || !c.Outside {
		t.Errorf("%+v", c)
	}
	// A Console that does not know chats shows this line alone.
	if line := p.cards[0].Channel; !strings.Contains(line, " +2 [組織外の人がいる可能性があります / may include") {
		t.Errorf("%s", line)
	}
	guest := person("Gil", "g", testDirectory)
	guest["roles"] = []string{"guest"}
	p.json("/v1.0/chats/"+testChat+"/members", map[string]any{"value": []any{guest}})
	p.toChat(testChat, "", "hi")
	if !p.cards[1].Chat.Outside {
		t.Error("a guest counts as one of the organization")
	}
	// Without an address the id tells people of one name apart.
	nameless := person("Alex", "x1", testDirectory)
	nameless["email"] = nil
	p.json("/v1.0/chats/"+testChat+"/members", map[string]any{"value": []any{nameless}})
	p.toChat(testChat, "", "hi")
	if c := p.cards[2].Chat; fmt.Sprint(c.People) != "[Alex (ID: x1)]" {
		t.Errorf("%+v", c)
	}
	// The address stands in for a missing name.
	p.json("/v1.0/chats/"+testChat+"/members", map[string]any{"value": members[:2]})
	p.toChat(testChat, "", "hi")
	if c := p.cards[3].Chat; fmt.Sprint(c.People) != "[z@contoso.example]" || c.Outside {
		t.Errorf("%+v", c)
	}
	p.json("/v1.0/chats/"+testChat+"/members", map[string]any{"value": members[:1]})
	p.wantChat(t, testChat, "", "teams_bad_request", 0, 0)
}

func TestAChatMessageNeedsAYes(t *testing.T) {
	p := newChatSender(t)
	for end, code := range map[mcpreg.HoldEnd]string{mcpreg.HoldDeclined: "teams_post_declined", mcpreg.HoldTimedOut: "teams_post_unanswered",
		mcpreg.HoldClosed: "teams_post_closed", mcpreg.HoldGone: "teams_post_cancelled"} {
		p.end = end
		p.wantChat(t, testChat, "", code, 1, 0)
	}
	p.end = mcpreg.HoldApproved
	p.wantChat(t, "self", "", "teams_bad_request", 0, 0)
	p.wantChat(t, testChannel, "", "teams_bad_request", 0, 0)

	// What changed while the card waited counts.
	base := "/v1.0/chats/" + testChat + "/members"
	before := p.routes[base]
	p.asked = func() {
		p.json(base, map[string]any{"value": []any{person("Me", testMember, testDirectory), person("Bob", "b", testDirectory), person("Eve", "e", otherDirectory)}})
	}
	p.wantChat(t, testChat, "", "teams_chat_changed", 1, 0)
	p.asked = func() { delete(p.routes, base) }
	p.wantChat(t, testChat, "", "teams_not_found", 1, 0)
	p.routes[base] = before
	p.asked = func() { p.bridge.app = postingOn }
	p.wantChat(t, testChat, "", "teams_chats_off", 1, 0)
	p.asked = nil
	p.wantChat(t, testChat, "", "teams_chats_off", 0, 0)
	p.bridge.app = chatsOn
	for _, scope := range []string{"Chat.Read", "ChatMessage.Send"} {
		update(t, func(s *secrets.Data) { s.Teams.Scope = scope })
		p.wantChat(t, testChat, "", "teams_chats_not_granted", 0, 0)
	}
	update(t, func(s *secrets.Data) { s.Teams.Scope = "Chat.Read ChatMessage.Send" })
	p.asked = func() { update(t, func(s *secrets.Data) { s.Teams.SignInID = "another" }) }
	p.wantChat(t, testChat, "", "teams_post_closed", 1, 0)
}

func TestALostAnswerToAChatMessageIsNotRepeated(t *testing.T) {
	p := newChatSender(t)
	for _, status := range []int{0, 500} {
		p.status = status
		p.wantChat(t, testChat, "", "teams_post_unknown", 1, 1)
	}
	p.status = http.StatusForbidden
	p.wantChat(t, testChat, "", "teams_post_refused", 1, 1)
}

func TestAScheduledRunCannotSendToOthers(t *testing.T) {
	s := newScheduled(t)
	s.bridge.app = strings.Replace(chatsOn, `"post":false`, `"post":true`, 1)
	update(t, func(d *secrets.Data) { d.Teams.Scope = "ChannelMessage.Send Chat.Read ChatMessage.Send" })
	s.wantChat(t, testChat, "", "teams_post_not_permitted", 0, 0)
	w := httptest.NewRecorder()
	HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
	var out toolsOut
	if _ = json.Unmarshal(w.Body.Bytes(), &out); !out.Run || out.ChatSend || !out.Self {
		t.Errorf("offered %+v", out)
	}
}
