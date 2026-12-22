package opencode

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func toolMsg(id, name, output string) string {
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":1791931000001,"completed":1791931000002},`+
		`"model":{"id":"m","providerID":"stub"},"content":[{"type":"tool","id":"c_%s","name":%q,`+
		`"state":{"status":"completed","input":{"command":"ls","description":"d","prompt":"p","questions":[{"question":"Q"}]},`+
		`"content":[{"type":"text","text":%s}]}}]}`, id, id, name, jsonString(output))
}

// userMsg is newer than every recorded fixture, so an appended one sorts last.
func userMsg(id, text string) string {
	return fmt.Sprintf(`{"id":%q,"type":"user","time":{"created":1799999999999},"text":%s}`, id, jsonString(text))
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func decodeMsgs(t *testing.T, msgs ...string) []v2Msg {
	t.Helper()
	var out []v2Msg
	if err := json.Unmarshal([]byte("["+strings.Join(msgs, ",")+"]"), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Cutting outputs early must not change what a turn shows, including the readers that parse the
// whole output: a subagent's wrapper, a question's answer, a generated image's result.
func TestV2CappedOutputsGiveTheSameTurns(t *testing.T) {
	long := strings.Repeat("é line of output\n", 2000)
	msgs := []string{
		userMsg("msg_0", "go"),
		toolMsg("msg_1", "bash", "  "+long+"  "),
		userMsg("msg_2", "go on"),
		toolMsg("msg_3", "subagent", "<subagent id=\"x\">\n"+long+"\n</subagent>"),
		userMsg("msg_4", "ask"),
		toolMsg("msg_5", "question", `User has answered your questions: "Q"="`+strings.Repeat("a", 5000)+`".`),
		userMsg("msg_6", "draw"),
		toolMsg("msg_7", transcript.GenerateImageTool, `{"warnings":["`+strings.Repeat("w", 5000)+`"],"files":[{"path":"/work/a.png"}]}`),
		userMsg("msg_8", "again"),
		toolMsg("msg_9", "af_1a2b3c4d_"+transcript.GenerateImageTool, `{"warnings":["`+strings.Repeat("w", 5000)+`"],"files":[{"path":"/work/b.png"}]}`),
	}
	whole := v2Conv{Info: &v2SessionInfo{}, Msgs: decodeMsgs(t, msgs...)}
	cut := v2Conv{Info: &v2SessionInfo{}, Msgs: decodeMsgs(t, msgs...)}
	capOutputs(cut.Msgs)
	if got := len(cut.Msgs[1].Content[0].State.Content[0].Text); got > 10_000 {
		t.Fatalf("the bash output was not cut: %d bytes", got)
	}
	want := v2Turns(whole, false)
	if got := v2Turns(cut, false); !reflect.DeepEqual(got, want) {
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(got)
		t.Errorf("turns differ\nwhole: %.2000s\ncut:   %.2000s", a, b)
	}
	var kinds []string
	for _, tn := range want {
		for _, p := range tn.Parts {
			kinds = append(kinds, p.Kind)
		}
	}
	cards := 0
	for _, k := range kinds {
		if k == "userfile" {
			cards++
		}
	}
	if cards != 2 {
		t.Fatalf("picture cards = %d, want one per generate_image, bare and namespaced: %v", cards, kinds)
	}
	for _, k := range []string{"tool", "delegation", "question", "userfile"} {
		if !slices.Contains(kinds, k) {
			t.Fatalf("the conversation did not render as built, no %s part: %v", k, kinds)
		}
	}
}

// longConversation is more than two pages.
func longConversation() []string {
	var msgs []string
	for i := 0; i < 2*v2PageSize+10; i++ {
		msgs = append(msgs, toolMsg(fmt.Sprintf("msg_%04d", i), "bash", fmt.Sprintf("out %d", i)))
	}
	return msgs
}

// sameDecode: b's message i is the one a's read decoded, not a second decoding of it.
func sameDecode(a, b []v2Msg, i int) bool { return &a[i].Content[0] == &b[i].Content[0] }

func TestV2UnchangedPagesAreNotDecodedAgain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m := v2Slot(t, "tool.messages.json")
	d.messages["ses_a"] = longConversation()
	api := v2TargetFor(m)
	read := func() ([]v2Msg, uint64) {
		t.Helper()
		msgs, stamp, _, err := api.messagesRead("ses_a")
		if err != nil || stamp == 0 {
			t.Fatal(stamp, err)
		}
		return msgs, stamp
	}
	first, stamp := read()
	again, againStamp := read()
	last := len(first) - 1
	if againStamp != stamp || !sameDecode(first, again, 0) || !sameDecode(first, again, v2PageSize) || !sameDecode(first, again, last) {
		t.Errorf("an unchanged conversation was decoded again")
	}

	d.mu.Lock()
	d.messages["ses_a"][last] = toolMsg(fmt.Sprintf("msg_%04d", last), "bash", "grown")
	d.mu.Unlock()
	grown, grownStamp := read()
	if grownStamp == stamp || grown[last].Content[0].State.Content[0].Text != "grown" {
		t.Errorf("a changed message was not read: %+v", grown[last].Content[0].State.Content)
	}
	if !sameDecode(first, grown, 0) || !sameDecode(first, grown, v2PageSize) {
		t.Errorf("the unchanged pages were decoded again")
	}

	d.mu.Lock()
	d.messages["ses_a"][0] = toolMsg("msg_0000", "bash", "rewritten")
	d.mu.Unlock()
	if rewritten, s := read(); s == grownStamp || rewritten[0].Content[0].State.Content[0].Text != "rewritten" {
		t.Errorf("a change in the first page was missed")
	}
}

// cachedTurns is the slice turnsFor keeps for the slot's conversation.
func cachedTurns(t *testing.T, tg apiTarget, ses string) []transcript.Turn {
	t.Helper()
	key := v2TurnsKey{addr: tg.Addr, ses: ses}
	if tg.offline {
		key.db = dbPath()
	}
	e, ok := v2TurnReads.get(key)
	if !ok {
		t.Fatal("no turns kept")
	}
	return e.turns
}

func TestV2TurnsAreReusedUntilSomethingChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m := v2Slot(t, "tool.messages.json")
	api := v2TargetFor(m)
	first, _ := readTranscript(m)
	want := turnsJSON(t, first)
	kept := cachedTurns(t, api, "ses_a")

	// What a reader does to the answer (resolveUserFiles, tagInjectedTurns) stays its own.
	first.Turns[0].Source = "operator"
	first.Turns[1].Parts[0].Text = "rewritten by the reader"
	second, _ := readTranscript(m)
	if got := turnsJSON(t, second); got != want {
		t.Errorf("a reader's write reached the next read:\n%s", got)
	}
	if &cachedTurns(t, api, "ses_a")[0] != &kept[0] {
		t.Errorf("an unchanged conversation was rendered again")
	}
	// The same for an answer that came from the cache.
	second.Turns[1].Parts[0].Text = "rewritten by the next reader"
	if again, _ := readTranscript(m); turnsJSON(t, again) != want {
		t.Errorf("a write into a reused answer reached the next read:\n%s", turnsJSON(t, again))
	}

	d.mu.Lock()
	d.messages["ses_a"] = append(d.messages["ses_a"], userMsg("msg_zzz", "one more"))
	d.mu.Unlock()
	third, _ := readTranscript(m)
	if len(third.Turns) != len(second.Turns)+1 || third.Turns[len(third.Turns)-1].Text != "one more" {
		t.Errorf("a new message is missing: %s", turnsJSON(t, third))
	}
}

// The declared model window is not part of the conversation, so it is compared on its own.
func TestV2TurnsFollowADeclaredWindow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	invalidateWindows()
	t.Cleanup(invalidateWindows)
	_, m := v2Slot(t, "tool.messages.json")
	before, _ := readTranscript(m)
	a := before.Turns[len(before.Turns)-1]
	if a.CtxWindow != 0 {
		t.Fatalf("window before any config = %d", a.CtxWindow)
	}
	cfg := engineConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(`{"provider":{"stub":{"models":{"m":{"limit":{"context":1234}}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	invalidateWindows()
	after, _ := readTranscript(m)
	if got := after.Turns[len(after.Turns)-1].CtxWindow; got != 1234 {
		t.Errorf("window = %d, want the declared 1234", got)
	}
}

// A subagent's messages and running state are not in the parent's listing.
func TestV2TurnsFollowASubagent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	childMsg := func(text string) string {
		return fmt.Sprintf(`{"id":"msg_kid","type":"assistant","time":{"created":1791931541500},"model":{"id":"m","providerID":"stub"},"content":[{"type":"text","text":%q}]}`, text)
	}
	d, m, _, child := subagentConversation(t, []string{childMsg("starting")})
	sidechain := func() transcript.Turn {
		t.Helper()
		td, _ := readTranscript(m)
		for _, tn := range td.Turns {
			if tn.Sidechain {
				return tn
			}
		}
		t.Fatalf("no subagent turn: %s", turnsJSON(t, td))
		return transcript.Turn{}
	}
	if got := sidechain(); got.Text != "starting" || got.Open {
		t.Fatalf("subagent turn = %q open=%v", got.Text, got.Open)
	}
	d.mu.Lock()
	d.active = []string{child}
	d.mu.Unlock()
	if got := sidechain(); !got.Open {
		t.Errorf("a child that started running is not marked")
	}
	d.mu.Lock()
	d.messages[child] = []string{childMsg("finished")}
	d.mu.Unlock()
	if got := sidechain(); got.Text != "finished" {
		t.Errorf("subagent turn = %q, want its new text", got.Text)
	}
}

func TestCloneTurnsCopiesEverySliceAReaderWrites(t *testing.T) {
	build := func() []transcript.Turn {
		return []transcript.Turn{{Role: "assistant", Parts: []transcript.Part{{
			Kind: "userfile", Files: []string{"a"}, Edits: []transcript.Edit{{Old: "o"}},
			Questions: []transcript.Question{{Question: "q", Options: []transcript.Option{{Label: "l"}}}},
		}}}}
	}
	src := build()
	out := cloneTurns(src)
	out[0].Role = "x"
	p := &out[0].Parts[0]
	p.Files[0], p.Edits[0].Old, p.Questions[0].Question, p.Questions[0].Options[0].Label = "x", "x", "x", "x"
	p.Kind = "x"
	if !reflect.DeepEqual(src, build()) {
		t.Errorf("a write into the copy reached the source: %+v", src)
	}
	if got := cloneTurns([]transcript.Turn{}); got == nil {
		t.Errorf("an empty transcript must stay [] on the wire, not null")
	}
}

func TestV2StoreRereadsOnlyWhatChanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1, 2)
	addStoreMessages(t, db, "ses_a", []json.RawMessage{
		json.RawMessage(userMsg("msg_0", "hi")),
		json.RawMessage(toolMsg("msg_1", "bash", "first")),
	})
	part := func(output string) string {
		return fmt.Sprintf(`{"type":"tool","id":"c_msg_1","name":"bash","state":{"status":"completed","content":[{"type":"text","text":%q}]}}`, output)
	}
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(db, `UPDATE session_part SET data = ? WHERE message_id = 'msg_1'`, part("first"))
	exec(db, `UPDATE session_message SET data = ? WHERE id = 'msg_0'`, `{"time":{"created":1791931000000},"text":"hi"}`)
	read := func() ([]v2Msg, uint64) {
		t.Helper()
		msgs, stamp, _, err := storeRead("ses_a")
		if err != nil || stamp == 0 {
			t.Fatal(stamp, err)
		}
		return msgs, stamp
	}
	first, stamp := read()
	again, againStamp := read()
	if againStamp != stamp || !sameDecode(first, again, 1) {
		t.Errorf("an unchanged store was read again")
	}

	prev := stamp
	changed := func(what string, check func([]v2Msg) bool) {
		t.Helper()
		msgs, s := read()
		if s == prev || !check(msgs) {
			t.Errorf("%s: missed (%+v)", what, msgs)
		}
		prev = s
	}
	output := func(want string) func([]v2Msg) bool {
		return func(msgs []v2Msg) bool { return msgs[1].Content[0].outputText() == want }
	}
	// Same length, only the time moved: how opencode rewrites a row.
	exec(db, `UPDATE session_part SET data = ?, time_updated = 7 WHERE message_id = 'msg_1'`, part("FIRST"))
	changed("part rewritten at the same length", output("FIRST"))
	exec(db, `UPDATE session_part SET data = ? WHERE message_id = 'msg_1'`, part("longer output"))
	changed("part grown", output("longer output"))
	addStorePart(t, db, "ses_a", "msg_1", 1, `{"type":"text","text":"done"}`)
	changed("part added", func(m []v2Msg) bool { return len(m[1].Content) == 2 })
	exec(db, `UPDATE session_message SET data = ?, time_updated = 9 WHERE id = 'msg_0'`, `{"time":{"created":1791931000000},"text":"ho"}`)
	changed("message rewritten", func(m []v2Msg) bool { return m[0].Text == "ho" })
	exec(db, `UPDATE session_part SET data = ?, time_updated = 20 WHERE message_id = 'msg_1' AND ordinal = 0`, part("aaaa"))
	exec(db, `UPDATE session_part SET data = ?, time_updated = 10 WHERE message_id = 'msg_1' AND ordinal = 1`, `{"type":"text","text":"bbbb"}`)
	changed("two parts set up", output("aaaa"))
	exec(db, `UPDATE session_part SET data = ?, time_updated = 19 WHERE message_id = 'msg_1' AND ordinal = 0`, part("aaa"))
	exec(db, `UPDATE session_part SET data = ?, time_updated = 11 WHERE message_id = 'msg_1' AND ordinal = 1`, `{"type":"text","text":"bbbbb"}`)
	changed("two parts changing by opposite amounts", output("aaa"))
	exec(db, `INSERT INTO session_message VALUES ('msg_2', 'ses_a', 'user', 3, 0, 0, '{"text":"more"}')`)
	changed("message added", func(m []v2Msg) bool { return len(m) == 3 })
	exec(db, `DELETE FROM session_message WHERE id = 'msg_2'`)
	changed("message removed", func(m []v2Msg) bool { return len(m) == 2 })
}

func TestRecentCacheStaysWithinItsBudget(t *testing.T) {
	var c recentCache[string, int]
	third := v2CacheBytes / 3
	c.put("a", 1, third)
	c.put("b", 2, third)
	c.put("c", 3, third)
	time.Sleep(time.Millisecond)
	if _, ok := c.get("a"); !ok {
		t.Fatal("a is gone before the budget was passed")
	}
	c.put("d", 4, third) // the least recently read goes: b
	has := func(k string) bool { _, ok := c.get(k); return ok }
	if !has("a") || has("b") || !has("c") || !has("d") {
		t.Errorf("kept a=%v b=%v c=%v d=%v, want all but b", has("a"), has("b"), has("c"), has("d"))
	}
	// Replacing gives the old size back. d was read last, so anything evicted for it would show.
	c.put("d", 5, third)
	if !has("a") || !has("c") || c.bytes != 3*third {
		t.Errorf("replacing an entry evicted another: %d bytes", c.bytes)
	}
	c.put("huge", 6, v2CacheBytes+1)
	if has("huge") || !has("a") || !has("c") || !has("d") {
		t.Errorf("an entry over the whole budget must be left out and push nothing out")
	}
	// Idle entries leave on the next sweep.
	c.mu.Lock()
	c.m["a"].used = time.Now().Add(-v2CacheIdle - time.Second)
	c.swept = time.Time{}
	c.mu.Unlock()
	if has("a") || !has("c") || c.bytes != 2*third {
		t.Errorf("the idle sweep left a=%v, %d bytes", has("a"), c.bytes)
	}
}

// Polls of one conversation overlap, and each writes into its own answer (go test -race).
func TestV2ConcurrentReadsOwnTheirAnswers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, m := v2Slot(t, "tool.messages.json")
	first, _ := readTranscript(m)
	want := turnsJSON(t, first)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				td, _ := readTranscript(m)
				if got := turnsJSON(t, td); got != want {
					t.Errorf("read = %s", got)
					return
				}
				td.Turns[1].Parts[0].Text = "mine"
				td.Turns[0].Source = "mine"
			}
		}()
	}
	wg.Wait()
}

// An answer that does not parse is kept nowhere: the next poll decodes what the daemon serves then.
func TestV2UnparseablePageIsNotKept(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m := v2Slot(t, "tool.messages.json")
	api := v2TargetFor(m)
	good := d.messages["ses_a"]
	d.mu.Lock()
	d.messages["ses_a"] = []string{`{"id":`}
	d.mu.Unlock()
	// Twice: the second time the bytes are ones already seen.
	for range 2 {
		if _, stamp, _, err := api.messagesRead("ses_a"); err == nil || stamp != 0 {
			t.Fatalf("a broken answer read as stamp %d, err %v", stamp, err)
		}
	}
	d.mu.Lock()
	d.messages["ses_a"] = good
	d.mu.Unlock()
	if msgs, stamp, _, err := api.messagesRead("ses_a"); err != nil || stamp == 0 || len(msgs) != len(good) {
		t.Errorf("the next read: %d messages, stamp %d, %v", len(msgs), stamp, err)
	}
}

// A conversation the daemon served only in part has no stamp, so its turns are not kept.
func TestV2PartialReadIsNotStamped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m := v2Slot(t, "tool.messages.json")
	d.messages["ses_a"] = longConversation()
	api := v2TargetFor(m)
	whole, err := api.conversation(m)
	if err != nil || whole.stamp == 0 {
		t.Fatal(whole.stamp, err)
	}
	// The second page fails; the first one stands.
	inner := d.f.srv.Config.Handler
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") != "" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		inner.ServeHTTP(w, r)
	})
	part, err := api.conversation(m)
	if err != nil || len(part.Msgs) != v2PageSize || part.stamp != 0 {
		t.Errorf("partial read: %d messages, stamp %d, %v", len(part.Msgs), part.stamp, err)
	}
}

// A subagent whose record and messages are gone stays gone without stopping the reuse, and one
// that shows up again is rendered.
func TestV2AGoneSubagentDoesNotStopReuse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	kid := `{"id":"msg_kid","type":"assistant","time":{"created":1791931541500},"model":{"id":"m","providerID":"stub"},"content":[{"type":"text","text":"back"}]}`
	d, m, _, child := subagentConversation(t, []string{kid})
	record := d.sessions[child]
	d.mu.Lock()
	delete(d.sessions, child)
	delete(d.messages, child)
	d.mu.Unlock()
	api := v2TargetFor(m)
	gone, err := api.conversation(m)
	if err != nil || gone.stamp == 0 || len(gone.Kids) != 0 {
		t.Fatalf("with a gone child: stamp %d, %d kids, %v", gone.stamp, len(gone.Kids), err)
	}
	before := len(turnsFor(gone))
	d.mu.Lock()
	d.sessions[child] = record
	d.messages[child] = []string{kid}
	d.mu.Unlock()
	back, _ := api.conversation(m)
	if got := turnsFor(back); back.stamp == gone.stamp || len(got) != before+1 {
		t.Errorf("the child that came back is missing: %d turns, had %d", len(got), before)
	}
}

// A reading that left a row out says so every time it is reused: a settle must not take it.
func TestV2StoreReuseKeepsSkipped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1, 2)
	addStoreMessages(t, db, "ses_a", []json.RawMessage{json.RawMessage(toolMsg("msg_1", "bash", "ok"))})
	addStorePart(t, db, "ses_a", "msg_1", 1, `not json`)
	first, stamp, skipped, err := storeRead("ses_a")
	if err != nil || stamp == 0 || !skipped {
		t.Fatalf("first read: stamp %d skipped %v %v", stamp, skipped, err)
	}
	again, _, skipped, err := storeRead("ses_a")
	if err != nil || !sameDecode(first, again, 0) || !skipped {
		t.Errorf("reused read: same=%v skipped=%v %v", sameDecode(first, again, 0), skipped, err)
	}
}

func TestV2StoredTurnsAreReused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeV2Store(t, "ses_a", "tool.messages.json")
	m := v2Meta(t, "ses_a")
	useTarget(t, apiTarget{offline: true})
	first, _ := readTranscript(m)
	kept := cachedTurns(t, apiTarget{offline: true}, "ses_a")
	second, _ := readTranscript(m)
	if len(first.Turns) == 0 || turnsJSON(t, first) != turnsJSON(t, second) {
		t.Fatalf("reads differ: %s / %s", turnsJSON(t, first), turnsJSON(t, second))
	}
	if &cachedTurns(t, apiTarget{offline: true}, "ses_a")[0] != &kept[0] {
		t.Errorf("an unchanged stored conversation was rendered again")
	}
}
