package opencode

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// writerSince stands in for the process that could be writing the store; a zero time is none.
func writerSince(t *testing.T, at *int64) {
	t.Helper()
	prev := storeWriterStart
	storeWriterStart = func(session.Meta) (time.Time, bool) { return time.UnixMilli(*at), *at != 0 }
	t.Cleanup(func() { storeWriterStart = prev })
}

// The store does not say what runs. A subagent whose conversation is unfinished is marked as
// still growing only while the process that could be writing it was already there when its newest
// message was made: a killed server leaves it unfinished for good.
func TestV2StoreMarksAnUnfinishedSubagent(t *testing.T) {
	const (
		prompt = `{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931541420}}`
		step   = `{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"time":{"created":1791931541430},"content":[{"type":"text","text":"hi from the child"}]}`
		ended  = `{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"time":{"created":1791931541430,"completed":1791931541440},"content":[{"type":"text","text":"hi from the child"}]}`
		before = int64(1791931541000)
		after  = int64(1791931600000)
	)
	idle := func(outcome string) string {
		return `{"id":"msg_c3","type":"idle","outcome":"` + outcome + `","time":{"created":1791931541450}}`
	}
	for _, tc := range []struct {
		name   string
		child  []string
		writer int64
		open   bool
	}{
		{"a step being written", []string{prompt, step}, before, true},
		{"between two steps", []string{prompt, ended}, before, true},
		{"the prompt alone", []string{prompt}, before, true},
		{"succeeded", []string{prompt, ended, idle("succeeded")}, before, false},
		{"failed", []string{prompt, ended, idle("failed")}, before, false},
		{"interrupted", []string{prompt, step, idle("interrupted")}, before, false},
		{"ended, and compacting", []string{prompt, ended, idle("succeeded"),
			`{"id":"msg_c4","type":"compaction","status":"running","reason":"manual","time":{"created":1791931541460}}`}, before, false},
		{"left behind by a server that is gone", []string{prompt, step}, after, false},
		{"nothing is running", []string{prompt, step}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			_, m, parent, child := subagentConversation(t, tc.child)
			storeSubagentConversation(t, parent, child, tc.child)
			useTarget(t, deadDaemon(t))
			writer := tc.writer
			writerSince(t, &writer)
			got, _ := readTranscript(m)
			var sides, open int
			for i, tn := range got.Turns {
				if tn.Sidechain {
					sides++
				}
				if tn.Open {
					open++
					if !tn.Sidechain || (i+1 < len(got.Turns) && got.Turns[i+1].Sidechain) {
						t.Errorf("turn %d is open, want only the subagent's newest", i)
					}
				}
			}
			if sides == 0 {
				t.Fatalf("control: no subagent turn read: %+v", got.Turns)
			}
			if want := map[bool]int{true: 1}[tc.open]; open != want {
				t.Errorf("open turns = %d, want %d", open, want)
			}
			// The usage ledger's reading is held back the same.
			var held int
			for _, tn := range usageTurnsV2(v2TargetFor(m), m) {
				if tn.Open {
					held++
				}
			}
			if held != open {
				t.Errorf("the ledger's reading has %d open turns, the transcript's %d", held, open)
			}
		})
	}
}

// The turns of an unchanged conversation are kept between reads, and the writer can go away
// without a row changing: the mark has to go with it.
func TestV2StoreMarkGoesWithTheWriter(t *testing.T) {
	childMsgs := []string{
		`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931541420}}`,
		`{"id":"msg_c2","type":"assistant","time":{"created":1791931541430},"content":[{"type":"text","text":"hi"}]}`,
	}
	t.Setenv("HOME", t.TempDir())
	_, m, parent, child := subagentConversation(t, childMsgs)
	storeSubagentConversation(t, parent, child, childMsgs)
	useTarget(t, deadDaemon(t))
	writer := int64(1791931541000)
	writerSince(t, &writer)
	open := func() (n int) {
		got, _ := readTranscript(m)
		for _, tn := range got.Turns {
			if tn.Open {
				n++
			}
		}
		return n
	}
	for i, step := range []struct {
		writer int64
		want   int
	}{{1791931541000, 1}, {0, 0}, {1791931541000, 1}} {
		writer = step.writer
		if got := open(); got != step.want {
			t.Fatalf("read %d: open turns = %d, want %d", i, got, step.want)
		}
	}
}

// The caller's own answer can still be written with its subagent's turns behind it, after the
// subagent has ended. It is held too, and that mark alone goes with the writer.
func TestV2StoreMarksTheWritingCaller(t *testing.T) {
	childMsgs := []string{
		`{"id":"msg_c1","type":"user","text":"child task","time":{"created":1791931541420}}`,
		`{"id":"msg_c2","type":"assistant","time":{"created":1791931541430,"completed":1791931541440},"content":[{"type":"text","text":"hi"}]}`,
		`{"id":"msg_c3","type":"idle","outcome":"succeeded","time":{"created":1791931541450}}`,
	}
	t.Setenv("HOME", t.TempDir())
	_, m, _, child := subagentConversation(t, childMsgs)
	parent := []json.RawMessage{
		json.RawMessage(`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931541400}}`),
		json.RawMessage(`{"id":"msg_2","type":"assistant","time":{"created":1791931541410},"content":[` +
			`{"type":"tool","id":"call_1","name":"subagent","state":{"status":"running","input":{},"metadata":{"sessionID":"` + child + `"}}}]}`),
	}
	storeSubagentConversation(t, parent, child, childMsgs)
	useTarget(t, deadDaemon(t))
	var writer int64
	writerSince(t, &writer)
	for i, step := range []struct {
		writer int64
		want   string
	}{{1791931541000, "msg_2"}, {0, ""}, {1791931600000, ""}, {1791931541000, "msg_2"}} {
		writer = step.writer
		got, _ := readTranscript(m)
		var open string
		for _, tn := range got.Turns {
			if tn.Open {
				open += tn.AnchorID
			}
		}
		if open != step.want {
			t.Fatalf("read %d: open = %q, want %q", i, open, step.want)
		}
	}
}

// A daemon that is hung or cut off still holds its port, so it is found as the writer; a port
// nobody listens on has none.
func TestV2StoreWriterOfTheSharedServe(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	// The trailing slash is one the serve's own start accepts.
	t.Setenv(serveAddrEnv, "http://"+l.Addr().String()+"/")
	m := session.Meta{Name: "v2writer", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
	if pid, ok := storeWriterPID(m); !ok || pid != os.Getpid() {
		t.Fatalf("writer = (%d, %v), want this process", pid, ok)
	}
	if start, ok := storeWriterStart(m); !ok || start.After(time.Now()) {
		t.Fatalf("writer start = (%v, %v)", start, ok)
	}
	l.Close()
	if pid, ok := storeWriterPID(m); ok {
		t.Fatalf("writer = %d with nothing listening", pid)
	}
}

// Each kind of slot has its own writer, and a listener on the shared serve's port is the writer of
// only the slots that serve holds.
func TestV2StoreWriterFollowsTheSlotsServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	t.Setenv(serveAddrEnv, "http://"+l.Addr().String())

	// A Terminal pane attached to the shared serve.
	tui := session.Meta{Name: "v2writertui", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI}
	sid := session.UUID(tui.Dir, tui.Name)
	markSlotMode(sid, modeShared)
	t.Cleanup(func() { slotModes.Remove(sid) })
	if pid, ok := storeWriterPID(tui); !ok || pid != os.Getpid() {
		t.Errorf("shared Terminal writer = (%d, %v), want the listener", pid, ok)
	}

	// A session on a route has its own server: while that is down, nothing writes.
	routed := session.Meta{Name: "v2writerroute", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged, Route: &routes.Selection{}}
	if pid, ok := storeWriterPID(routed); ok {
		t.Errorf("routed writer = %d with its server down, want none", pid)
	}
	rs := &routeServe{name: routed.Name, up: true, cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}
	routeServes.mu.Lock()
	routeServes.byName[routed.Name] = rs
	routeServes.mu.Unlock()
	t.Cleanup(func() {
		routeServes.mu.Lock()
		delete(routeServes.byName, routed.Name)
		routeServes.mu.Unlock()
	})
	l.Close()
	if pid, ok := storeWriterPID(routed); !ok || pid != os.Getpid() {
		t.Errorf("routed writer = (%d, %v), want its own server", pid, ok)
	}
}

// The fold reads a conversation the slot has left by its id, wherever the slot is now.
func TestV2ConversationUsageReadsTheNamedConversation(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		`{"id":"msg_2","type":"assistant","time":{"created":1791931000002,"completed":1791931000003},"content":[{"type":"tool","id":"call_s","name":"subagent","state":{"status":"completed","input":{},"metadata":{"sessionID":"ses_kid"}}}]}`,
	}
	d.addSession(t, "ses_kid", "ses_a", "1791931000002", "")
	d.messages["ses_kid"] = []string{`{"id":"msg_c1","type":"user","text":"child work","time":{"created":1791931000004}}`}
	// A reading says whether it is of the recorded conversation.
	turns, _ := readUsageV2(v2TargetFor(m), m)
	if len(turns) == 0 || turns[0].Conv != "ses_a" || !turns[0].ConvRecorded {
		t.Fatalf("recorded reading: %+v", turns)
	}
	sids.Write(session.UUID(m.Dir, m.Name), "")
	if turns, _ := readUsageV2(v2TargetFor(m), m); len(turns) == 0 || turns[0].ConvRecorded {
		t.Fatalf("a conversation found by directory: %+v", turns)
	}
	// The slot is on a new conversation.
	d.addSession(t, "ses_b", "", "1791931900000", "")
	d.messages["ses_b"] = []string{}
	sids.Write(session.UUID(m.Dir, m.Name), "ses_b")

	read := func(id string) agents.ConversationUsage {
		t.Helper()
		return agentImpl{}.ConversationUsage(m, id)
	}
	if got := (agentImpl{}).RecordedConversation(m); got != "ses_b" {
		t.Fatalf("recorded = %q", got)
	}

	d.active = []string{"ses_kid"}
	r := read("ses_a")
	if !r.OK || !r.Live || r.Unsure || len(r.Turns) == 0 {
		t.Fatalf("running subagent: %+v", r)
	}
	open := 0
	for _, tn := range r.Turns {
		if tn.Conv != "ses_a" {
			t.Errorf("turn %q is of %q", tn.AnchorID, tn.Conv)
		}
		if tn.Open {
			open++
		}
	}
	if open != 1 {
		t.Errorf("open turns = %d, want the running subagent's newest", open)
	}

	// The newest record dates the conversation, not the newest turn's start.
	d.active = nil
	d.messages["ses_kid"] = []string{
		`{"id":"msg_c1","type":"user","text":"child work","time":{"created":1791931000004}}`,
		`{"id":"msg_c2","type":"assistant","time":{"created":1791931000005,"completed":1791931900009},"content":[{"type":"text","text":"done"}]}`,
	}
	if r := read("ses_a"); !r.OK || r.Live || r.Unsure || r.LastActive.UnixMilli() != 1791931900009 {
		t.Fatalf("finished: %+v", r)
	}

	// Without the daemon's list nothing says the conversation finished.
	d.activeSt = 500
	if r := read("ses_a"); !r.OK || !r.Unsure {
		t.Fatalf("no active list: %+v", r)
	}
	d.activeSt = 0

	failRequests(d, 500, onPath("/api/session/ses_a"))
	if r := read("ses_a"); r.OK {
		t.Fatalf("a daemon that fails: %+v", r)
	}
}

// A paid call with nothing to show keeps the fraction of its time, as a shown answer does: the
// usage fold bounds a takeover by it.
func TestV2CostOnlyCallKeepsTheFraction(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791931000001}}`,
		`{"id":"msg_2","type":"assistant","cost":0.5,"time":{"created":1791931000702,"completed":1791931000703},"content":[]}`,
	}
	turns, _ := readUsageV2(v2TargetFor(m), m)
	for _, tn := range turns {
		if tn.CostOnly {
			at, err := time.Parse(time.RFC3339Nano, tn.ExactTS)
			if err != nil || at.UnixMilli() != 1791931000702 {
				t.Fatalf("cost-only ExactTS = %q", tn.ExactTS)
			}
			return
		}
	}
	t.Fatalf("no cost-only turn: %+v", turns)
}

// The fold matches only a fork's copies against what it recorded of a conversation the slot left.
func TestV2ReadingMarksAForksCopies(t *testing.T) {
	d, m := v2Slot(t, "")
	d.messages["ses_a"] = []string{
		`{"id":"msg_1","type":"user","text":"go","time":{"created":1791930000001}}`,
		`{"id":"msg_2","type":"assistant","time":{"created":1791930000002,"completed":1791930000003},"content":[{"type":"text","text":"copied"}]}`,
		`{"id":"msg_3","type":"user","text":"more","time":{"created":1791931000001}}`,
		`{"id":"msg_4","type":"assistant","time":{"created":1791931000002,"completed":1791931000003},"content":[{"type":"text","text":"own"}]}`,
	}
	turns, _ := readUsageV2(v2TargetFor(m), m)
	var got []bool
	for _, tn := range turns {
		if tn.Role == "assistant" {
			got = append(got, tn.Copied)
		}
	}
	if !slices.Equal(got, []bool{true, false}) {
		t.Fatalf("copied = %v", got)
	}
}
