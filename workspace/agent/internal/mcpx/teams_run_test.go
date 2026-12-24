package mcpx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestTeamsServerAsksTheAgent(t *testing.T) {
	var asked []string
	status, answer := 200, `{"link":"https://x/?a=1&b=2"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-agent" {
			t.Error("no Agent token")
		}
		b, _ := io.ReadAll(r.Body)
		asked = append(asked, strings.TrimSpace(r.Method+" "+r.URL.String()+" "+string(b)))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	t.Setenv("AGENT_ADDR", ":"+u.Port())
	t.Setenv("AGENT_TOKEN", "synthetic-agent")

	call := func(name, args string) string {
		t.Helper()
		var resp struct {
			Result struct {
				IsError bool                    `json:"isError"`
				Content []struct{ Text string } `json:"content"`
			} `json:"result"`
			Error struct{ Message string } `json:"error"`
		}
		b := teamsServer().Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`))
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Result.Content) == 0 {
			return "refused: " + resp.Error.Message
		}
		if resp.Result.IsError {
			return "error: " + resp.Result.Content[0].Text
		}
		return resp.Result.Content[0].Text
	}

	for _, tool := range append(append(teamsTools(), teamsMentionsTool()), teamsChatTools()...) {
		if teamsPaths[tool["name"].(string)] == "" {
			t.Errorf("%v has no route", tool["name"])
		}
	}
	if got := call("get_thread", `{"link":"https://t/?a=1&b=2","after":"7"}`); got != answer {
		t.Errorf("answer = %q", got)
	}
	call("list_messages", `{"team":"t","channel":"c","limit":5}`)
	call("search_mentions", `{"since":"2026-01-01","limit":3}`)
	want := "GET /connections/teams/thread?after=7&link=https%3A%2F%2Ft%2F%3Fa%3D1%26b%3D2|GET /connections/teams/messages?channel=c&limit=5&team=t|GET /connections/teams/mentions?limit=3&since=2026-01-01"
	if got := strings.Join(asked, "|"); got != want {
		t.Errorf("asked %s", got)
	}
	if got := call("delete_message", `{}`); !strings.HasPrefix(got, "refused: unknown tool") {
		t.Errorf("an unknown tool = %q", got)
	}

	answer, asked = `{"post":true}`, nil
	if got := call("reply_to_thread", `{"link":"https://t/","text":"hi <b>"}`); got != answer {
		t.Errorf("reply = %q", got)
	}
	if got := strings.Join(asked, "|"); got != `POST /connections/teams/post {"tool":"reply_to_thread","link":"https://t/","text":"hi \u003cb\u003e"}` {
		t.Errorf("asked %s", got)
	}
	names := func() string {
		var out []string
		for _, tool := range teamsServer().Offered(context.Background())[len(teamsTools()):] {
			out = append(out, tool["name"].(string))
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "post_message reply_to_thread" {
		t.Errorf("offered %q", got)
	}
	schema := func() string {
		b, _ := json.Marshal(teamsServer().Offered(context.Background())[len(teamsTools()):])
		return string(b)
	}
	if strings.Contains(schema(), `"files"`) {
		t.Error("files are offered where they are not allowed")
	}
	answer = `{"post":true,"files":true}`
	if n := strings.Count(schema(), `"files"`); n != 2 {
		t.Errorf("files are offered by %d tools", n)
	}
	t.Chdir(t.TempDir())
	dir, _ := os.Getwd()
	asked = nil
	call("post_message", `{"team":"t","channel":"c","text":"x","files":["out/r.pdf","/a/b.md"]}`)
	if got := strings.Join(asked, "|"); !strings.Contains(got, `"files":["`+dir+`/out/r.pdf","/a/b.md"]`) {
		t.Errorf("asked %s", got)
	}
	answer = `{"post":true,"run":true}`
	if got := names(); got != "post_message reply_to_thread nothing_to_post" {
		t.Errorf("a scheduled run is offered %q", got)
	}
	answer = `{"post":true,"replies":true}`
	if got := names(); got != "post_message reply_to_thread allow_replies" {
		t.Errorf("with allowed replies %q", got)
	}
	asked = nil
	call("allow_replies", `{"watch":"w1"}`)
	if got := strings.Join(asked, "|"); got != `POST /connections/teams/replies {"watch":"w1"}` {
		t.Errorf("asked %s", got)
	}
	answer = `{"post":false,"mentions":true}`
	if got := names(); got != "search_mentions" {
		t.Errorf("with the search alone %q", got)
	}
	answer = `{"chats":true,"self":true}`
	if got := names(); got != "list_chats read_chat send_to_self" {
		t.Errorf("with chats %q", got)
	}
	answer = `{"chats":true,"self":true,"chatSend":true}`
	if got := names(); got != "list_chats read_chat send_to_self send_to_chat" {
		t.Errorf("with sending %q", got)
	}
	asked = nil
	call("send_to_chat", `{"chat":"19:x@thread.v2","quote":"7","text":"hi"}`)
	if got := strings.Join(asked, "|"); got != `POST /connections/teams/chat {"chat":"19:x@thread.v2","quote":"7","text":"hi"}` {
		t.Errorf("asked %s", got)
	}
	answer = `{"run":true,"self":true}`
	if got := names(); got != "send_to_self nothing_to_post" {
		t.Errorf("a run for the own chat is offered %q", got)
	}
	asked = nil
	call("list_chats", `{"name":"Al"}`)
	call("read_chat", `{"chat":"self","before":"b"}`)
	call("send_to_self", `{"text":"hi","link":"x"}`)
	if got := strings.Join(asked, "|"); got != `GET /connections/teams/chats?name=Al|GET /connections/teams/chat?before=b&chat=self|POST /connections/teams/self {"text":"hi"}` {
		t.Errorf("asked %s", got)
	}
	asked = nil
	call("nothing_to_post", `{}`)
	if got := strings.Join(asked, "|"); got != "POST /connections/teams/nothing {}" {
		t.Errorf("asked %s", got)
	}
	status, answer = 409, `{"error":{"code":"teams_not_connected","message":"connect first"}}`
	if got := call("list_teams", `{}`); got != "error: connect first" {
		t.Errorf("refusal = %q", got)
	}
	if names() != "" {
		t.Error("the posting tools are offered though the Agent did not say so")
	}
	srv.Close()
	if _, err := askTeams(context.Background(), http.MethodPost, "/connections/teams/post", []byte("{}")); err == nil || !strings.Contains(err.Error(), "Do NOT send it again") {
		t.Errorf("a lost answer to a post = %v", err)
	}
	if _, err := askTeams(context.Background(), http.MethodPost, teamsChatSendPath, []byte("{}")); err == nil || !strings.Contains(err.Error(), "Do NOT send it again") {
		t.Errorf("a lost answer to a chat message = %v", err)
	}
	if _, err := askTeams(context.Background(), http.MethodGet, teamsChatSendPath+"?chat=self", nil); err == nil || strings.Contains(err.Error(), "send it again") {
		t.Errorf("a lost answer to reading a chat = %v", err)
	}
	if _, err := askTeams(context.Background(), http.MethodPost, teamsSelfPath, []byte("{}")); err == nil || !strings.Contains(err.Error(), "Do NOT send it again") {
		t.Errorf("a lost answer to a message to oneself = %v", err)
	}
}
