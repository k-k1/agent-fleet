package opencode

import (
	"fmt"
	"strings"
	"testing"
)

// v2Answer is a finished assistant message with a cost; the tool call, when set, starts a subagent.
func v2Answer(id string, created int64, cost float64, kid string) string {
	call := ""
	if kid != "" {
		call = fmt.Sprintf(`,{"type":"tool","id":"call_%s","name":"subagent","state":{"status":"completed","input":{},"metadata":{"sessionID":%q}}}`, kid, kid)
	}
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d,"completed":%d},"cost":%v,`+
		`"model":{"id":"m","providerID":"stub"},"tokens":{"input":10,"output":5,"cache":{"read":0,"write":0}},`+
		`"content":[{"type":"text","text":"ok"}%s]}`, id, created, created+1, cost, call)
}

// A subagent whose record answers 404 has no creation time, yet its messages still come back, with
// the parent's copied among them. The call that started it dates the copies: nothing the child
// wrote is older than the message that called it.
func TestV2SubagentWithoutRecordIsNotBilledForCopiedMessages(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_2", 1791931000002, 1, "ses_kid"),
	}
	// ses_kid is never added as a session: its record is a 404.
	d.messages["ses_kid"] = []string{
		`{"id":"msg_c0","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_c1", 1791931000002, 1, ""), // the parent's answer, copied under a new id
		`{"id":"msg_c2","type":"user","text":"child task","time":{"created":1791931000004}}`,
		v2Answer("msg_c3", 1791931000005, 2, ""),
	}
	var total float64
	for _, tn := range usageTurns(m) {
		total += tn.CostUSD
	}
	if total != 3 { // the parent's 1 and the child's own 2, not the copy's 1 again
		t.Fatalf("billed %v, want 3 (the copied message counted again?)", total)
	}
}

// A record that answers keeps the exact creation time; the call's time is only the fallback.
func TestV2SubagentWithRecordKeepsItsCreationTime(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_2", 1791931000002, 1, "ses_kid"),
	}
	d.addSession(t, "ses_kid", "ses_a", "1791931000004", "")
	d.messages["ses_kid"] = []string{
		v2Answer("msg_c1", 1791931000003, 1, ""), // made after the call, before the child existed: a copy
		`{"id":"msg_c2","type":"user","text":"child task","time":{"created":1791931000004}}`,
		v2Answer("msg_c3", 1791931000005, 2, ""),
	}
	var total float64
	for _, tn := range usageTurns(m) {
		total += tn.CostUSD
	}
	if total != 3 {
		t.Fatalf("billed %v, want 3", total)
	}
}

// The conversation's own newest answer can still be written while a subagent turn after it is
// there: it is open (msg_3 is a step of the run that starts at msg_2, so the turn carries msg_2's id), so the usage fold records neither it nor anything behind it.
func TestV2RunningParentAnswerIsOpenBehindASubagentTurn(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_2", 1791931000002, 1, "ses_kid"),
		`{"id":"msg_3","type":"assistant","time":{"created":1791931000010},"content":[{"type":"text","text":"still writing"}]}`,
	}
	d.addSession(t, "ses_kid", "ses_a", "1791931000003", "")
	d.messages["ses_kid"] = []string{
		`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931000004}}`,
		v2Answer("msg_c2", 1791931000012, 2, ""), // created after the parent's open answer
	}
	open := func() string {
		var out []string
		for _, tn := range usageTurns(m) {
			if tn.Open {
				out = append(out, tn.AnchorID)
			}
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		name   string
		active []string
		want   string
	}{
		{"the parent runs", []string{"ses_a"}, "msg_2"},
		{"the parent and the child run", []string{"ses_a", "ses_kid"}, "msg_2 msg_c2"},
		{"nothing runs", nil, ""},
	} {
		d.active = tc.active
		if got := open(); got != tc.want {
			t.Errorf("%s: open = %q, want %q", tc.name, got, tc.want)
		}
	}
	// Running with no subagent turn behind it is the trailing turn the fold already holds.
	d.active = []string{"ses_a"}
	d.messages["ses_kid"] = []string{}
	if got := open(); got != "" {
		t.Errorf("no subagent turn behind it: open = %q, want none", got)
	}
}

// Between two steps of the caller nothing is being written, and the next step joins the turn that
// is already there. It is open until its execution ends, not only while a step lacks its end.
func TestV2RunningParentAnswerIsOpenBetweenTwoSteps(t *testing.T) {
	d, m := v2Slot(t, "")
	steps := []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_2", 1791931000002, 1, "ses_kid"),
	}
	idle := `{"id":"msg_9","type":"idle","outcome":"succeeded","time":{"created":1791931000020}}`
	d.addSession(t, "ses_kid", "ses_a", "1791931000003", "")
	d.messages["ses_kid"] = []string{
		`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931000004}}`,
		v2Answer("msg_c2", 1791931000005, 2, ""),
	}
	for _, tc := range []struct {
		name   string
		msgs   []string
		active []string
		want   string
	}{
		{"between two steps", steps, []string{"ses_a"}, "msg_2"},
		{"ended, and still listed", append(steps[:2:2], idle), []string{"ses_a"}, ""},
		{"left behind by a server that is gone", steps, nil, ""},
	} {
		d.messages["ses_a"], d.active = tc.msgs, tc.active
		var open []string
		for _, tn := range usageTurns(m) {
			if tn.Open {
				open = append(open, tn.AnchorID)
			}
		}
		if got := strings.Join(open, " "); got != tc.want {
			t.Errorf("%s: open = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The messages are read before the list of what runs. An execution that ends in between is not
// listed, so what the first read lacked has to be read again: nothing marks that answer as open.
func TestV2AnswerFinishedBeforeTheListIsReadWhole(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_2", 1791931000002, 1, "ses_kid"),
	}
	d.addSession(t, "ses_kid", "ses_a", "1791931000003", "")
	d.messages["ses_kid"] = []string{`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931000004}}`}
	d.active = []string{"ses_a", "ses_kid"}
	d.onActive = func() {
		d.messages["ses_a"] = append(d.messages["ses_a"], v2Answer("msg_3", 1791931000010, 4, ""),
			`{"id":"msg_9","type":"idle","outcome":"succeeded","time":{"created":1791931000020}}`)
		d.active = []string{"ses_kid"}
	}
	var cost float64
	for _, tn := range usageTurns(m) {
		if !tn.Sidechain {
			cost += tn.CostUSD
		}
	}
	if d.onActive != nil {
		t.Fatal("control: the list was never asked for")
	}
	if cost != 5 {
		t.Fatalf("the finished answer reads $%v, want both steps' $5", cost)
	}
}
