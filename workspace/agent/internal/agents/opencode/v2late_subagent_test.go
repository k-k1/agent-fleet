package opencode

import (
	"fmt"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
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

// openIn is the ids of a reading's open turns.
func openIn(turns []transcript.Turn) string {
	var out []string
	for _, tn := range turns {
		if tn.Open {
			out = append(out, tn.AnchorID)
		}
	}
	return strings.Join(out, " ")
}

// backgroundSlot is a slot whose first answer started a subagent that has answered twice since; msgs
// is what the conversation did after that first answer ended.
func backgroundSlot(t *testing.T, msgs ...string) (*v2Daemon, session.Meta) {
	t.Helper()
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = append([]string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		v2Answer("msg_2", 1791931000002, 1, "ses_kid"),
		`{"id":"msg_3","type":"idle","outcome":"succeeded","time":{"created":1791931000004}}`,
	}, msgs...)
	d.addSession(t, "ses_kid", "ses_a", "1791931000003", "")
	d.messages["ses_kid"] = []string{
		`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931000005}}`,
		v2Answer("msg_c2", 1791931000030, 2, ""),
		`{"id":"msg_c3","type":"user","text":"another task","time":{"created":1791931000040}}`,
		v2Answer("msg_c4", 1791931000041, 2, ""),
		`{"id":"msg_c5","type":"idle","outcome":"succeeded","time":{"created":1791931000050}}`,
	}
	return d, m
}

// The answer to the newest prompt is not in the reading while its step shows nothing, and it sorts
// ahead of what a subagent said since. The ledger's reading holds those turns; /output's does not,
// or it would re-send them on every poll.
func TestV2SubagentTurnsWaitForAnAnswerThatDoesNotShow(t *testing.T) {
	const (
		prompt = `{"id":"msg_4","type":"user","text":"meanwhile","time":{"created":1791931000010}}`
		empty  = `{"id":"msg_5","type":"assistant","time":{"created":1791931000011},"content":[]}`
		idle   = `{"id":"msg_6","type":"idle","outcome":"interrupted","time":{"created":1791931000060}}`
	)
	for _, tc := range []struct {
		name          string
		msgs          []string
		active        []string
		ledger, shown string
	}{
		{"an empty step", []string{prompt, empty}, []string{"ses_a"}, "msg_c2", ""},
		{"no step yet", []string{prompt}, []string{"ses_a"}, "msg_c2", ""},
		{"the step shows", []string{prompt, v2Answer("msg_5", 1791931000011, 4, "")}, []string{"ses_a"}, "msg_5", "msg_5"},
		{"ended with nothing", []string{prompt, empty, idle}, []string{"ses_a"}, "", ""},
		{"left behind by a server that is gone", []string{prompt, empty}, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, m := backgroundSlot(t, tc.msgs...)
			d.active = tc.active
			if got := openIn(usageTurns(m)); got != tc.ledger {
				t.Errorf("the ledger's reading: open = %q, want %q", got, tc.ledger)
			}
			td, _ := readTranscript(m)
			if len(td.Turns) == 0 {
				t.Fatal("control: nothing read")
			}
			if got := openIn(td.Turns); got != tc.shown {
				t.Errorf("the transcript: open = %q, want %q", got, tc.shown)
			}
		})
	}
}

// A manual compaction comes after the answer's idle message, and its cost joins that answer's row
// once it ends.
func TestV2AnswerWaitsForARunningCompaction(t *testing.T) {
	compaction := func(id string, at int64, status string) string {
		return fmt.Sprintf(`{"id":%q,"type":"compaction","status":%q,"reason":"manual","time":{"created":%d}}`, id, status, at)
	}
	turn := []string{
		`{"id":"msg_4","type":"user","text":"meanwhile","time":{"created":1791931000010}}`,
		v2Answer("msg_5", 1791931000011, 4, ""),
		`{"id":"msg_6","type":"idle","outcome":"succeeded","time":{"created":1791931000013}}`,
	}
	running := compaction("msg_7", 1791931000014, "running")
	for _, tc := range []struct {
		name   string
		msgs   []string
		active []string
		want   string
	}{
		{"running", []string{running}, []string{"ses_a"}, "msg_5"},
		{"completed, and still listed", []string{compaction("msg_7", 1791931000014, "completed")}, []string{"ses_a"}, ""},
		{"left behind by a server that is gone", []string{running}, nil, ""},
		{"left behind, and a later one has ended", []string{running, compaction("msg_8", 1791931000015, "failed")}, []string{"ses_a"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, m := backgroundSlot(t, append(turn[:3:3], tc.msgs...)...)
			d.active = tc.active
			if got := openIn(usageTurns(m)); got != tc.want {
				t.Errorf("the ledger's reading: open = %q, want %q", got, tc.want)
			}
			td, _ := readTranscript(m)
			if got := openIn(td.Turns); got != "" {
				t.Errorf("the transcript: open = %q, want none", got)
			}
		})
	}

	// One that ends between the messages and the list of what runs is not listed.
	d, m := backgroundSlot(t, append(turn[:3:3], running)...)
	d.active = []string{"ses_a"}
	d.onActive = func() {
		d.messages["ses_a"][6] = `{"id":"msg_7","type":"compaction","status":"completed","reason":"manual","cost":8,"time":{"created":1791931000014}}`
		d.active = nil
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
	if cost != 13 {
		t.Fatalf("the conversation reads $%v, want $13 with the compaction's $8", cost)
	}
}

// With the list of what runs unreadable nothing can be marked, so an ordinary pass must not record
// the reading; the figures recomputed on every read still get it. A settle has no later pass.
func TestV2UsageIsNotRecordedWhenTheRunningListFails(t *testing.T) {
	d, m := backgroundSlot(t)
	src, _ := agentImpl{}.UsageSource(m)
	if turns, ok := src.Turns(); !ok || len(turns) == 0 {
		t.Fatalf("control: ok = %v, %d turns", ok, len(turns))
	}
	d.activeSt = 500
	if turns, ok := src.Turns(); ok || len(turns) == 0 {
		t.Errorf("an ordinary pass: ok = %v, %d turns, want the turns and not ok", ok, len(turns))
	}
	if got, ok := settle(t, m); !ok || len(got) == 0 {
		t.Errorf("a settle: ok = %v, %v", ok, got)
	}
}
