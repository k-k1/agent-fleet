package muse

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
)

func userMsg(id string) msp.Item {
	it := item(msp.ItemKindUserMessage, id, 1)
	it.Text = sp("q " + id)
	return it
}

func agentMsg(id, text string, phase msp.MessagePhase, at string) msp.Item {
	it := item(msp.ItemKindAgentMessage, id, 1)
	it.Text = sp(text)
	if phase != "" {
		p := phase
		it.MessagePhase = &p
	}
	if at != "" {
		it.RecordedAt = sp(at)
	}
	return it
}

func answerToolItem(id string) msp.Item {
	it := item(msp.ItemKindToolCall, id, 1)
	it.Tool = sp("shell")
	return it
}

func TestLastAnswerOf(t *testing.T) {
	const (
		t1 = "2026-11-30T10:00:00Z"
		t2 = "2026-11-30T10:05:00Z"
	)
	inProgress := agentMsg("a-live", "streaming half", msp.MessagePhaseFinalAnswer, t2)
	inProgress.Status = msp.ItemStatusInProgress
	cancelled := agentMsg("a-cancel", "cancelled draft", msp.MessagePhaseFinalAnswer, t2)
	cancelled.Status = msp.ItemStatusCancelled
	cutOff := agentMsg("a-cut", "cut off mid-sentence", msp.MessagePhaseFinalAnswer, t2)
	cutOff.CutOff = new(bool)
	*cutOff.CutOff = true
	sub := agentMsg("a-sub", "the subagent said this", msp.MessagePhaseFinalAnswer, t2)
	sub.SubagentID = sp("child-1")
	turnErr := item(itemKindTurnError, "err", 1)

	tests := []struct {
		name     string
		items    []msp.Item
		inFlight bool
		meta     map[string]itemMeta
		say      string
		at       string
		model    string
	}{
		{name: "no items", items: nil},
		{
			name:     "final answer preferred to commentary of the same turn",
			items:    []msp.Item{userMsg("u1"), agentMsg("c1", "let me look", msp.MessagePhaseCommentary, t1), answerToolItem("t1"), agentMsg("f1", "The fix is in.", msp.MessagePhaseFinalAnswer, t2)},
			inFlight: true, say: "The fix is in.", at: t2,
		},
		{
			name:     "commentary alone is not an answer",
			items:    []msp.Item{userMsg("u1"), agentMsg("c1", "let me look", msp.MessagePhaseCommentary, t1)},
			inFlight: false,
		},
		{
			name:     "a newer in-flight message does not replace the previous answer",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "old answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), inProgress},
			inFlight: true, say: "old answer", at: t1,
		},
		{
			name:     "a cancelled or cut-off or subagent message never counts",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "old answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), cancelled, cutOff, sub},
			inFlight: false, say: "old answer", at: t1,
		},
		{
			name:     "a failed newer turn keeps the previous answer",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "old answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), agentMsg("p2", "trying", "", t2), turnErr},
			inFlight: false, say: "old answer", at: t1,
		},
		{
			name:     "legacy phase-less text before a tool call is not an answer",
			items:    []msp.Item{userMsg("u1"), agentMsg("a1", "checking the file", "", t1), answerToolItem("t1")},
			inFlight: false,
		},
		{
			name:     "legacy phase-less last message of a closed turn is an answer",
			items:    []msp.Item{userMsg("u1"), agentMsg("a1", "checking", "", t1), answerToolItem("t1"), agentMsg("a2", "all done", "", t2), userMsg("u2")},
			inFlight: true, say: "all done", at: t2,
		},
		{
			name:     "legacy phase-less message of a running open turn is not yet trusted",
			items:    []msp.Item{userMsg("u1"), agentMsg("a1", "all done", "", t2)},
			inFlight: true,
		},
		{
			name:     "legacy phase-less message of a stopped open turn is trusted",
			items:    []msp.Item{userMsg("u1"), agentMsg("a1", "all done", "", t2)},
			inFlight: false, say: "all done", at: t2,
		},
		{
			name:     "a legacy answer followed by a turn error is not trusted",
			items:    []msp.Item{userMsg("u1"), agentMsg("a1", "all done", "", t2), turnErr},
			inFlight: false,
		},
		{
			name:     "a missing or malformed recorded time yields no age but keeps the line",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, "yesterday")},
			inFlight: false, say: "answer",
		},
		{
			name:     "the model is the one stamped on the answer, not the latest one",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "first", msp.MessagePhaseFinalAnswer, t1), userMsg("u2"), agentMsg("f2", "second", msp.MessagePhaseFinalAnswer, t2), userMsg("u3")},
			meta:     map[string]itemMeta{"f1": {first: "model-a"}, "f2": {first: "model-b"}},
			inFlight: true, say: "second", at: t2, model: "model-b",
		},
		{
			name:     "an answer with no stamped model carries none",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, t1)},
			meta:     map[string]itemMeta{"f1": {}},
			inFlight: false, say: "answer", at: t1,
		},
		{
			name:     "the line is folded to one capped line",
			items:    []msp.Item{userMsg("u1"), agentMsg("f1", "line one\n\n  line   two "+strings.Repeat("x", 200), msp.MessagePhaseFinalAnswer, t1)},
			inFlight: false, say: "line one line two " + strings.Repeat("x", 102) + "…", at: t1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := lastAnswerOf(tc.items, tc.meta, tc.inFlight)
			if got.Say != tc.say || got.At != tc.at || got.Model != tc.model {
				t.Errorf("lastAnswerOf = {say %q, at %q, model %q}, want {say %q, at %q, model %q}",
					got.Say, got.At, got.Model, tc.say, tc.at, tc.model)
			}
		})
	}
}

// LastAnswer reads the store the handle writes: the model stamped at the time, a switch after
// the answer leaving the earlier answer's model alone, and a re-read only when the file moved.
func TestLastAnswerReadsTheStoreAndKeepsTheAnsweringModel(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-answer")
	h := &threadHandle{name: m.Name, slotSid: slotSid(m)}
	switchTo := func(model string) {
		h.onNotify(msp.NotificationSessionModelChanged, []byte(`{"sessionId":"s","modelId":"`+model+`","source":"user","sourceRange":{},"viewCursor":"c"}`))
	}
	ans := func(alive bool) (string, string, string) {
		a, ok := (agentImpl{}).LastAnswer(m, alive)
		if !ok {
			t.Fatal("LastAnswer not ok")
		}
		return a.Say, a.At, a.Model
	}

	if say, at, model := ans(true); say != "" || at != "" || model != "" {
		t.Fatalf("before any item: %q %q %q, want all empty", say, at, model)
	}

	switchTo("model-a")
	h.onItem(userMsg("u1"))
	h.onItem(agentMsg("f1", "first answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	say, at, model := ans(true)
	if say != "first answer" || at != "2026-11-30T10:00:00Z" || model != "model-a" {
		t.Fatalf("after first answer: %q %q %q", say, at, model)
	}

	// A model switch with no new answer must not relabel the earlier answer.
	switchTo("model-b")
	if _, _, model := ans(true); model != "model-a" {
		t.Errorf("model after a bare switch = %q, want model-a", model)
	}

	// A new prompt starts: the answer stays and keeps its own time.
	h.onItem(userMsg("u2"))
	live := agentMsg("f2", "stream", msp.MessagePhaseFinalAnswer, "2026-11-30T10:09:00Z")
	live.Status = msp.ItemStatusInProgress
	h.onItem(live)
	if say, at, model := ans(true); say != "first answer" || at != "2026-11-30T10:00:00Z" || model != "model-a" {
		t.Errorf("during the next turn: %q %q %q, want the first answer unchanged", say, at, model)
	}

	// The next turn completes: now the line, time and model move together.
	done := agentMsg("f2", "second answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:10:00Z")
	done.Revision = 2
	h.onItem(done)
	if say, at, model := ans(true); say != "second answer" || at != "2026-11-30T10:10:00Z" || model != "model-b" {
		t.Errorf("after the second answer: %q %q %q", say, at, model)
	}
}

// An unreadable store is a failed read (the caller keeps what it had), not an empty answer.
func TestLastAnswerFailsOnAnUnreadableStore(t *testing.T) {
	st := newStore(t)
	m := metaFor(t, "muse-unreadable")
	// A directory where the file should be: Stat succeeds, the read fails.
	if err := os.MkdirAll(openStore(slotSid(m)).Path(), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = st
	if _, ok := (agentImpl{}).LastAnswer(m, false); ok {
		t.Error("LastAnswer ok on an unreadable store, want a failed read")
	}
}

// The parse is skipped while the file has not moved.
func TestLastAnswerReparsesOnlyWhenTheStoreMoved(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-cache")
	st := openStore(slotSid(m))
	if err := st.Append(userMsg("u1")); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	r := agentImpl{}
	if a, _ := r.LastAnswer(m, false); a.Say != "one" {
		t.Fatalf("first read = %q", a.Say)
	}
	// Poison the cache entry: an unchanged store must be served from it.
	answerCacheMu.Lock()
	e := answerCache[st.sid]
	e.ans.Say = "cached"
	answerCache[st.sid] = e
	answerCacheMu.Unlock()
	if a, _ := r.LastAnswer(m, false); a.Say != "cached" {
		t.Errorf("an unchanged store was parsed again (%q)", a.Say)
	}
	// A write moves size and mtime; make the mtime unambiguous on coarse clocks.
	if err := st.Append(userMsg("u2")); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(agentMsg("f2", "two", msp.MessagePhaseFinalAnswer, "2026-11-30T10:01:00Z")); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(st.Path(), time.Now().Add(time.Second), time.Now().Add(time.Second))
	if a, _ := r.LastAnswer(m, false); a.Say != "two" {
		t.Errorf("a moved store was not parsed again (%q)", a.Say)
	}
}

// Review round 1 (#5533): the legacy (phase-less) rules around steering, compaction, delegation,
// discarded drafts and a model stamp that arrives late.
func TestLastAnswerOfLegacyEvidence(t *testing.T) {
	const t1, t2, t3 = "2026-11-30T10:00:00Z", "2026-11-30T10:05:00Z", "2026-11-30T10:09:00Z"
	prior := []msp.Item{userMsg("u0"), agentMsg("f0", "previous answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u1")}
	steered := userMsg("u-steer")
	steered.Steered = new(bool)
	*steered.Steered = true
	delegation := item(msp.ItemKindSubagent, "d1", 1)
	delegation.ChildSessionID = sp("child-1")
	delegation.SubagentID = sp("child-1")
	childSay := agentMsg("child-a", "the child's own answer", msp.MessagePhaseFinalAnswer, t3)
	childSay.SubagentID = sp("child-1")
	draft := agentMsg("draft", "half a thought", "", t3)
	draft.Status = msp.ItemStatusCancelled
	cut := agentMsg("cut", "cut off", "", t3)
	cut.CutOff = new(bool)
	*cut.CutOff = true

	tests := []struct {
		name     string
		tail     []msp.Item
		inFlight bool
		say      string
	}{
		{"a steered message then work: the steer does not close the turn", []msp.Item{agentMsg("p", "looking into it", "", t2), steered, answerToolItem("t")}, false, "previous answer"},
		{"a steered message alone still means the turn went on", []msp.Item{agentMsg("p", "looking into it", "", t2), steered}, false, "previous answer"},
		{"compaction is not a person's input and does not close the turn", []msp.Item{agentMsg("p", "looking into it", "", t2), item(msp.ItemKindCompaction, "c1", 1), answerToolItem("t")}, false, "previous answer"},
		{"a delegation (with the child's ids) is work behind the sentence before it", []msp.Item{agentMsg("p", "asking a child", "", t2), delegation, childSay, userMsg("u2")}, false, "previous answer"},
		{"a cancelled draft after a completed legacy message rejects it", []msp.Item{agentMsg("p", "looking into it", "", t2), draft}, false, "previous answer"},
		{"a cut-off draft after a completed legacy message rejects it, even once a prompt closed the turn", []msp.Item{agentMsg("p", "looking into it", "", t2), cut, userMsg("u2")}, false, "previous answer"},
		{"a later plain message makes the earlier one commentary, and is the answer itself once closed", []msp.Item{agentMsg("p", "looking into it", "", t2), agentMsg("q", "done, here it is", "", t3), userMsg("u2")}, false, "done, here it is"},
		{"no turn in flight: the trailing legacy message is the answer (stopped, or idle after a resume)", []msp.Item{agentMsg("p", "all done", "", t2)}, false, "all done"},
		{"turn in flight: the same message is not yet trusted", []msp.Item{agentMsg("p", "all done", "", t2)}, true, "previous answer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			items := append(append([]msp.Item{}, prior...), tc.tail...)
			if got := lastAnswerOf(items, nil, tc.inFlight).Say; got != tc.say {
				t.Errorf("say = %q, want %q", got, tc.say)
			}
		})
	}
}

// An answer whose first record carried no model keeps none: a later revision arriving after a
// switch must not relabel it.
func TestLastAnswerModelIsTheFirstRecordsStamp(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-first-stamp")
	st := openStore(slotSid(m))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.appendRecord(record{Item: userMsg("u1")}))
	a := agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z")
	must(st.appendRecord(record{Item: a})) // unstamped first record (older store / backfill)
	a.Revision = 2
	must(st.appendRecord(record{Item: a, Model: "model-after-switch"}))
	got, ok := (agentImpl{}).LastAnswer(m, false)
	if !ok || got.Say != "answer" || got.Model != "" {
		t.Errorf("LastAnswer = %+v ok=%v, want the answer with no model", got, ok)
	}
}

// Resuming a stopped session without input must not rewind the card: the legacy answer it
// showed while stopped is still the answer while the session is idle, and is held back only
// while a turn is actually running.
func TestLastAnswerSurvivesAResumeWithoutInput(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-resume")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u0"))
	_ = st.Append(agentMsg("f0", "previous answer", msp.MessagePhaseFinalAnswer, "2026-11-30T09:00:00Z"))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("p", "legacy answer", "", "2026-11-30T10:00:00Z"))
	say := func(alive bool) string {
		a, ok := (agentImpl{}).LastAnswer(m, alive)
		if !ok {
			t.Fatal("not ok")
		}
		return a.Say
	}
	if got := say(false); got != "legacy answer" {
		t.Fatalf("stopped: %q", got)
	}
	if got := say(true); got != "legacy answer" {
		t.Errorf("resumed and idle: %q, want the same answer (no rewind)", got)
	}
	agents.MarkTurnStart(slotSid(m))
	if got := say(true); got != "previous answer" {
		t.Errorf("a turn is running: %q, want the previous answer until it completes", got)
	}
}

// The cache follows the file, not just its size and timestamp, and a store that goes missing
// is a failed read unless it was deleted on purpose.
func TestLastAnswerCacheFollowsTheFileAndForgetsAReset(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-replace")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("f1", "AAAA", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	read := func() (string, bool) {
		a, ok := (agentImpl{}).LastAnswer(m, false)
		return a.Say, ok
	}
	if say, ok := read(); !ok || say != "AAAA" {
		t.Fatalf("first read = %q %v", say, ok)
	}
	// Replace the store with another file of identical length and mtime.
	fi, _ := os.Stat(st.Path())
	body, _ := os.ReadFile(st.Path())
	other := []byte(strings.ReplaceAll(string(body), "AAAA", "BBBB"))
	tmp := st.Path() + ".new"
	if err := os.WriteFile(tmp, other, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(tmp, fi.ModTime(), fi.ModTime())
	if err := os.Rename(tmp, st.Path()); err != nil {
		t.Fatal(err)
	}
	if say, ok := read(); !ok || say != "BBBB" {
		t.Errorf("after a same-size, same-mtime replacement: %q %v, want BBBB", say, ok)
	}
	// A known store that vanishes (a replace in progress) is a failed read, so the card is kept.
	if err := os.Remove(st.Path()); err != nil {
		t.Fatal(err)
	}
	if _, ok := read(); ok {
		t.Error("a known store went missing: want a failed read, got ok")
	}
	// A deliberate reset forgets it: an empty store is then a plain empty answer.
	st.Remove()
	if say, ok := read(); !ok || say != "" {
		t.Errorf("after Remove: %q %v, want an empty successful read", say, ok)
	}
}

func TestLastAnswerCacheIsBounded(t *testing.T) {
	newStore(t)
	for i := 0; i < answerCacheMax+40; i++ {
		m := metaFor(t, "muse-bound")
		m.Name += string(rune('a'+i%26)) + string(rune('a'+i/26))
		st := openStore(slotSid(m))
		_ = st.Append(userMsg("u"))
		_, _ = (agentImpl{}).LastAnswer(m, false)
	}
	answerCacheMu.Lock()
	n := len(answerCache)
	answerCacheMu.Unlock()
	if n > answerCacheMax {
		t.Errorf("cache holds %d entries, want at most %d", n, answerCacheMax)
	}
}

// A delegation that a child made (to a grandchild) rides the same stream and says nothing
// about the parent's turn; the parent's own delegation does.
func TestLastAnswerOnlyTheParentsDelegationEndsTheSentenceBeforeIt(t *testing.T) {
	base := []msp.Item{userMsg("u0"), agentMsg("f0", "previous answer", msp.MessagePhaseFinalAnswer, "2026-11-30T09:00:00Z"), userMsg("u1"), agentMsg("p", "asking a child", "", "2026-11-30T10:00:00Z")}
	parents := item(msp.ItemKindSubagent, "d1", 1)
	parents.ChildSessionID = sp("child-1")
	parents.SubagentID = sp("child-1")
	grand := item(msp.ItemKindSubagent, "d2", 1)
	grand.ChildSessionID = sp("grand-1")
	grand.SubagentID = sp("grand-1")
	grand.ParentSubagentID = sp("child-1")

	got := lastAnswerOf(append(append([]msp.Item{}, base...), parents, userMsg("u2")), nil, false).Say
	if got != "previous answer" {
		t.Errorf("with the parent's delegation: %q, want the previous answer", got)
	}
	got = lastAnswerOf(append(append([]msp.Item{}, base...), grand, userMsg("u2")), nil, false).Say
	if got != "asking a child" {
		t.Errorf("with only a child's delegation: %q, want the parent's own answer", got)
	}
}

// A fork keeps the source's first model stamp (an unstamped answer stays unstamped) while the
// mirror's badge model is kept too, for both a full and a positioned fork.
func TestForkKeepsAnAnswersFirstModelStamp(t *testing.T) {
	newStore(t)
	src := metaFor(t, "muse-fork-src")
	st := openStore(slotSid(src))
	a := agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z")
	a.TurnID = sp("t1")
	u := userMsg("u1")
	u.TurnID = sp("t1")
	if err := st.appendRecord(record{Item: u}); err != nil {
		t.Fatal(err)
	}
	if err := st.appendRecord(record{Item: a}); err != nil {
		t.Fatal(err)
	}
	a.Revision = 2
	if err := st.appendRecord(record{Item: a, Model: "model-b"}); err != nil {
		t.Fatal(err)
	}
	for _, cut := range []string{"", "t1"} {
		fork := metaFor(t, "muse-fork-dst"+cut)
		if err := st.ForkAt(slotSid(fork), cut); err != nil {
			t.Fatal(err)
		}
		got, ok := (agentImpl{}).LastAnswer(fork, false)
		if !ok || got.Say != "answer" || got.Model != "" {
			t.Errorf("cut %q: fork answer = %+v ok=%v, want the answer with no model", cut, got, ok)
		}
		// One line per item: a second line would write a tool output twice and a full disk could
		// cut the copy short between the two.
		raw, _ := os.ReadFile(openStore(slotSid(fork)).Path())
		const wantLines = 2
		if n := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1; n != wantLines {
			t.Errorf("cut %q: fork has %d lines, want %d (one per item)", cut, n, wantLines)
		}
		td, _ := agentImpl{}.Transcript(fork)
		var badge string
		for _, tn := range td.Turns {
			if tn.Role == "assistant" {
				badge = tn.Model
			}
		}
		if badge != "model-b" {
			t.Errorf("cut %q: the mirror's badge model = %q, want model-b kept", cut, badge)
		}
	}
}

// Usage the store carries is folded in the same pass (so the reader kind needs no Transcript()
// read), and the context reading never names a model: the answer's model is Answer.Model.
func TestLastAnswerCarriesUsageWithoutAContextModel(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-usage")
	st := openStore(slotSid(m))
	_ = st.AppendFrom(userMsg("u1"), "")
	a := agentMsg("f1", "answer", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z")
	a.Usage = &msp.TokenUsage{InputTokens: 120, OutputTokens: 30}
	_ = st.AppendFrom(a, "model-a")
	// A later tool-using turn on another model, with its own usage, must not name the answer's model.
	_ = st.AppendFrom(userMsg("u2"), "")
	tool := answerToolItem("t")
	tool.Usage = &msp.TokenUsage{InputTokens: 500, OutputTokens: 5}
	_ = st.AppendFrom(tool, "model-b")
	got, ok := (agentImpl{}).LastAnswer(m, false)
	if !ok || got.Model != "model-a" {
		t.Fatalf("answer = %+v ok=%v", got, ok)
	}
	if got.Ctx == nil || got.Ctx.Fresh != 500 || got.Ctx.Model != "" || len(got.Spends) != 2 {
		t.Errorf("ctx = %+v spends = %v, want the newest reply's fill with no model and two spends", got.Ctx, got.Spends)
	}
}

// The known/unknown distinction survives the cache evicting the entry, and a write that lands
// while the store is being parsed is not published.
func TestLastAnswerMissingAfterEvictionAndWriteDuringRead(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-evict")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	if a, ok := (agentImpl{}).LastAnswer(m, false); !ok || a.Say != "one" {
		t.Fatalf("first read = %+v %v", a, ok)
	}
	answerCacheMu.Lock()
	delete(answerCache, st.sid) // an eviction
	answerCacheMu.Unlock()
	_ = os.Remove(st.Path())
	if _, ok := (agentImpl{}).LastAnswer(m, false); ok {
		t.Error("a store that has spoken went missing after an eviction: want a failed read")
	}

	// A write between the parse and the validating stat is read again, not published stale.
	m2 := metaFor(t, "muse-race")
	st2 := openStore(slotSid(m2))
	_ = st2.Append(userMsg("u1"))
	_ = st2.Append(agentMsg("f1", "old", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	n := 0
	answerAfterRead = func() {
		n++
		if n == 1 {
			_ = st2.Append(userMsg("u2"))
			_ = st2.Append(agentMsg("f2", "new", msp.MessagePhaseFinalAnswer, "2026-11-30T10:01:00Z"))
		}
	}
	t.Cleanup(func() { answerAfterRead = func() {} })
	if a, ok := (agentImpl{}).LastAnswer(m2, false); !ok || a.Say != "new" {
		t.Errorf("read racing a write = %+v %v, want the read repeated and the new answer", a, ok)
	}
	// A store that never settles is a failed read, not a half-baked card.
	_ = st2.Append(userMsg("u3")) // moves the file, so the cache is not served
	answerAfterRead = func() { _ = st2.Append(userMsg("u" + time.Now().String())) }
	if _, ok := (agentImpl{}).LastAnswer(m2, false); ok {
		t.Error("a store that keeps moving was published")
	}
}

// The store disappearing between the reader's stat and its open is a failed read, not an empty
// conversation — even when it is back by the time the read is validated.
func TestLastAnswerOpenFailureAfterAStatIsAFailedRead(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-open")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	moved := st.Path() + ".away"
	answerBeforeOpen = func() { _ = os.Rename(st.Path(), moved) }
	// Back at the validating stat: the file is the same inode, size and mtime, so only the open
	// itself can tell the read went wrong.
	answerAfterRead = func() { _ = os.Rename(moved, st.Path()) }
	t.Cleanup(func() { answerBeforeOpen = func() {}; answerAfterRead = func() {} })
	if a, ok := (agentImpl{}).LastAnswer(m, false); ok {
		t.Errorf("a store that vanished at the open was published: %+v", a)
	}
	if _, err := os.Stat(moved); err == nil {
		_ = os.Rename(moved, st.Path())
	}
}

// Purging the session from the trash drops its cached answer and its "has spoken" mark.
func TestPurgeSlotForgetsTheAnswer(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-purge")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	_, _ = (agentImpl{}).LastAnswer(m, false)
	(agentImpl{}).PurgeSlot(m, nil)
	answerCacheMu.Lock()
	_, cached := answerCache[st.sid]
	_, spoke := answerSpoke[st.sid]
	answerCacheMu.Unlock()
	if cached || spoke {
		t.Errorf("after PurgeSlot: cached=%v spoke=%v, want both forgotten", cached, spoke)
	}
}

// A purge that lands while a read is parsing must not be undone by that read: the Muse log
// survives the purge, so the validating stat passes and the read would re-register the sid.
func TestPurgeDuringAReadIsNotUndone(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-purge-race")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	answerAfterRead = func() { (agentImpl{}).PurgeSlot(m, nil) }
	t.Cleanup(func() { answerAfterRead = func() {} })
	if a, ok := (agentImpl{}).LastAnswer(m, false); !ok || a.Say != "one" {
		t.Fatalf("the read that overlapped the purge = %+v %v, want its own answer", a, ok)
	}
	answerCacheMu.Lock()
	_, cached := answerCache[st.sid]
	_, spoke := answerSpoke[st.sid]
	answerCacheMu.Unlock()
	if cached || spoke {
		t.Errorf("after a purge during the read: cached=%v spoke=%v, want neither", cached, spoke)
	}
	// The next read, with no purge in flight, publishes as usual.
	answerAfterRead = func() {}
	_, _ = (agentImpl{}).LastAnswer(m, false)
	answerCacheMu.Lock()
	_, cached = answerCache[st.sid]
	answerCacheMu.Unlock()
	if !cached {
		t.Error("a read with no purge in flight was not cached")
	}
}

// A purge of one slot never costs another slot's read its "has spoken" mark, and a purge that
// lands before the read opens the store is caught too.
func TestPurgeIsPerSlotAndCoversTheWholeRead(t *testing.T) {
	newStore(t)
	a, b := metaFor(t, "muse-purge-a"), metaFor(t, "muse-purge-b")
	sa := openStore(slotSid(a))
	_ = sa.Append(userMsg("u1"))
	_ = sa.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	answerAfterRead = func() { (agentImpl{}).PurgeSlot(b, nil) }
	t.Cleanup(func() { answerAfterRead = func() {}; answerBeforeOpen = func() {} })
	if _, ok := (agentImpl{}).LastAnswer(a, false); !ok {
		t.Fatal("read failed")
	}
	answerCacheMu.Lock()
	_, spoke := answerSpoke[sa.sid]
	_, cached := answerCache[sa.sid]
	n := len(answerReads)
	answerCacheMu.Unlock()
	if !spoke || !cached {
		t.Errorf("another slot's purge cost this read its registration: spoke=%v cached=%v", spoke, cached)
	}
	if n != 0 {
		t.Errorf("%d read(s) left registered", n)
	}

	// The purge lands between the stat and the open, ahead of the parse.
	c := metaFor(t, "muse-purge-c")
	sc := openStore(slotSid(c))
	_ = sc.Append(userMsg("u1"))
	_ = sc.Append(agentMsg("f1", "one", msp.MessagePhaseFinalAnswer, "2026-11-30T10:00:00Z"))
	answerAfterRead = func() {}
	answerBeforeOpen = func() { (agentImpl{}).PurgeSlot(c, nil) }
	if _, ok := (agentImpl{}).LastAnswer(c, false); !ok {
		t.Fatal("read failed")
	}
	answerCacheMu.Lock()
	_, cached = answerCache[sc.sid]
	_, spoke = answerSpoke[sc.sid]
	answerCacheMu.Unlock()
	if cached || spoke {
		t.Errorf("a purge before the open was undone: cached=%v spoke=%v", cached, spoke)
	}
}

// A read that starts after a forget is not held back by the reads the forget marked.
func TestReadAfterAForgetIsNotMarked(t *testing.T) {
	newStore(t)
	const sid = "sid-forget-order"
	first := beginAnswerRead(sid)
	forgetAnswer(sid)
	second := beginAnswerRead(sid)
	if !first.forgotten || second.forgotten || first == second {
		t.Errorf("first.forgotten=%v second.forgotten=%v same=%v, want true false false", first.forgotten, second.forgotten, first == second)
	}
	endAnswerRead(sid, first)
	endAnswerRead(sid, second)
	answerCacheMu.Lock()
	n := len(answerReads)
	answerCacheMu.Unlock()
	if n != 0 {
		t.Errorf("%d read group(s) left registered", n)
	}
}
