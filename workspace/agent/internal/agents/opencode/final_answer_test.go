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

func faCompact(reason, status string) string {
	return fmt.Sprintf(`{"id":"msg_c","type":"compaction","reason":%q,"status":%q,"time":{"created":1791931009500}}`, reason, status)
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
		{"compacted by hand after it", []string{faUser, done, faIdle, faCompact("manual", "completed"), faIdle}, "All done."},
		{"a failed compaction by hand after it", []string{faUser, done, faIdle, faCompact("manual", "failed"), faIdle}, "All done."},
		{"a compaction by hand runs", []string{faUser, done, faIdle, faCompact("manual", "running")}, ""},
		{"compacted on its own", []string{faUser, done, faCompact("auto", "completed"), faIdle}, ""},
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
		ans, _ := finalAnswerV2(msgs, true)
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

func TestFinalAnswerFromRecordedConversations(t *testing.T) {
	for _, file := range []string{"compaction-ok.messages.json", "compaction-failed.messages.json"} {
		_, m := v2Slot(t, file)
		if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "working ok:hello OK" {
			t.Errorf("%s: %+v %v", file, ans, ok)
		}
	}
}

// Another session of the same directory has the newer conversation.
func TestFinalAnswerIsOfTheSlotsOwnConversation(t *testing.T) {
	d, m := v2Slot(t, "")
	d.addSession(t, "ses_other", "", "1791931000500", "")
	d.messages["ses_other"] = []string{faUser, faSays("stop", "", `{"type":"text","text":"Of the other."}`), faIdle}
	sid := session.UUID(m.Dir, m.Name)

	sids.Remove(sid)
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "" {
		t.Errorf("no conversation recorded: %+v %v", ans, ok)
	}
	sids.Write(sid, "ses_gone")
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("the recorded conversation is gone: %+v", ans)
	}

	db := openTestStore(t)
	addStoreSession(t, db, "ses_other", "", 1791931000500, 1791931000500)
	var raw []json.RawMessage
	for _, s := range d.messages["ses_other"] {
		raw = append(raw, json.RawMessage(s))
	}
	addStoreMessages(t, db, "ses_other", raw)
	useTarget(t, deadDaemon(t))
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("gone from the store as well: %+v", ans)
	}
}

func TestFinalAnswerReadsOnlyTheNewestMessages(t *testing.T) {
	d, m := v2Slot(t, "")
	for i := range v2PageSize + 5 {
		d.messages["ses_a"] = append(d.messages["ses_a"], fmt.Sprintf(`{"id":"msg_0%d","type":"user","text":"old","time":{"created":1791931000001}}`, i))
	}
	d.messages["ses_a"] = append(d.messages["ses_a"], faUser, faSays("stop", "", `{"type":"text","text":"All done."}`), faIdle)
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "All done." || d.pages != 1 {
		t.Errorf("%+v %v after %d pages", ans, ok, d.pages)
	}
	for range finalAnswerTail {
		d.messages["ses_a"] = append(d.messages["ses_a"], faSwitch)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered without the end in sight: %+v", ans)
	}
}

// In a terminal the user can move on to a conversation that the slot does not know yet.
func TestFinalAnswerWaitsForAnUnclaimedConversation(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{faUser, faSays("stop", "", `{"type":"text","text":"All done."}`), faIdle}
	terminal := m
	terminal.Driver = ""
	useTarget(t, v2TargetFor(m)) // as for a pane on the shared daemon
	sid := session.UUID(m.Dir, m.Name)
	other := func(created int, parent, metadata string) {
		d.sessions["ses_new"] = fmt.Sprintf(`{"data":{"id":"ses_new","parentID":%q,"metadata":{%s},"time":{"created":%d,"updated":%d},"location":{"directory":"/work"}}}`, parent, metadata, created, created)
	}
	const before, after = 1791931008999, 1791931009001
	for _, c := range []struct {
		name             string
		created          int
		parent, metadata string
		want             string
	}{
		{"unclaimed", after, "", "", ""},
		{"claimed for this slot, not recorded yet", after, "", `"af.sid":"` + sid + `"`, ""},
		{"of another slot", after, "", `"af.sid":"other"`, "All done."},
		{"of a managed session", after, "", `"af.managed":"1"`, "All done."},
		{"a subagent's", after, "ses_a", "", "All done."},
		{"from before the answer", before, "", "", "All done."},
	} {
		other(c.created, c.parent, c.metadata)
		if ans, ok := (agentImpl{}).FinalAnswer(terminal); !ok || ans.Text != c.want {
			t.Errorf("%s: %+v %v, want %q", c.name, ans, ok, c.want)
		}
	}
	other(after, "", "")
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "All done." {
		t.Errorf("a managed session has no pane to switch in: %+v %v", ans, ok)
	}

	// Without the daemon nothing says whose a conversation is.
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1791931000000, 1791931000000)
	var raw []json.RawMessage
	for _, s := range d.messages["ses_a"] {
		raw = append(raw, json.RawMessage(s))
	}
	addStoreMessages(t, db, "ses_a", raw)
	useTarget(t, deadDaemon(t))
	if ans, ok := (agentImpl{}).FinalAnswer(terminal); !ok || ans.Text != "All done." {
		t.Errorf("store: %+v %v", ans, ok)
	}
	addStoreSession(t, db, "ses_new", "", after, after)
	if ans, ok := (agentImpl{}).FinalAnswer(terminal); !ok || ans.Text != "" {
		t.Errorf("store with a newer conversation: %+v %v", ans, ok)
	}
}

func TestFinalAnswerFromTheStoreReadsOnlyItsTail(t *testing.T) {
	_, m := v2Slot(t, "")
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1791931000000, 1791931000000)
	var raw []json.RawMessage
	for i := range finalAnswerTail {
		raw = append(raw, json.RawMessage(fmt.Sprintf(`{"id":"msg_0%d","type":"user","text":"old","time":{"created":1}}`, i)))
	}
	for _, s := range []string{faUser, faSays("stop", "", `{"type":"text","text":"All done."}`), faIdle} {
		raw = append(raw, json.RawMessage(s))
	}
	addStoreMessages(t, db, "ses_a", raw)
	useTarget(t, deadDaemon(t))
	broken := func(id string) {
		t.Helper()
		if _, err := db.Exec(`UPDATE session_message SET data = '{' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	broken("msg_00")
	broken(fmt.Sprintf("msg_0%d", finalAnswerTail-1)) // read, and before the answer
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "All done." {
		t.Errorf("old broken rows: %+v %v", ans, ok)
	}
	for i := range finalAnswerTail {
		if _, err := db.Exec(`INSERT INTO session_message VALUES (?, 'ses_a', 'model-switched', ?, 0, 0, '{}')`, fmt.Sprintf("msg_s%d", i), 1000+i); err != nil {
			t.Fatal(err)
		}
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered without the end in sight: %+v", ans)
	}
	if _, err := db.Exec(`DELETE FROM session_message WHERE seq >= 1000`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE session_part SET data = '{' WHERE message_id = 'msg_5'`); err != nil {
		t.Fatal(err)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("a broken part of the answer: %+v", ans)
	}
}
