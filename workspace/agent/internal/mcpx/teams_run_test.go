package mcpx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		asked = append(asked, r.Method+" "+r.URL.String())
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

	for _, tool := range teamsTools() {
		if teamsPaths[tool["name"].(string)] == "" {
			t.Errorf("%v has no route", tool["name"])
		}
	}
	if got := call("get_thread", `{"link":"https://t/?a=1&b=2","from_reply":7}`); got != answer {
		t.Errorf("answer = %q", got)
	}
	call("list_messages", `{"team":"t","channel":"c","limit":5}`)
	want := "GET /connections/teams/thread?from_reply=7&link=https%3A%2F%2Ft%2F%3Fa%3D1%26b%3D2|GET /connections/teams/messages?channel=c&limit=5&team=t"
	if got := strings.Join(asked, "|"); got != want {
		t.Errorf("asked %s", got)
	}
	if got := call("post_message", `{}`); !strings.HasPrefix(got, "refused: unknown tool") {
		t.Errorf("an unknown tool = %q", got)
	}
	status, answer = 409, `{"error":{"code":"teams_not_connected","message":"connect first"}}`
	if got := call("list_teams", `{}`); got != "error: connect first" {
		t.Errorf("refusal = %q", got)
	}
}
