package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamssignin"
)

type teamsBridgeHandler = func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView)

func TestTeamsRepliesOverTheBridge(t *testing.T) {
	f := newTeamsScheduleFixture(t)
	var (
		allow teamsBridgeHandler = func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
			return a.teamsRepliesAllow
		}
		keep teamsBridgeHandler = func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
			return a.teamsRepliesKeep
		}
		claim teamsBridgeHandler = func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
			return a.teamsReplyClaim
		}
		report teamsBridgeHandler = func(a gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
			return a.teamsReport
		}
	)
	ask := func(h teamsBridgeHandler, id, body string, code int, part string) {
		t.Helper()
		if w := f.internal(f.alice, h, id, body); w.Code != code || !strings.Contains(w.Body.String(), part) {
			t.Fatalf("%s: %d %s, want %d %s", body, w.Code, w.Body.String(), code, part)
		}
	}
	place := `"watch":"w1","session":"s1","account":"oid","team":"team","channel":"19:c@thread.tacv2"`
	allowed := func(ends time.Time) string {
		return fmt.Sprintf(`{%s,"clientId":%q,"directoryId":%q,"endsAt":%d}`, place, teamsTestClient, teamsTestDir, ends.Unix())
	}
	claimed := func(id, messages string) string {
		return fmt.Sprintf(`{"id":%q,%s,"notice":"3","root":"100","messages":%s}`, id, place, messages)
	}
	ask(claim, "", claimed("tr_reply001", `["101"]`), http.StatusOK, `"state":"denied"`)
	ask(allow, "", allowed(time.Now().Add(-time.Minute)), http.StatusBadRequest, "bad_request")
	ask(allow, "", allowed(time.Now().Add(40*24*time.Hour)), http.StatusBadRequest, "bad_request")
	ask(allow, "", allowed(time.Now().Add(time.Hour)), http.StatusOK, `"ok":true`)
	ask(claim, "", claimed("tr_reply001", `[]`), http.StatusBadRequest, "bad_request")
	ask(claim, "", claimed("tr_reply001", `["101"]`), http.StatusOK, `"startWithinMs":20000`)
	ask(claim, "", claimed("tr_reply002", `["101"]`), http.StatusOK, `"reason":"answered"`)
	// A reply that was never sent leaves its mentions to be answered.
	ask(report, "tr_reply001", `{"state":"refused","reason":"too_late"}`, http.StatusOK, "")
	ask(claim, "", claimed("tr_reply003", `["101"]`), http.StatusOK, `"state":"go"`)
	ask(report, "tr_reply003", `{"state":"posted","messageId":"900"}`, http.StatusOK, "")
	ask(claim, "", claimed("tr_reply004", `["101"]`), http.StatusOK, `"reason":"answered"`)

	ask(keep, "", `{}`, http.StatusBadRequest, "bad_request")
	ask(keep, "", `{"watches":["w1","w2"]}`, http.StatusOK, `{"watches":["w1"]}`)
	ask(keep, "", `{"watches":[]}`, http.StatusOK, `{"watches":[]}`)
	ask(claim, "", claimed("tr_reply005", `["102"]`), http.StatusOK, `"state":"denied"`)

	putTeamsApp(t, f.mcpClientFixture, teamsTestClient, "teams_post")
	ask(allow, "", allowed(time.Now().Add(time.Hour)), http.StatusForbidden, "teams_unattended_off")
	var app teamssignin.AppOut
	w := f.internal(f.alice, func(gitOAuthBridgeAPI) func(http.ResponseWriter, *http.Request, store.MembershipView) {
		return f.cfg.teams().AppState
	}, "", "")
	if json.Unmarshal(w.Body.Bytes(), &app) != nil || !app.Post || app.Unattended {
		t.Errorf("the app without the switch: %s", w.Body.String())
	}
}
