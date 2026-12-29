package notice

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

func TestOutboxPersistsListsAndAcknowledges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := New("question", "s1", "claude", "Project")
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	// docs/log/37 contract 4: Put fans the event out into the chat-bridge queue too.
	bq, _ := os.ReadDir(filepath.Join(home, ".local", "state", "agent-fleet", "bridge-queue"))
	if len(bq) != 1 {
		t.Fatalf("bridge queue entries=%d, want 1", len(bq))
	}
	got := List()
	if len(got) != 1 || got[0].ID != e.ID || got[0].SessionName != "s1" {
		t.Fatalf("events=%+v", got)
	}
	Ack([]string{e.ID, "../unsafe"})
	if got := List(); len(got) != 0 {
		t.Fatalf("events after ack=%+v", got)
	}
}

// Full-text bridge (docs/log/37): the answer-ready event's body payload rides into the
// bridge queue entry so a full-text-mode provider can render it.
func TestPutCarriesBodyIntoBridgeQueue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := New("answer-ready", "s1", "claude", "Project")
	e.Payload["body"] = "final turn prose"
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".local", "state", "agent-fleet", "bridge-queue")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("bridge queue entries=%d, want 1", len(entries))
	}
	b, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var q struct {
		Kind string `json:"kind"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatal(err)
	}
	if q.Kind != "answer-ready" || q.Body != "final turn prose" {
		t.Fatalf("queued entry=%+v, want body carried", q)
	}
}

func TestPutQueuesPermissionNotification(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := New("permission-request", "s1", "claude", "Project")
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".local", "state", "agent-fleet", "bridge-queue")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("bridge queue entries=%d, err=%v", len(entries), err)
	}
	b, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var q struct {
		Kind        string `json:"kind"`
		SessionName string `json:"sessionName"`
	}
	if err := json.Unmarshal(b, &q); err != nil || q.Kind != e.Kind || q.SessionName != e.SessionName {
		t.Fatalf("queued permission notification=%s err=%v", b, err)
	}
}

// Two processes racing on one key (claude runs hooks in parallel) must deliver once:
// a stat-then-write marker lets both through.
func TestPutOnceConcurrentSameKeyDeliversOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_ = PutOnce("race:k", New("terminal-notification", "s1", "claude", "P"))
		}()
	}
	close(start)
	wg.Wait()
	if got := List(); len(got) != 1 {
		t.Fatalf("%d events for one key, want 1", len(got))
	}
}

// A Put that fails must not leave the key claimed, or the event is lost for good.
func TestPutOnceFailedPutReleasesKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	outbox := dir()
	if err := os.MkdirAll(filepath.Dir(outbox), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outbox, nil, 0o600); err != nil { // a file where the dir goes
		t.Fatal(err)
	}
	if err := PutOnce("retry:k", New("question", "s1", "claude", "P")); err == nil {
		t.Fatal("PutOnce succeeded with the outbox blocked")
	}
	if err := os.Remove(outbox); err != nil {
		t.Fatal(err)
	}
	if err := PutOnce("retry:k", New("question", "s1", "claude", "P")); err != nil {
		t.Fatal(err)
	}
	if got := List(); len(got) != 1 {
		t.Fatalf("%d events after the retry, want 1", len(got))
	}
}

// A process killed inside PutOnce (SIGKILL, OOM, a Workspace stop) after it got past
// the marker check but before the event reached the outbox must not suppress the
// event: the next call for the key has to deliver it.
func TestPutOnceKilledMidwayDoesNotSuppressKey(t *testing.T) {
	if os.Getenv("NOTICE_PUTONCE_HELPER") == "1" {
		beforePutOnce = func() {
			os.Stdout.WriteString("inside\n")
			time.Sleep(time.Minute)
		}
		_ = PutOnce("killed:k", New("answer-ready", "s1", "claude", "P"))
		return
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	cmd := exec.Command(os.Args[0], "-test.run=^TestPutOnceKilledMidwayDoesNotSuppressKey$")
	cmd.Env = append(os.Environ(), "NOTICE_PUTONCE_HELPER=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "inside\n" {
		_ = cmd.Process.Kill()
		t.Fatalf("helper never reached the Put: %q %v", line, err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	done := make(chan error, 1)
	go func() { done <- PutOnce("killed:k", New("answer-ready", "s1", "claude", "P")) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("PutOnce blocked on the dead process's lock")
	}
	if got := List(); len(got) != 1 {
		t.Fatalf("%d events after the killed attempt, want 1", len(got))
	}
}

// An oversized payload is shrunk in the outbox copy: short identifiers survive, long strings
// are cut on a rune boundary, a long question list keeps each question's text (Web Push reads
// it), and the entry is marked even when the caller set the mark itself. The chat bridge still
// gets the event as given.
func TestPutBoundsTheOutboxPayload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := New("question", "s1", "claude", "Project")
	e.Payload["conversation_id"] = "c1"
	e.Payload["count"] = 3
	e.Payload[payloadTruncatedKey] = false
	e.Payload["body"] = strings.Repeat("あ", maxPayloadValue) // 3 bytes per rune
	preview := strings.Repeat("p", maxPayloadBytes)
	e.Payload["questions"] = json.RawMessage(`[{"question":"Which way?","header":"Way","options":[{"label":"A","preview":"` + preview + `"}]}]`)
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".local", "state", "agent-fleet", "notification-outbox", e.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > maxPayloadBytes+1024 {
		t.Fatalf("outbox entry is %d bytes, want about %d at most", len(b), maxPayloadBytes)
	}
	got := List()
	if len(got) != 1 {
		t.Fatalf("events=%d, want 1", len(got))
	}
	p := got[0].Payload
	body, _ := p["body"].(string)
	if p[payloadTruncatedKey] != true || p["conversation_id"] != "c1" || p["count"] != json.Number("3") ||
		len(body) > maxPayloadValue || !utf8.ValidString(body) || body == "" {
		t.Fatalf("bounded payload: truncated=%v conversation_id=%v count=%v body=%d bytes valid=%v",
			p[payloadTruncatedKey], p["conversation_id"], p["count"], len(body), utf8.ValidString(body))
	}
	qb, _ := json.Marshal(p["questions"])
	if string(qb) != `[{"header":"Way","question":"Which way?"}]` {
		t.Fatalf("questions = %s, want the question text and header only", qb)
	}
	bq, _ := os.ReadDir(filepath.Join(home, ".local", "state", "agent-fleet", "bridge-queue"))
	if len(bq) != 1 {
		t.Fatalf("bridge queue entries=%d, want 1", len(bq))
	}
	bb, _ := os.ReadFile(filepath.Join(home, ".local", "state", "agent-fleet", "bridge-queue", bq[0].Name()))
	if !strings.Contains(string(bb), preview) {
		t.Fatalf("bridge queue entry lost the full questions")
	}
}

// A payload within the bound is stored unchanged, without the mark.
func TestPutKeepsAPayloadWithinTheBound(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	e := New("answer-ready", "s1", "claude", "Project")
	e.Payload["body"] = strings.Repeat("x", maxPayloadBytes-64)
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	got := List()
	if len(got) != 1 || got[0].Payload["body"] != e.Payload["body"] || got[0].Payload[payloadTruncatedKey] != nil {
		t.Fatalf("payload within the bound was changed")
	}
}

// What List does with each shape an outbox file's payload can have. An object an older Agent
// wrote past the bound is listed shrunk, and so can be acked, instead of staying queued ahead of
// the entries after it. A missing or null payload lists as before. A payload that is not an
// object, at any size, is skipped as before (it never decoded into the map), so it is never
// acked and removed.
func TestListBoundsEachStoredPayloadShape(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d := filepath.Join(home, ".local", "state", "agent-fleet", "notification-outbox")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	long := strings.Repeat("q", 2*maxPayloadBytes)
	files := map[string]string{
		"big":         `{"questions":[{"question":"Q?","options":"` + long + `"}],"key":"k"}`,
		"bare":        ``,
		"null":        `null`,
		"small":       `{"a":1}`,
		"string":      `"` + long + `"`,
		"array":       `[1,2]`,
		"smallstring": `"x"`,
	}
	for id, payload := range files {
		body := `{"id":"` + id + `","kind":"question","sessionName":"s","createdAt":"` + now + `"`
		if payload != "" {
			body += `,"payload":` + payload
		}
		if err := os.WriteFile(filepath.Join(d, id+".json"), []byte(body+"}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(d, "broken.json"), []byte(`{"id":"broken","payload":{`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]Event{}
	for _, e := range List() {
		got[e.ID] = e
	}
	ids := make([]string, 0, len(got))
	for id := range got {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if strings.Join(ids, ",") != "bare,big,null,small" {
		t.Fatalf("listed %v, want bare,big,null,small", ids)
	}
	if b, _ := json.Marshal(got["big"].Payload); string(b) != `{"key":"k","payloadTruncated":true,"questions":[{"question":"Q?"}]}` {
		t.Fatalf("oversized stored payload listed as %s", b)
	}
	if got["bare"].Payload != nil || got["null"].Payload != nil || got["small"].Payload["a"] != json.Number("1") {
		t.Fatalf("bare=%v null=%v small=%v", got["bare"].Payload, got["null"].Payload, got["small"].Payload)
	}
}

// The bound holds on the file Put writes, not on an earlier encoding: invalid UTF-8 inside a
// json.RawMessage value grows threefold when repaired, and is repaired before the payload is
// measured and shrunk.
func TestPutBoundsThePayloadOnDisk(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := New("answer-ready", "s1", "claude", "Project")
	e.Payload["body"] = strings.Repeat("x", maxPayloadBytes)
	for i := 0; i < 8; i++ {
		e.Payload[fmt.Sprintf("raw%d", i)] = json.RawMessage(`"` + strings.Repeat("\xff", 6000) + `"`)
	}
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".local", "state", "agent-fleet", "notification-outbox", e.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Payload) > maxPayloadBytes || !utf8.Valid(f.Payload) {
		t.Fatalf("payload on disk is %d bytes (bound %d), valid UTF-8 %v", len(f.Payload), maxPayloadBytes, utf8.Valid(f.Payload))
	}
	if got := List(); len(got) != 1 || got[0].Payload[payloadTruncatedKey] != true {
		t.Fatalf("listed %d events", len(got))
	}
}

// The Agent's copy of the shrink rule (control-plane/notification.go has the same): a mistyped
// header costs only the header, and fitString keeps the longest head that fits.
func TestShrinkRuleMatchesTheControlPlane(t *testing.T) {
	got := questionHeads([]byte(`[{"question":"Which way?","header":7,"options":[]},{"question":3,"header":"H"},{},{},5]`), maxPayloadValue)
	if string(got) != `[{"question":"Which way?"},{"question":"","header":"H"},{"question":""},{"question":""}]` {
		t.Fatalf("questionHeads = %s", got)
	}
	head := strings.Repeat("😀", 160)
	if b := fitString(head+strings.Repeat("<", 1216), 1856); len(b) > 1856 || len(b) < 1850 || !strings.HasPrefix(string(b), `"`+head) {
		t.Fatalf("fitString kept %d bytes", len(b))
	}
}

// List keeps each number as written, so encoding the payload again (handleNotifications) does
// not grow one within maxPayloadBytes: a float64 would write 1e20 in 21 bytes.
func TestListKeepsNumberLiterals(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	e := New("question", "s1", "claude", "Project")
	raw := "[" + strings.Repeat("1e20,", 20000) + "12345678901234567890,1.50]"
	e.Payload["values"] = json.RawMessage(raw)
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	got := List()
	if len(got) != 1 {
		t.Fatalf("listed %d events", len(got))
	}
	b, err := json.Marshal(got[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"values":` + raw + `}`; string(b) != want {
		t.Fatalf("payload encodes again in %d bytes, want the %d written", len(b), len(want))
	}
}

// A file an older Agent wrote with invalid UTF-8 is repaired before it is measured: each bad byte
// becomes three, which would take a payload within maxPayloadBytes past it.
func TestListBoundsARepairedPayload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	d := filepath.Join(home, ".local", "state", "agent-fleet", "notification-outbox")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"id":"old","kind":"question","createdAt":"` + time.Now().UTC().Format(time.RFC3339) +
		`","payload":{"body":"` + strings.Repeat("\xff", maxPayloadBytes/2) + `"}}`
	if err := os.WriteFile(filepath.Join(d, "old.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := List()
	if len(got) != 1 {
		t.Fatalf("listed %d events", len(got))
	}
	if b, _ := json.Marshal(got[0].Payload); len(b) > maxPayloadBytes || got[0].Payload[payloadTruncatedKey] != true {
		t.Fatalf("payload encodes in %d bytes, bound %d", len(b), maxPayloadBytes)
	}
}

// queued is what is in the bridge queue, oldest first.
func queued(t *testing.T) (msgs []bridge.Message) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(paths.AgentStateDir(), "bridge-queue", "*.json"))
	sort.Strings(files)
	for _, f := range files {
		var m bridge.Message
		b, _ := os.ReadFile(f)
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func kindsOf(msgs []bridge.Message) string {
	var kinds []string
	for _, m := range msgs {
		kinds = append(kinds, m.Kind)
	}
	return strings.Join(kinds, ",")
}

// block puts a file where dir goes, and returns what takes it away again.
func block(t *testing.T, dir string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() { _ = os.Remove(dir) }
}

func blockQueue(t *testing.T) func() {
	t.Helper()
	return block(t, filepath.Join(paths.AgentStateDir(), "bridge-queue"))
}

func heldFiles() []string {
	files, _ := filepath.Glob(filepath.Join(dir(), "*"+heldExt))
	return files
}

// An event whose bridge queue entry could not be written is queued once the queue can be written
// again, whole, although the Control Plane acked the event in between.
func TestAnEventTheBridgeMissedIsQueuedLater(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	unblock := blockQueue(t)
	first := New("answer-ready", "s1", "claude", "P")
	first.Payload["body"] = "the answer"
	second := New("plan-approval", "s1", "claude", "P")
	second.PlanToken = "tok"
	third := New("question", "s1", "claude", "P")
	third.Payload["questions"] = json.RawMessage(`[{"question":"Which?"}]`)
	silent := New("answer-ready", "s1", "claude", "P")
	silent.NoBridge = true
	unbridged := New("spend-budget", "s1", "claude", "P")
	for _, e := range []Event{first, second, third, silent, unbridged} {
		if err := Put(e); err != nil {
			t.Fatal(err)
		}
	}
	RequeueHeld() // still blocked
	if got := List(); len(got) != 5 {
		t.Fatalf("center = %d events, want 5", len(got))
	}
	if got := heldFiles(); len(got) != 3 {
		t.Fatalf("held = %v, want the three events for the bridge", got)
	}
	// The copy is a link: a full disk has no room for a second file.
	a, _ := os.Stat(filepath.Join(dir(), first.ID+".json"))
	linked := false
	for _, f := range heldFiles() {
		b, _ := os.Stat(f)
		linked = linked || os.SameFile(a, b)
	}
	if !linked {
		t.Error("the held event is not the outbox file")
	}
	Ack([]string{first.ID, second.ID, third.ID, silent.ID, unbridged.ID})
	unblock()
	RequeueHeld()
	RequeueHeld()
	got := queued(t)
	if kindsOf(got) != "answer-ready,plan-approval,question" {
		t.Fatalf("bridge = %+v, want each event once, in order", got)
	}
	if got[0].ID != first.ID || got[0].Body != "the answer" || got[0].SessionName != "s1" || got[0].DisplayName != "P" ||
		got[1].PlanToken != "tok" || string(got[2].Questions) != `[{"question":"Which?"}]` {
		t.Errorf("bridge = %+v, want what Put was given", got)
	}
	if len(heldFiles()) != 0 || len(List()) != 0 {
		t.Errorf("left in the outbox: %v %v", heldFiles(), List())
	}
}

// Without the link (a file system that has none, or an event acked at once) the event is held in a
// file of its own.
func TestHoldWithoutTheOutboxFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := bridge.Message{ID: "x", Kind: "answer-ready", Body: "text"}
	if err := hold(m, filepath.Join(dir(), "gone.json"), false); err != nil {
		t.Fatal(err)
	}
	RequeueHeld()
	if got := queued(t); len(got) != 1 || got[0].ID != "x" || got[0].Body != "text" {
		t.Errorf("bridge = %+v", got)
	}
}

// The outbox shortens a large payload; the chat still gets it whole.
func TestALargeEventIsHeldWhole(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	unblock := blockQueue(t)
	answer := New("answer-ready", "s1", "claude", "P")
	body := strings.Repeat("x", maxPayloadBytes)
	answer.Payload["body"] = body
	ask := New("question", "s1", "claude", "P")
	questions := `[{"question":"Which?","options":[{"label":"A","preview":"` + body + `"}]}]`
	ask.Payload["questions"] = json.RawMessage(questions)
	for _, e := range []Event{answer, ask} {
		if err := Put(e); err != nil {
			t.Fatal(err)
		}
	}
	unblock()
	RequeueHeld()
	if got := queued(t); len(got) != 2 || got[0].Body != body || string(got[1].Questions) != questions {
		t.Errorf("%d events in the queue, want both whole", len(got))
	}
}

func TestHeldEventsAreBounded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defer blockQueue(t)()
	if err := os.MkdirAll(dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range maxHeld + 3 {
		path := filepath.Join(dir(), fmt.Sprintf("%d%s", i, heldExt))
		if err := os.WriteFile(path, []byte(`{"bridge":{"kind":"exit"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now.Add(time.Duration(i-maxHeld)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	RequeueHeld()
	if _, err := os.Stat(filepath.Join(dir(), "2"+heldExt)); len(heldFiles()) != maxHeld || !os.IsNotExist(err) {
		t.Errorf("held = %d, want the newest %d", len(heldFiles()), maxHeld)
	}
}

// The disk has room for the shortened outbox file and not for the whole message, which a limit on the
// size of a file stands in for: the notification center must get the event, and chat what is left.
func TestALargeEventWithoutRoomForIt(t *testing.T) {
	large := func(kind string) Event {
		e := New(kind, "s1", "claude", "P")
		e.ID = kind
		text := strings.Repeat("x", 1<<20)
		if kind == "question" {
			e.Payload["questions"] = json.RawMessage(`[{"question":"Which?","options":[{"label":"A","preview":"` + text + `"}]}]`)
		} else {
			e.Payload["body"] = text
		}
		return e
	}
	if os.Getenv("NOTICE_FULL_DISK_HELPER") == "1" {
		signal.Ignore(syscall.SIGXFSZ) // the write then fails with EFBIG
		limit := syscall.Rlimit{Cur: 200 << 10, Max: 200 << 10}
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"answer-ready", "question"} {
			if err := Put(large(kind)); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	t.Setenv("HOME", t.TempDir())
	cmd := exec.Command(os.Args[0], "-test.run=^TestALargeEventWithoutRoomForIt$")
	cmd.Env = append(os.Environ(), "NOTICE_FULL_DISK_HELPER=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Put failed: %v\n%s", err, out)
	}
	if got := List(); len(got) != 2 {
		t.Errorf("center = %d events, want both", len(got))
	}
	if got := queued(t); len(got) != 0 {
		t.Fatalf("the queue took %d events: the limit did not work", len(got))
	}
	RequeueHeld()
	got := queued(t)
	if kindsOf(got) != "answer-ready,question" {
		t.Fatalf("bridge = %q, want both events", kindsOf(got))
	}
	if got[0].Body == "" || got[1].Questions != nil {
		t.Errorf("bridge: body of %d bytes, questions %.60s; want a shortened body and no buttons", len(got[0].Body), got[1].Questions)
	}
}

// While the marker cannot be written every poll tells the question again; the sender can tell the
// copies by their ID.
func TestPutOnceWithoutAMarkerRepeatsOneID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(markerPath("q")+"/x", 0o700); err != nil { // a directory in its place
		t.Fatal(err)
	}
	for range 2 {
		if err := PutOnce("q", New("question", "s1", "codex", "P")); err == nil {
			t.Fatal("PutOnce = nil without its marker")
		}
	}
	got := queued(t)
	if len(got) != 2 || got[0].ID == "" || got[0].ID != got[1].ID {
		t.Errorf("bridge = %+v, want two copies with one ID", got)
	}
}

// One local write that fails must neither lose the question on the chat bridge nor have the turn's
// end told in other words beside it.
func TestPutTurnEndWithOneFailedWrite(t *testing.T) {
	q := func() Event { return New("question", "s1", "codex", "P") }
	ended := func() Event { return New("answer-ready", "s1", "codex", "P") }

	t.Run("the bridge missed the question", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		unblock := blockQueue(t)
		if err := PutOnce("q", q()); err != nil {
			t.Fatal(err)
		}
		unblock()
		RequeueHeld()
		if err := PutTurnEnd("end", "q", q(), ended()); err != nil {
			t.Fatal(err)
		}
		if got := queued(t); kindsOf(got) != "question,answer-ready" || got[0].OnQuestion || !got[1].OnQuestion {
			t.Errorf("bridge = %+v, want the question and then the turn's end", got)
		}
		if got := List(); len(got) != 1 {
			t.Errorf("center = %+v, want the question once", got)
		}
	})
	t.Run("the bridge missed the end that told the question", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		unblock := blockQueue(t)
		if err := PutTurnEnd("end", "q", q(), ended()); err != nil {
			t.Fatal(err)
		}
		unblock()
		RequeueHeld()
		for range 2 { // the notification poll
			if err := PutOnce("q", q()); err != nil {
				t.Fatal(err)
			}
		}
		// OnQuestion is what a connection with questions off hears of the turn's end by.
		if got := queued(t); kindsOf(got) != "question" || !got[0].OnQuestion || got[0].QuestionID != "q" {
			t.Errorf("bridge = %+v, want the question once, as the turn's end", got)
		}
		if got := List(); len(got) != 1 {
			t.Errorf("center = %+v, want the question once", got)
		}
	})
	t.Run("the bridge missed the end of a question told before", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := PutOnce("q", q()); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(paths.AgentStateDir(), "bridge-queue")); err != nil { // sent
			t.Fatal(err)
		}
		unblock := blockQueue(t)
		end := ended()
		end.Payload["body"] = "the turn's text"
		if err := PutTurnEnd("end", "q", q(), end); err != nil {
			t.Fatal(err)
		}
		unblock()
		RequeueHeld()
		if got := queued(t); kindsOf(got) != "answer-ready" || !got[0].OnQuestion || got[0].Body != "the turn's text" {
			t.Errorf("bridge = %+v, want the turn's end", got)
		}
		if got := List(); len(got) != 1 || got[0].Kind != "question" {
			t.Errorf("center = %+v, want the question alone", got)
		}
	})
	t.Run("the end of a question told before cannot be stored", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root writes everywhere")
		}
		t.Setenv("HOME", t.TempDir())
		if err := PutOnce("q", q()); err != nil {
			t.Fatal(err)
		}
		queue := filepath.Join(paths.AgentStateDir(), "bridge-queue")
		for _, d := range []string{queue, dir()} { // a full disk fails both
			if err := os.Chmod(d, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
		}
		if err := PutTurnEnd("end", "q", q(), ended()); err != nil {
			t.Errorf("PutTurnEnd = %v after the question was told", err)
		}
		_, _ = os.Chmod(queue, 0o700), os.Chmod(dir(), 0o700)
		if err := PutTurnEnd("end", "q", q(), ended()); err != nil {
			t.Fatal(err)
		}
		if got := queued(t); kindsOf(got) != "question,answer-ready" {
			t.Errorf("bridge = %+v, want the turn's end by the next call", got)
		}
	})
	t.Run("a marker was not written", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := os.MkdirAll(markerPath("q")+"/x", 0o700); err != nil { // a directory in its place
			t.Fatal(err)
		}
		if err := PutTurnEnd("end", "q", q(), ended()); err != nil {
			t.Fatalf("PutTurnEnd = %v after the question was told", err)
		}
		if got := List(); len(got) != 1 || got[0].Kind != "question" {
			t.Errorf("center = %+v, want the question alone", got)
		}
	})
	t.Run("the outbox was not written", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		defer block(t, dir())()
		if err := PutTurnEnd("end", "q", q(), ended()); err == nil {
			t.Error("PutTurnEnd = nil with nothing told")
		}
	})
}
