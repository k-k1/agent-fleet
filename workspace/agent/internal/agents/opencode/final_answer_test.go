package opencode

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	faUser   = `{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`
	faIdle   = `{"id":"msg_9","type":"idle","outcome":"succeeded","time":{"created":1791931009000}}`
	faSwitch = `{"id":"msg_a","type":"model-switched","time":{"created":1791931010000}}`
)

func faSays(finish, more string, content string) string {
	return fmt.Sprintf(`{"id":"msg_5","type":"assistant","finish":%q,"time":{"created":1791931000002,"completed":1791931008000}%s,"content":[%s]}`, finish, more, content)
}

func TestFinalAnswerV2(t *testing.T) {
	const text = `{"type":"text","text":"All done."}`
	done := faSays("stop", "", `{"type":"reasoning","text":"hm"},`+text)
	for _, c := range []struct {
		name string
		msgs []string
		want string
	}{
		{"completed", []string{faUser, done, faIdle}, "All done."},
		{"a switch after the end", []string{faUser, done, faIdle, faSwitch}, "All done."},
		{"no end on record", []string{faUser, done}, ""},
		{"interrupted", []string{faUser, done, `{"id":"msg_9","type":"idle","outcome":"interrupted","time":{"created":1791931009000}}`}, ""},
		{"failed", []string{faUser, done, `{"id":"msg_9","type":"idle","outcome":"succeeded","error":{"type":"x"},"time":{"created":1791931009000}}`}, ""},
		{"the answer failed", []string{faUser, faSays("stop", `,"error":{"type":"aborted"}`, text), faIdle}, ""},
		{"cut off at the length limit", []string{faUser, faSays("length", "", text), faIdle}, ""},
		{"ended on a tool call", []string{faUser, faSays("stop", "", text+`,{"type":"tool","id":"c","name":"bash"}`), faIdle}, ""},
		{"the answer is still written", []string{faUser, `{"id":"msg_5","type":"assistant","finish":"stop","time":{"created":1791931000002},"content":[` + text + `]}`, faIdle}, ""},
		{"overtaken", []string{faUser, done, faIdle, `{"id":"msg_b","type":"user","text":"more","time":{"created":1791931010000}}`}, ""},
		{"the turn after it said nothing", []string{faUser, done, faIdle, `{"id":"msg_b","type":"user","text":"more","time":{"created":1791931010000}}`, faIdle}, ""},
		{"two ends in a row", []string{faUser, done, faIdle, faIdle}, ""},
		{"nothing", nil, ""},
	} {
		var msgs []v2Msg
		for _, raw := range c.msgs {
			var msg v2Msg
			if err := json.Unmarshal([]byte(raw), &msg); err != nil {
				t.Fatal(err)
			}
			msgs = append(msgs, msg)
		}
		ans := finalAnswerV2(msgs)
		if ans.Text != c.want {
			t.Errorf("%s: %q, want %q", c.name, ans.Text, c.want)
		}
		if c.want != "" && !ans.At.Equal(time.UnixMilli(1791931009000)) {
			t.Errorf("%s: at %v", c.name, ans.At)
		}
	}
}

func TestFinalAnswerFromTheDaemonAndTheStore(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{faUser, faSays("stop", "", `{"type":"text","text":"All done."}`), faIdle}
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "All done." {
		t.Errorf("daemon: %+v %v", ans, ok)
	}

	db := openTestStore(t)
	addStoreSession(t, db, "ses_b", "", 1791931000000, 1791931000000)
	var raw []json.RawMessage
	for _, s := range d.messages["ses_a"] {
		raw = append(raw, json.RawMessage(s))
	}
	addStoreMessages(t, db, "ses_b", raw)
	useTarget(t, deadDaemon(t))
	sids.Write(session.UUID(m.Dir, m.Name), "ses_b")
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "All done." {
		t.Errorf("store: %+v %v", ans, ok)
	}
	// A row that does not decode may be the next prompt.
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_z', 'ses_b', 'user', 99, 0, 0, '{')`); err != nil {
		t.Fatal(err)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered over a row it could not read: %+v", ans)
	}
}
