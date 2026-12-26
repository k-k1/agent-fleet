package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeCaller makes the relay see its caller as pid, whose environment under a fake /proc is env.
// It records the addresses it was asked about.
func fakeCaller(t *testing.T, pid int, env string) *[2]*net.TCPAddr {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen [2]*net.TCPAddr
	oldPID, oldRoot := CallerPID, procRoot
	CallerPID = func(local, remote *net.TCPAddr) (CallerProc, bool) {
		seen[0], seen[1] = local, remote
		return CallerProc{PID: pid, Start: 7}, true
	}
	procRoot = root
	cleanupAfterRelays(t, func() { CallerPID, procRoot = oldPID, oldRoot })
	return &seen
}

func TestElicitRelayAttributesTheHeldCallToTheCallersSession(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	seen := fakeCaller(t, 4242, "PATH=/bin\x00AF_SESSION_NAME=fix-mail\x00HOME=/h\x00")
	ch := e.startCall(elicitCallBody, sseHeaders)

	p := waitPending(t, 1)[0]
	if p.Session != "fix-mail" {
		t.Fatalf("session %q, want fix-mail", p.Session)
	}
	// The lookup is asked about this very connection: the relay's end and the CLI's.
	_, port, _ := net.SplitHostPort(e.base[len("http://"):])
	if seen[0] == nil || seen[1] == nil || strconv.Itoa(seen[0].Port) != port || !seen[1].IP.IsLoopback() || seen[1].Port == seen[0].Port {
		t.Fatalf("asked about local %v remote %v (relay port %s)", seen[0], seen[1], port)
	}
	got, err := AnswerElicitation(p.ID, allowOnce)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != p.ID || got.Session != "fix-mail" || got.Tool != "send_mail" || got.ServerID != relayTestID {
		t.Fatalf("answered %+v", got)
	}
	waitCall(t, ch)
}

func TestCallerSessionNamesOnlyAWellFormedSession(t *testing.T) {
	for _, tc := range []struct {
		name, env, want string
	}{
		{"named", "AF_SESSION_NAME=abc-1\x00", "abc-1"},
		{"none", "PATH=/bin\x00", ""},
		{"empty", "AF_SESSION_NAME=\x00", ""},
		{"not a slug", "AF_SESSION_NAME=../x\x00", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetElicitations(t)
			up := newUpstream(t, jsonAnswer(askThenComplete))
			e := newRelayEnv(t, up)
			flagElicitation(t, ElicitationRelay)
			fakeCaller(t, 77, tc.env)
			ch := e.startCall(elicitCallBody, sseHeaders)
			p := waitPending(t, 1)[0]
			if p.Session != tc.want {
				t.Fatalf("session %q, want %q", p.Session, tc.want)
			}
			if _, err := AnswerElicitation(p.ID, ElicitAnswer{Decline: true}); err != nil {
				t.Fatal(err)
			}
			waitCall(t, ch)
		})
	}
}

func TestElicitRelayLeavesACallUnattributedWithoutALookup(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	old := CallerPID
	CallerPID = func(*net.TCPAddr, *net.TCPAddr) (CallerProc, bool) { return CallerProc{}, false }
	cleanupAfterRelays(t, func() { CallerPID = old })
	ch := e.startCall(elicitCallBody, sseHeaders)
	p := waitPending(t, 1)[0]
	if p.Session != "" {
		t.Fatalf("session %q, want none", p.Session)
	}
	if _, err := AnswerElicitation(p.ID, ElicitAnswer{Decline: true}); err != nil {
		t.Fatal(err)
	}
	waitCall(t, ch)
}

func TestElicitRelayAttributesOpenCodeMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, env, meta, want string
		lookups               int
	}{
		{"shared daemon", "", `"ses_first"`, "open-first", 1},
		{"another session", "", `"ses_second"`, "open-second", 1},
		{"unmapped", "", `"ses_unknown"`, "", 1},
		{"non-string", "", `123`, "", 0},
		{"missing", "", "", "", 0},
		{"process label wins", "AF_SESSION_NAME=direct\x00", `"ses_first"`, "direct", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetElicitations(t)
			notices := captureNotices(t)
			up := newUpstream(t, jsonAnswer(askThenComplete))
			e := newRelayEnv(t, up)
			flagElicitation(t, ElicitationRelay)
			fakeCaller(t, 77, tc.env)
			old := SharedOpenCodeCaller
			cleanupAfterRelays(t, func() { SharedOpenCodeCaller = old })
			var ids []string
			SharedOpenCodeCaller = func(_ context.Context, pid int, id string) string {
				if pid != 77 {
					t.Errorf("lookup PID %d, want 77", pid)
				}
				ids = append(ids, id)
				return map[string]string{"ses_first": "open-first", "ses_second": "open-second"}[id]
			}
			body := elicitCallBody
			if tc.meta != "" {
				body = strings.Replace(body, `"progressToken":3`, `"progressToken":3,"`+OpenCodeSessionIDMetaKey+`":`+tc.meta, 1)
			}
			ch := e.startCall(body, sseHeaders)
			p := waitPending(t, 1)[0]
			got := waitNotices(t, notices, 1)[0]
			if p.Session != tc.want || got.ID != p.ID || got.Session != tc.want {
				t.Errorf("pending session %q, notice %+v, want session %q", p.Session, got, tc.want)
			}
			answer, err := AnswerElicitation(p.ID, allowOnce)
			if err != nil || answer.Session != tc.want {
				t.Errorf("answer session %q, err %v, want %q", answer.Session, err, tc.want)
			}
			waitCall(t, ch)
			if len(ids) != tc.lookups || (tc.lookups == 1 && strconv.Quote(ids[0]) != tc.meta) {
				t.Errorf("looked up %q, want %d lookups of %s", ids, tc.lookups, tc.meta)
			}
		})
	}
}

func TestElicitRelayPassesLegacyThreadMetadata(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"send_mail","_meta":{"threadId":"thread-test","progressToken":1}}}`
	call := waitCall(t, e.startCall(body, sseHeaders))
	if !strings.Contains(call.body, `"resultType":"input_required"`) || len(PendingElicitations()) != 0 {
		t.Fatalf("legacy call got %s, pending %+v", call.body, PendingElicitations())
	}
	if up.count() != 1 || up.at(0).Body != body {
		t.Fatal("legacy call changed on its way upstream")
	}
}

// A form whose largest answer could not be sent back is refused before anyone is asked: the person
// could only decline it. One just under the bound is put to them.
func TestElicitFormWhoseAnswerCannotBeSentIsRefused(t *testing.T) {
	form := func(value string) json.RawMessage {
		return json.RawMessage(`{"inputRequests":{"k":{"method":"elicitation/create","params":{"mode":"form","message":"m",` +
			`"requestedSchema":{"type":"object","required":["c"],"properties":{"c":{"type":"string","enum":["NO",` + strconv.Quote(value) + `]}}}}}},"requestState":"s"}`)
	}
	big := strings.Repeat("x", ElicitAnswerMaxBytes)
	if _, err := parseInputRequired(form(big)); err == nil || !strings.Contains(err.Error(), "too large to send back") {
		t.Fatalf("a %d-byte required choice was accepted: %v", len(big), err)
	}
	// Escaping counts: Go encodes "<" as six bytes.
	if _, err := parseInputRequired(form(strings.Repeat("<", ElicitAnswerMaxBytes/5))); err == nil {
		t.Fatal("a choice that grows past the bound when encoded was accepted")
	}
	// Two choices whose raw and encoded lengths rank the other way round: the encoding decides.
	twoWays := json.RawMessage(`{"inputRequests":{"k":{"method":"elicitation/create","params":{"mode":"form","message":"m",` +
		`"requestedSchema":{"type":"object","required":["c"],"properties":{"c":{"type":"string","enum":[` +
		string(mustJSON(strings.Repeat("a", 12001))) + `,` + string(mustJSON(strings.Repeat("\x00", 12000))) + `]}}}}}},"requestState":"s"}`)
	if _, err := parseInputRequired(twoWays); err == nil {
		t.Fatal("a choice whose encoding is longest but whose raw value is not was missed")
	}
	ir, err := parseInputRequired(form(strings.Repeat("x", ElicitAnswerMaxBytes-64)))
	if err != nil {
		t.Fatal(err)
	}
	if n := largestAnswer(ir.inputs); n > ElicitAnswerMaxBytes {
		t.Fatalf("largest answer %d", n)
	}
}

// What held calls keep is bounded one by one and together; a call past either bound is answered
// with an error rather than held, and the room comes back when a call leaves the list.
func TestElicitHeldCallsAreBoundedInBytes(t *testing.T) {
	resetElicitations(t)
	oldOne, oldAll := elicitMaxHeldOne, elicitMaxHeld
	elicitMaxHeldOne, elicitMaxHeld = 400, 650
	t.Cleanup(func() { elicitMaxHeldOne, elicitMaxHeld = oldOne, oldAll })
	ir := inputRequired{inputs: []ElicitInput{{Key: "a"}}}
	call := func(n int) elicitCall {
		return elicitCall{tool: "t", params: map[string]json.RawMessage{"arguments": json.RawMessage(`"` + strings.Repeat("a", n) + `"`)}}
	}
	if _, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", call(450), ir); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("a call over the one-call bound was held: %v", err)
	}
	p1, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", call(250), ir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", call(250), ir); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("a call past the total bound was held: %v", err)
	}
	got, err := AnswerElicitation(p1.ID, ElicitAnswer{Choices: map[string]map[string]string{"a": {}}})
	if err != nil {
		t.Fatal(err)
	}
	// The answer names the call for the audit and copies nothing of its content.
	if got.ID != p1.ID || got.Tool != "t" || got.Arguments != nil || got.Inputs != nil {
		t.Fatalf("answered %+v", got)
	}
	p2, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", call(250), ir)
	if err != nil {
		t.Fatalf("the room of an answered call did not come back: %v", err)
	}
	elicitations.remove(p2.ID)
	elicitations.mu.Lock()
	left := elicitations.bytes
	elicitations.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d bytes still counted with nothing held", left)
	}
}

// A form of many short choices costs its items, not only its few bytes of text.
func TestElicitManyShortChoicesCountAgainstTheBound(t *testing.T) {
	resetElicitations(t)
	var opts []ElicitOption
	for i := 0; i < 20000; i++ {
		opts = append(opts, ElicitOption{Value: strconv.Itoa(i), Label: "x"})
	}
	ir := inputRequired{inputs: []ElicitInput{{Key: "a", Fields: []ElicitField{{Name: "c", Options: opts}}}}}
	if _, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", elicitCall{params: map[string]json.RawMessage{}}, ir); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("20000 short choices were held: %v", err)
	}
}

// Sizing a form never encodes a choice that is too large on its own: refusing it must not cost
// the Agent several times its size first.
func TestLargestAnswerDoesNotEncodeAnOversizedChoice(t *testing.T) {
	huge := strings.Repeat("<", 4<<20) // six bytes each when encoded
	inputs := []ElicitInput{{Key: "k", Fields: []ElicitField{{Name: "c", Options: []ElicitOption{{Value: "NO"}, {Value: huge}}}}}}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	n := largestAnswer(inputs)
	runtime.ReadMemStats(&after)
	if n <= ElicitAnswerMaxBytes {
		t.Fatalf("largest answer %d", n)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
		t.Fatalf("sizing allocated %d bytes for a %d-byte choice", got, len(huge))
	}
}

// The size is an upper bound of the real encoding of every answer it covers.
func TestLargestAnswerBoundsTheEncodedAnswer(t *testing.T) {
	inputs := []ElicitInput{
		{Key: "a<", Fields: []ElicitField{{Name: "x", Options: []ElicitOption{{Value: "long-ascii-value"}, {Value: "\x00\x01"}}}, {Name: "y&", Options: []ElicitOption{{Value: ""}}}}},
		{Key: "b", Fields: []ElicitField{{Name: "z", Options: []ElicitOption{{Value: "é "}}}}},
		{Key: "c"},
	}
	for _, x := range []string{"long-ascii-value", "\x00\x01"} {
		answer := map[string]map[string]string{"a<": {"x": x, "y&": ""}, "b": {"z": "é "}, "c": {}}
		if real, bound := len(mustJSON(answer)), largestAnswer(inputs); real > bound {
			t.Fatalf("answer %q encodes to %d, bound %d", x, real, bound)
		}
	}
}

// jsonStringLen counts what encoding/json writes, byte for byte.
func TestJSONStringLenMatchesTheEncoder(t *testing.T) {
	var all []byte
	for b := 0; b < 256; b++ {
		all = append(all, byte(b))
	}
	for _, s := range []string{"", "plain", `"\`, "\b\f\n\r\t\x00\x1f", "<>&", "é漢字😀", "  ", "\xff\xfe", "a\xc3", string(all)} {
		if got, want := jsonStringLen(s), len(mustJSON(s)); got != want {
			t.Errorf("%q: %d, encoder %d", s, got, want)
		}
	}
}

// The bound is exact: an answer of exactly ElicitAnswerMaxBytes is put to the person, one byte
// more is refused.
func TestElicitAnswerBoundIsExact(t *testing.T) {
	form := func(n int) []ElicitInput {
		return []ElicitInput{{Key: "k", Fields: []ElicitField{{Name: "c", Options: []ElicitOption{{Value: "NO"}, {Value: strings.Repeat("x", n)}}}}}}
	}
	// {"k":{"c":"…"}} is the value plus 14 bytes.
	at := ElicitAnswerMaxBytes - 14
	if real := len(mustJSON(map[string]map[string]string{"k": {"c": strings.Repeat("x", at)}})); real != ElicitAnswerMaxBytes {
		t.Fatalf("setup: %d", real)
	}
	if n := largestAnswer(form(at)); n != ElicitAnswerMaxBytes {
		t.Fatalf("an answer of exactly the bound counted %d", n)
	}
	if n := largestAnswer(form(at + 1)); n <= ElicitAnswerMaxBytes {
		t.Fatalf("one byte over counted %d", n)
	}
	two := []ElicitInput{
		{Key: "a", Fields: []ElicitField{{Name: "x", Options: []ElicitOption{{Value: "1"}}}, {Name: "y", Options: []ElicitOption{{Value: "22"}}}}},
		{Key: "b"},
	}
	if got, want := largestAnswer(two), len(mustJSON(map[string]map[string]string{"a": {"x": "1", "y": "22"}, "b": {}})); got != want {
		t.Fatalf("two inputs counted %d, encoded %d", got, want)
	}
}

// A key already past the bound stops the count before any choice is looked at: the count is the
// outer braces, the key (told too long by its length alone) and its punctuation, nothing more.
func TestLargestAnswerStopsAtAnOversizedKey(t *testing.T) {
	var opts []ElicitOption
	for i := 0; i < 4000; i++ {
		opts = append(opts, ElicitOption{Value: strings.Repeat("<", 5000) + strconv.Itoa(i)})
	}
	key := strings.Repeat("k", 33<<10)
	inputs := []ElicitInput{{Key: key, Fields: []ElicitField{{Name: "c", Options: opts}}}}
	if want := 2 + (len(key) + 2) + 3; largestAnswer(inputs) != want {
		t.Fatalf("counted %d, want %d (braces, key, punctuation)", largestAnswer(inputs), want)
	}
	if a := testing.AllocsPerRun(5, func() { largestAnswer(inputs) }); a != 0 {
		t.Fatalf("sizing allocated %v times", a)
	}
}

// A choice that cannot fit is told by its length, and one the escapes push over stops at the byte
// that does: neither is read to its end.
func TestLargestAnswerStopsInsideAnOversizedChoice(t *testing.T) {
	form := func(v string) []ElicitInput {
		return []ElicitInput{{Key: "k", Fields: []ElicitField{{Name: "c", Options: []ElicitOption{{Value: v}}}}}}
	}
	// {"k":{"c": is 10 bytes; the value comes on top of it, and the closing braces after it.
	const before = 2 + 3 + 3 + 4
	long := strings.Repeat("x", 4<<20)
	if got, want := largestAnswer(form(long)), before+len(long)+2; got != want {
		t.Fatalf("a choice too long by its length counted %d, want %d", got, want)
	}
	// Fits by length, over by escapes (six bytes each): the scan stops once past the bound, so
	// the count is far below the full encoding.
	esc := strings.Repeat("<", ElicitAnswerMaxBytes-100)
	got := largestAnswer(form(esc))
	if got <= ElicitAnswerMaxBytes || got >= before+len(esc)*3 {
		t.Fatalf("escaped choice counted %d, full encoding %d", got, before+len(esc)*6+2)
	}
	if n := jsonStringLenWithin(strings.Repeat("<", 100), 300); n <= 300 || n > 300+6 {
		t.Fatalf("scan went on past the budget: %d", n)
	}
	for _, s := range []string{"", "plain", "<>&\"\n", "é漢😀\xff"} {
		if got, want := jsonStringLenWithin(s, 1<<20), len(mustJSON(s)); got != want {
			t.Errorf("%q within a large budget: %d, encoder %d", s, got, want)
		}
	}
}

// The slot is taken before the caller is looked up: a full list refuses the call without a scan.
func TestElicitRelayRefusesAFullListBeforeLookingUpTheCaller(t *testing.T) {
	resetElicitations(t)
	ir := inputRequired{inputs: []ElicitInput{{Key: "a"}}}
	for i := 0; i < elicitMaxPending; i++ {
		if _, err := elicitations.add(context.Background(), ServerDef{ID: "s"}, "", elicitCall{params: map[string]json.RawMessage{}}, ir); err != nil {
			t.Fatal(err)
		}
	}
	var lookups atomic.Int32
	old := CallerPID
	CallerPID = func(*net.TCPAddr, *net.TCPAddr) (CallerProc, bool) { lookups.Add(1); return CallerProc{}, false }
	cleanupAfterRelays(t, func() { CallerPID = old })
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	res := waitCall(t, e.startCall(elicitCallBody, sseHeaders))
	if !strings.Contains(res.body, "too many calls") {
		t.Fatalf("CLI got %q", res.body)
	}
	if n := lookups.Load(); n != 0 {
		t.Fatalf("the caller was looked up %d times for a call that was refused", n)
	}
}

// blockedLookup makes the caller lookup wait until release is called (also on the test's way out,
// so a failed assertion cannot leave a call blocked until the whole run times out).
func blockedLookup(t *testing.T) (started <-chan struct{}, release func()) {
	t.Helper()
	st, rel := make(chan struct{}), make(chan struct{})
	var once, relOnce sync.Once
	old := CallerPID
	CallerPID = func(*net.TCPAddr, *net.TCPAddr) (CallerProc, bool) {
		once.Do(func() { close(st) })
		<-rel
		return CallerProc{}, false
	}
	release = func() { relOnce.Do(func() { close(rel) }) }
	// release comes first: a stop waits for the lookups, so a blocked one would never let it return.
	t.Cleanup(func() { release(); settleRelays(t); CallerPID = old })
	return st, release
}

// reservations is what the store holds, listed or not.
func reservations() int {
	elicitations.mu.Lock()
	defer elicitations.mu.Unlock()
	return len(elicitations.pending)
}

// noticesSeen collects the notifications a held call sends.
func noticesSeen(t *testing.T) chan PendingElicitation {
	t.Helper()
	ch := make(chan PendingElicitation, 8)
	old := noticeHeld
	noticeHeld = func(p PendingElicitation) { ch <- p }
	cleanupAfterRelays(t, func() { noticeHeld = old })
	return ch
}

// While the caller is being looked up the call holds its slot but is not shown: it is not listed,
// it cannot be answered, and nothing has been announced. It appears once its session is settled.
func TestElicitRelayShowsAHeldCallOnlyAfterTheLookup(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	notices := noticesSeen(t)
	// Last, so that a failure releases the lookup before any cleanup stops the relay and waits.
	started, release := blockedLookup(t)
	ch := e.startCall(elicitCallBody, sseHeaders)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the lookup never started")
	}
	if n := reservations(); n != 1 {
		t.Fatalf("the slot was not reserved before the lookup: %d held", n)
	}
	if n := len(PendingElicitations()); n != 0 {
		t.Fatalf("a call still being attributed was listed (%d)", n)
	}
	elicitations.mu.Lock()
	var id string
	for k := range elicitations.pending {
		id = k
	}
	elicitations.mu.Unlock()
	if _, err := AnswerElicitation(id, ElicitAnswer{Decline: true}); !errors.Is(err, ErrElicitationNotFound) {
		t.Fatalf("a call still being attributed was answerable: %v", err)
	}
	if len(notices) != 0 {
		t.Fatal("a call was announced before it was shown")
	}
	release()
	// The notification is the last step of publishing, so it is what is waited for.
	select {
	case n := <-notices:
		if n.ID != id {
			t.Fatalf("announced %+v, want call %s", n, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call was never announced")
	}
	p := waitPending(t, 1)[0]
	if p.ID != id {
		t.Fatalf("after the lookup: %+v", p)
	}
	if _, err := AnswerElicitation(p.ID, ElicitAnswer{Decline: true}); err != nil {
		t.Fatal(err)
	}
	waitCall(t, ch)
	if len(notices) != 0 {
		t.Fatalf("%d more notices", len(notices))
	}
}

// A CLI that leaves while its caller is being looked up frees the slot it took, and announces
// nothing.
func TestElicitRelayFreesTheSlotWhenTheCLILeavesDuringTheLookup(t *testing.T) {
	resetElicitations(t)
	started, release := blockedLookup(t)
	notices := noticesSeen(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.base+relayPath(), strings.NewReader(elicitCallBody))
	req.Header.Set(RelayKeyHeader, e.key)
	for k, v := range sseHeaders {
		req.Header.Set(k, v)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	// Whatever the way out, the request is over and the lookup released before the hook goes back.
	t.Cleanup(func() { cancel(); <-done; release() })
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the lookup never started")
	}
	// The reserved call's gone channel is the server-side request context: wait until the server
	// has seen the CLI leave, so that releasing the lookup cannot come first.
	elicitations.mu.Lock()
	var gone <-chan struct{}
	for _, p := range elicitations.pending {
		gone = p.gone
	}
	elicitations.mu.Unlock()
	if gone == nil {
		t.Fatal("no reserved call")
	}
	cancel()
	<-done
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never saw the CLI leave")
	}
	release()
	deadline := time.Now().Add(5 * time.Second)
	for reservations() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	elicitations.mu.Lock()
	left, held := elicitations.bytes, len(elicitations.pending)
	elicitations.mu.Unlock()
	if left != 0 || held != 0 {
		t.Fatalf("%d bytes, %d calls still counted after the CLI left", left, held)
	}
	// The slot is freed by the handler's last step, after the point where it would announce.
	if len(notices) != 0 {
		t.Fatal("a call whose CLI had left was announced")
	}
}

// What was read about the caller counts only if it is still the process that was found: a pid
// that was reused meanwhile leaves the call unattributed, in the environment branch and the
// OpenCode one alike.
func TestCallerSessionDropsAnAnswerAboutAReusedPID(t *testing.T) {
	fakeCaller(t, 99, "AF_SESSION_NAME=fix-mail\x00")
	oldHolds, oldRun, oldOC := SessionHoldsPID, CallerRunning, SharedOpenCodeCaller
	cleanupAfterRelays(t, func() { SessionHoldsPID, CallerRunning, SharedOpenCodeCaller = oldHolds, oldRun, oldOC })
	SessionHoldsPID = func(string, CallerProc) bool { return true }
	SharedOpenCodeCaller = func(context.Context, int, string) string { return "oc-slot" }
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "127.0.0.1:40000"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}))
	var asked []CallerProc
	CallerRunning = func(p CallerProc) bool { asked = append(asked, p); return true }
	if name, ok := callerSession(req, ""); name != "fix-mail" || !ok || len(asked) != 1 || asked[0] != (CallerProc{PID: 99, Start: 7}) {
		t.Fatalf("a running caller: %q %v, asked %v", name, ok, asked)
	}
	CallerRunning = func(CallerProc) bool { return false }
	if name, ok := callerSession(req, ""); name != "" || ok {
		t.Fatalf("a reused pid was attributed: %q %v", name, ok)
	}
	// The OpenCode branch: a process with no name of its own.
	fakeCaller(t, 100, "PATH=/bin\x00")
	if name, ok := callerSession(req, "ses_1"); name != "" || ok {
		t.Fatalf("a reused pid was attributed through OpenCode: %q %v", name, ok)
	}
	CallerRunning = func(CallerProc) bool { return true }
	if name, ok := callerSession(req, "ses_1"); name != "oc-slot" || !ok {
		t.Fatalf("a running OpenCode caller: %q %v", name, ok)
	}
}

// Lookups in flight are bounded: the ones past the bound go unattributed instead of waiting, and
// the slots come back.
func TestCallerSessionBoundsConcurrentLookups(t *testing.T) {
	const slots = 4 // the contract: not derived from the implementation's own constant
	if cap(attribSlots) != slots {
		t.Fatalf("lookup slots: %d, want %d", cap(attribSlots), slots)
	}
	release := make(chan struct{})
	var inFlight atomic.Int32
	var relOnce sync.Once
	var wg sync.WaitGroup
	old := CallerPID
	CallerPID = func(*net.TCPAddr, *net.TCPAddr) (CallerProc, bool) {
		inFlight.Add(1)
		<-release
		return CallerProc{}, false
	}
	// Release and join every lookup before the hook is put back, on every way out.
	t.Cleanup(func() { relOnce.Do(func() { close(release) }); wg.Wait(); CallerPID = old })
	newReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = "127.0.0.1:40000"
		return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}))
	}
	for i := 0; i < slots; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); callerSession(newReq(), "") }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for inFlight.Load() < slots {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d lookups started", inFlight.Load(), slots)
		}
		time.Sleep(time.Millisecond)
	}
	// One more, with every slot taken: it must return at once, without a lookup of its own. It
	// runs apart so that a regression that makes it wait fails here rather than hanging.
	type res struct {
		name string
		ok   bool
	}
	fifth := make(chan res, 1)
	wg.Add(1)
	go func() { defer wg.Done(); n, ok := callerSession(newReq(), ""); fifth <- res{n, ok} }()
	select {
	case r := <-fifth:
		if r.name != "" || r.ok || inFlight.Load() != slots {
			t.Fatalf("past the bound: %+v, %d lookups", r, inFlight.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a lookup past the bound waited for a slot")
	}
	relOnce.Do(func() { close(release) })
	wg.Wait()
	if len(attribSlots) != 0 {
		t.Fatalf("%d lookup slots still held", len(attribSlots))
	}
}

// A name from the caller's environment is verified only when the Agent can place the caller's
// process in that live session; an OpenCode name comes from the Agent's own mapping.
func TestCallerSessionVerifiesTheClaimedName(t *testing.T) {
	fakeCaller(t, 99, "AF_SESSION_NAME=fix-mail\x00")
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "127.0.0.1:40000"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}))
	old := SessionHoldsPID
	cleanupAfterRelays(t, func() { SessionHoldsPID = old })
	for _, tc := range []struct {
		name  string
		holds func(string, CallerProc) bool
		want  bool
	}{
		{"in the session", func(n string, p CallerProc) bool { return n == "fix-mail" && p.PID == 99 && p.Start == 7 }, true},
		{"not in the session", func(string, CallerProc) bool { return false }, false},
		{"no check available", nil, false},
	} {
		SessionHoldsPID = tc.holds
		name, ok := callerSession(req, "")
		if name != "fix-mail" || ok != tc.want {
			t.Errorf("%s: %q verified=%v, want fix-mail verified=%v", tc.name, name, ok, tc.want)
		}
	}
}

func TestElicitRelayListsWhetherTheSessionWasVerified(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	fakeCaller(t, 4242, "AF_SESSION_NAME=fix-mail\x00")
	old := SessionHoldsPID
	SessionHoldsPID = func(string, CallerProc) bool { return false }
	cleanupAfterRelays(t, func() { SessionHoldsPID = old })
	ch := e.startCall(elicitCallBody, sseHeaders)
	p := waitPending(t, 1)[0]
	if p.Session != "fix-mail" || p.SessionVerified {
		t.Fatalf("listed %q verified=%v: the card keeps the claimed name, unverified", p.Session, p.SessionVerified)
	}
	got, err := AnswerElicitation(p.ID, allowOnce)
	if err != nil || got.Session != "fix-mail" || got.SessionVerified {
		t.Fatalf("answered %+v %v", got, err)
	}
	waitCall(t, ch)
}

// A hook put back with cleanupAfterRelays is not read any more: neither by a handler looking up
// the caller of a held call, nor by the lookup the detail log runs beside a logged one. Without
// that wait a lookup can call the nil CallerPID the restore put back.
func TestCleanupAfterRelaysWaitsForTheCallerLookups(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "held call", false: "logged call"}[held], func(t *testing.T) {
			resetElicitations(t)
			var looked, early atomic.Bool
			left := make(chan struct{})
			t.Run("body", func(t *testing.T) {
				// A held call is looked up by its handler, which a stop does not wait for.
				answers, body := toolAnswers, toolCallBody(1, "ok")
				if held {
					answers, body = jsonAnswer(askThenComplete), elicitCallBody
				}
				e := newRelayEnv(t, newUpstream(t, answers))
				if held {
					flagElicitation(t, ElicitationRelay)
				}
				started := make(chan struct{})
				old := CallerPID
				CallerPID = func(*net.TCPAddr, *net.TCPAddr) (CallerProc, bool) {
					close(started)
					time.Sleep(200 * time.Millisecond) // still running when the body has ended
					looked.Store(true)
					return CallerProc{}, false
				}
				// Looked at as the hook goes back: the env's own cleanup, which runs later, would
				// wait too and hide a restore that did not.
				cleanupAfterRelays(t, func() {
					early.Store(!looked.Load())
					CallerPID = old
				})
				req, err := http.NewRequest(http.MethodPost, e.base+relayPath(), strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set(RelayKeyHeader, e.key)
				for k, v := range sseHeaders {
					req.Header.Set(k, v)
				}
				// A held call gets no answer: the stop ends it, so no error is reported.
				go func() {
					defer close(left)
					if resp, err := http.DefaultClient.Do(req); err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						resp.Body.Close()
					}
				}()
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("the lookup never started")
				}
			})
			if early.Load() {
				t.Error("the hook was put back with a lookup still running")
			}
			<-left
		})
	}
}
