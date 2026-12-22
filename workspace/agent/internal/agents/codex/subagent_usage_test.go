package codex

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Shapes measured on codex-cli 0.179.0: a subagent's first line names its parent under
// source.subagent.thread_spawn, and its rollout opens with a copy of the parent's history that
// ends at subagent_history_start_ordinal.
const (
	subParent = "01a293bc-fb88-7a30-a415-90fbfa2b8200"
	subChild  = "01a293be-8bb4-7df2-b3bf-83d094fbadd7"
	subGrand  = "01a293c0-0000-7000-8000-000000000001"
	subOther  = "01a293c1-0000-7000-8000-000000000002"
)

func metaLine(id, source string, start int) []byte {
	s := `{"timestamp":"2026-12-20T13:57:48.135Z","type":"session_meta","payload":{"id":"` + id + `","source":` + source
	if start > 0 {
		s += `,"subagent_history_start_ordinal":` + strconv.Itoa(start)
	}
	return []byte(s + `}}`)
}

func spawnSource(parent string) string {
	return `{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `","depth":1,"agent_path":"/root/x","agent_nickname":"Anscombe","agent_role":null}}}`
}

func assistantSays(at, text string) []byte {
	return []byte(`{"timestamp":"` + at + `","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}}`)
}

func spawnCall(at string) []byte {
	return []byte(`{"timestamp":"` + at + `","type":"response_item","payload":{"type":"function_call","name":"spawn_agent","call_id":"c1","arguments":"{\"task_name\":\"x\",\"message\":\"go\"}"}}`)
}

func tokens(at string, in, cached, out int) []byte {
	return []byte(`{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":` + strconv.Itoa(in) + `,"cached_input_tokens":` + strconv.Itoa(cached) + `,"output_tokens":` + strconv.Itoa(out) + `}}}}`)
}

// putSubRollout writes a rollout where codex does, in the date directory of its name.
func putSubRollout(t *testing.T, stamp, id string, lines ...[]byte) string {
	t.Helper()
	return putSubRolloutIn(t, "2026/12/20", stamp, id, lines...)
}

func putSubRolloutIn(t *testing.T, day, stamp, id string, lines ...[]byte) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", filepath.FromSlash(day))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-"+stamp+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(func() []string {
		var out []string
		for _, ln := range lines {
			out = append(out, string(ln))
		}
		return append(out, "")
	}(), "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func subagentFixture(t *testing.T, parentSpawns bool) session.Meta {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	spawnMetas.Range(func(k, _ any) bool { spawnMetas.Delete(k); return true })
	m := session.Meta{Name: "cx-sub", Dir: t.TempDir(), Kind: session.KindCodex}
	parent := [][]byte{
		metaLine(subParent, `"vscode"`, 0),
		taskStarted("2026-12-20T13:56:05.900Z", "t1"),
		userSays("2026-12-20T13:56:06.000Z", "go"),
	}
	if parentSpawns {
		parent = append(parent, spawnCall("2026-12-20T13:56:07.000Z"))
	}
	parent = append(parent,
		assistantSays("2026-12-20T13:56:08.000Z", "done"),
		tokens("2026-12-20T13:56:09.000Z", 1000, 400, 20))
	writeSlotRollout(t, m, subParent, parent...)
	// writeSlotRollout names the file with a fixed 2026-09-30 stamp; the children below are later.
	return m
}

// forkedChildLines is a child that opens with three lines of its parent's history (the ordinal
// that says so is 4: the session_meta and those three) and then spends 500/100 tokens of its own.
func forkedChildLines(start int) [][]byte {
	return [][]byte{
		metaLine(subChild, spawnSource(subParent), start),
		taskStarted("2026-12-20T13:57:48.136Z", "p1"),
		assistantSays("2026-12-20T13:57:48.137Z", "copied from the parent"),
		tokens("2026-12-20T13:57:48.138Z", 5000, 0, 500), // a copy of the parent's usage: not the child's
		taskStarted("2026-12-20T13:57:48.180Z", "c1"),
		userSays("2026-12-20T13:57:49.000Z", "summarize"),
		assistantSays("2026-12-20T13:57:50.000Z", "summary"),
		tokens("2026-12-20T13:57:51.000Z", 300, 100, 40),
		assistantSays("2026-12-20T13:57:52.000Z", "more"),
		tokens("2026-12-20T13:57:53.000Z", 500, 200, 60),
	}
}

func writeSubagents(t *testing.T) (child, grand string) {
	t.Helper()
	child = putSubRollout(t, "2026-12-20T22-57-48", subChild, forkedChildLines(4)...)
	grand = putSubRollout(t, "2026-12-20T22-58-30", subGrand,
		metaLine(subGrand, spawnSource(subChild), 0),
		assistantSays("2026-12-20T13:58:31.000Z", "grandchild"),
		tokens("2026-12-20T13:58:32.000Z", 70, 0, 7),
	)
	// Named as a child of this session but created before it: a child never predates its parent,
	// so the file is not opened, let alone counted.
	putSubRollout(t, "2026-09-01T00-00-00", "01a293c3-0000-7000-8000-000000000004",
		metaLine("01a293c3-0000-7000-8000-000000000004", spawnSource(subParent), 0),
		assistantSays("2026-09-01T00:00:01.000Z", "too old"),
		tokens("2026-09-01T00:00:02.000Z", 7777, 0, 777),
	)
	// A subagent of someone else, and a top-level thread: neither belongs to this session.
	putSubRollout(t, "2026-12-20T22-58-40", subOther,
		metaLine(subOther, spawnSource("01a293c9-0000-7000-8000-00000000ffff"), 0),
		assistantSays("2026-12-20T13:58:41.000Z", "stranger"),
		tokens("2026-12-20T13:58:42.000Z", 9999, 0, 999),
	)
	putSubRollout(t, "2026-12-20T22-58-50", "01a293c2-0000-7000-8000-000000000003",
		metaLine("01a293c2-0000-7000-8000-000000000003", `"vscode"`, 0),
		assistantSays("2026-12-20T13:58:51.000Z", "top level"),
		tokens("2026-12-20T13:58:52.000Z", 8888, 0, 888),
	)
	return child, grand
}

// The parent's total never includes a child's, so SubagentLogs has to find the child and its own
// children by the parent id in their first line, and nothing else.
func TestSubagentLogsFindsDescendantsOnly(t *testing.T) {
	m := subagentFixture(t, true)
	child, grand := writeSubagents(t)

	got := agentImpl{}.SubagentLogs(m)
	want := [][]string{{child}, {grand}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("SubagentLogs = %v, want %v", got, want)
	}
	if id := (agentImpl{}).SubagentID(got[0]); id != subChild {
		t.Fatalf("SubagentID = %q, want the thread id %q", id, subChild)
	}
}

// A session that never called spawn_agent has no subagents to find, whatever else is on disk.
func TestSubagentLogsSkipsASessionThatNeverSpawned(t *testing.T) {
	m := subagentFixture(t, false)
	writeSubagents(t)
	if got := (agentImpl{}).SubagentLogs(m); got != nil {
		t.Fatalf("SubagentLogs = %v, want none for a session that never spawned", got)
	}
}

// Every turn comes back as a sidechain turn carrying the child's own usage; the copy of the
// parent's history at the head of the file carries none.
func TestSubagentTurnsCountOnlyTheChildsOwnUsage(t *testing.T) {
	subagentFixture(t, true)
	child, grand := writeSubagents(t)

	turns, err := agentImpl{}.SubagentTurns([]string{child})
	if err != nil {
		t.Fatal(err)
	}
	var in, out, read int
	for _, tn := range turns {
		if !tn.Sidechain {
			t.Fatalf("turn %d is not marked Sidechain", tn.Idx)
		}
		in, out, read = in+tn.InTok, out+tn.OutTok, read+tn.CacheRead
	}
	// fresh input = input - cached: (300-100) + (500-200); the 5000/500 copy is dropped.
	if in != 500 || out != 100 || read != 300 {
		t.Fatalf("child usage in=%d out=%d cacheRead=%d, want 500/100/300", in, out, read)
	}

	gturns, err := agentImpl{}.SubagentTurns([]string{grand})
	if err != nil || len(gturns) == 0 || gturns[len(gturns)-1].InTok != 70 {
		t.Fatalf("grandchild turns = %+v, err %v", gturns, err)
	}
}

// A rollout whose first line is still being written is not remembered as "not a subagent".
func TestReadSpawnMetaWaitsForTheWholeFirstLine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	spawnMetas.Range(func(k, _ any) bool { spawnMetas.Delete(k); return true })
	p := putSubRollout(t, "2026-12-20T22-59-00", subChild)
	if err := os.WriteFile(p, metaLine(subChild, spawnSource(subParent), 0)[:40], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readSpawnMeta(p); ok {
		t.Fatal("a half-written first line was accepted")
	}
	if err := os.WriteFile(p, append(metaLine(subChild, spawnSource(subParent), 0), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	meta, ok := readSpawnMeta(p)
	if !ok || meta.parent != subParent {
		t.Fatalf("meta = %+v ok=%t after the line was completed", meta, ok)
	}
}

func idsOf(turns []transcript.Turn) map[string]int {
	out := map[string]int{}
	for _, tn := range turns {
		if tn.Role == "assistant" {
			out[tn.AnchorID]++
		}
	}
	return out
}

// Turns of one task must not share an id: the ledger reads a repeated id as one turn that grew,
// and a compaction inside a task splits its rows.
func TestSubagentTurnsHaveIdsOfTheirOwn(t *testing.T) {
	subagentFixture(t, true)
	child := putSubRollout(t, "2026-12-20T22-57-48", subChild,
		metaLine(subChild, spawnSource(subParent), 0),
		taskStarted("2026-12-20T13:57:48.180Z", "c1"),
		assistantSays("2026-12-20T13:57:50.000Z", "before"),
		tokens("2026-12-20T13:57:51.000Z", 100, 0, 40),
		[]byte(`{"timestamp":"2026-12-20T13:57:52.000Z","type":"compacted","payload":{"message":"summary"}}`),
		assistantSays("2026-12-20T13:57:53.000Z", "after"),
		tokens("2026-12-20T13:57:54.000Z", 120, 0, 60),
	)
	turns, err := agentImpl{}.SubagentTurns([]string{child})
	if err != nil {
		t.Fatal(err)
	}
	ids := idsOf(turns)
	if len(ids) != 2 {
		t.Fatalf("assistant turn ids = %v, want two distinct ones", ids)
	}
	for id, n := range ids {
		if id == "" || n != 1 {
			t.Fatalf("assistant turn id %q used %d times", id, n)
		}
	}
}

// The copy of the parent's history is neither counted as turns nor lent to a usage event.
func TestSubagentTurnsLeaveTheCopiedHistoryOut(t *testing.T) {
	subagentFixture(t, true)
	child, _ := writeSubagents(t)
	turns, err := agentImpl{}.SubagentTurns([]string{child})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tn := range turns {
		if tn.Role == "assistant" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("child has %d assistant turns, want its own 2 and not the copied one", n)
	}
	if _, err := (agentImpl{}).SubagentTurns([]string{child + ".gone"}); err == nil {
		t.Fatal("an unreadable rollout was reported as read")
	}
}

// A file name's local time can step back (daylight saving, a clock correction): the parent id
// decides, not the order of the names.
func TestSubagentLogsToleratesAClockThatSteppedBack(t *testing.T) {
	m := subagentFixture(t, true)
	early := putSubRollout(t, "2026-09-30T01-05-00", subChild,
		metaLine(subChild, spawnSource(subParent), 0),
		assistantSays("2026-09-30T01:05:01.000Z", "x"),
		tokens("2026-09-30T01:05:02.000Z", 10, 0, 1),
	)
	got := agentImpl{}.SubagentLogs(m)
	if len(got) != 1 || got[0][0] != early {
		t.Fatalf("SubagentLogs = %v, want the child named 18 minutes before its parent", got)
	}
}

// A new subagent appears as an append to its parent's rollout, which ends the memoized answer
// even inside the TTL: the settle at deletion must see a child that started a moment ago.
func TestSubagentLogsSeesAChildThatStartedWithinTheTTL(t *testing.T) {
	m := subagentFixture(t, true)
	child, _ := writeSubagents(t)
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 2 {
		t.Fatalf("first sweep = %v", got)
	}
	late := putSubRollout(t, "2026-12-20T22-59-10", "01a293c4-0000-7000-8000-000000000005",
		metaLine("01a293c4-0000-7000-8000-000000000005", spawnSource(subParent), 0),
		assistantSays("2026-12-20T13:59:11.000Z", "late"),
		tokens("2026-12-20T13:59:12.000Z", 10, 0, 1),
	)
	f, err := os.OpenFile(rolloutPath(subParent), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write(append(assistantSays("2026-12-20T13:59:13.000Z", "spawned another"), '\n'))
	f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	got := agentImpl{}.SubagentLogs(m)
	if len(got) != 3 || !slices.ContainsFunc(got, func(g []string) bool { return g[0] == late }) || got[0][0] != child {
		t.Fatalf("second sweep = %v, want the late child too", got)
	}
}

// A named pipe nobody writes to would block the open for good; it is not a rollout.
func TestSubagentLogsIgnoresSpecialFiles(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	fifo := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "20",
		"rollout-2026-12-20T22-59-30-01a293c5-0000-7000-8000-000000000006.jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no named pipes here:", err)
	}
	done := make(chan [][]string, 1)
	go func() { done <- agentImpl{}.SubagentLogs(m) }()
	select {
	case got := <-done:
		if len(got) != 2 {
			t.Fatalf("SubagentLogs = %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SubagentLogs blocked on a named pipe")
	}
}

// Two files for one thread are one agent: SubagentLogs returns them as one group, oldest name
// first, and SubagentTurns counts what they share once.
func TestSubagentLogsGroupsTheCopiesOfAThread(t *testing.T) {
	m := subagentFixture(t, true)
	meta := metaLine(subChild, spawnSource(subParent), 0)
	say := assistantSays("2026-12-20T13:57:48.000Z", "a")
	first := tokens("2026-12-20T13:57:49.000Z", 10, 0, 1)
	old := putSubRollout(t, "2026-12-20T22-57-47", subChild, meta, say, first)
	newer := putSubRollout(t, "2026-12-20T22-57-48", subChild, meta, say, first,
		assistantSays("2026-12-20T13:57:50.000Z", "b"), tokens("2026-12-20T13:57:51.000Z", 20, 0, 2))
	got := agentImpl{}.SubagentLogs(m)
	if len(got) != 1 || !slices.Equal(got[0], []string{old, newer}) {
		t.Fatalf("SubagentLogs = %v, want one group of both copies, oldest first", got)
	}
	if id := (agentImpl{}).SubagentID(got[0]); id != subChild {
		t.Fatalf("SubagentID = %q", id)
	}

	turns, err := agentImpl{}.SubagentTurns(got[0])
	if err != nil {
		t.Fatal(err)
	}
	var in, out int
	for _, tn := range turns {
		in, out = in+tn.InTok, out+tn.OutTok
	}
	if in != 30 || out != 3 { // 10/1 once, not twice, and 20/2
		t.Fatalf("usage of the grouped copies in=%d out=%d, want 30/3", in, out)
	}
	one, err := agentImpl{}.SubagentTurns([]string{newer})
	if err != nil || len(one) != len(turns) {
		t.Fatalf("the longer copy alone = %d turns (err %v), the group = %d", len(one), err, len(turns))
	}
}

// A line appended to a copy other than the newest, or a restore that keeps size and mtime, ends
// the memoized answer even inside the TTL.
func TestSubagentLogsMemoSeesAChangeInAnyCopy(t *testing.T) {
	m := subagentFixture(t, true)
	meta := metaLine(subChild, spawnSource(subParent), 0)
	old := putSubRollout(t, "2026-12-20T22-57-47", subChild, meta, assistantSays("2026-12-20T13:57:48.000Z", "a"))
	putSubRollout(t, "2026-12-20T22-57-48", subChild, meta, assistantSays("2026-12-20T13:57:48.000Z", "a"))
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 1 || len(got[0]) != 2 {
		t.Fatalf("first sweep = %v", got)
	}
	// Removing the older copy changes nothing the parent can see; only its own stamp says so.
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 1 || len(got[0]) != 1 {
		t.Fatalf("after the older copy went = %v, want one file", got)
	}
}

// The restore of a child's first line that keeps size and mtime ends the memo too.
func TestSubagentLogsMemoSeesARestoreThatKeptTheOldMtime(t *testing.T) {
	m := subagentFixture(t, true)
	p := putSubRollout(t, "2026-12-20T22-57-48", subChild, paddedMeta(subChild, subParent, 0))
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 1 {
		t.Fatalf("first sweep = %v", got)
	}
	fi, _ := os.Stat(p)
	time.Sleep(20 * time.Millisecond)
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write(append(paddedMeta(subChild, subOther, 0), '\n'))
	f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	for i := 0; ; i++ {
		if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
			t.Fatal(err)
		}
		if now, _ := os.Stat(p); changeTimeOf(now) != changeTimeOf(fi) {
			break
		}
		if i == 100 {
			t.Fatal("the change time never moved")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 0 {
		t.Fatalf("SubagentLogs = %v after the child was restored as someone else's", got)
	}
}

// What SubagentLogs returns is the caller's: editing it does not change the next answer.
func TestSubagentLogsReturnsACopyOfTheMemo(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	first := (agentImpl{}).SubagentLogs(m)
	want := first[0][0]
	first[0][0] = "scribbled"
	first[1] = nil
	again := (agentImpl{}).SubagentLogs(m)
	if len(again) != 2 || again[0][0] != want {
		t.Fatalf("SubagentLogs = %v after the caller edited its answer", again)
	}
}

// When the sweep cannot be kept (a directory cannot be read), readers that waited for it sweep for
// themselves and none is left hanging.
func TestSubagentLogsWaitersSweepAloneWhenNothingWasMemoized(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	orig := listDir
	t.Cleanup(func() { listDir = orig })
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	listDir = func(dir string) ([]os.DirEntry, error) {
		if dir == root {
			once.Do(func() { close(entered); <-release })
			return nil, syscall.EIO
		}
		return orig(dir)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); agentImpl{}.SubagentLogs(m) }()
		if i == 0 {
			<-entered
		}
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a reader was left waiting")
	}
}

// A copy that cannot be read does not hide the others.
func TestSubagentTurnsKeepTheReadableCopies(t *testing.T) {
	subagentFixture(t, true)
	meta := metaLine(subChild, spawnSource(subParent), 0)
	good := putSubRollout(t, "2026-12-20T22-57-48", subChild, meta,
		assistantSays("2026-12-20T13:57:48.000Z", "a"), tokens("2026-12-20T13:57:49.000Z", 10, 0, 1))
	gone := filepath.Join(filepath.Dir(good), "rollout-2026-12-20T22-57-47-"+subChild+".jsonl")
	turns, err := agentImpl{}.SubagentTurns([]string{gone, good})
	if err == nil {
		t.Fatal("a missing copy was not reported")
	}
	if len(turns) == 0 || turns[len(turns)-1].InTok != 10 {
		t.Fatalf("turns = %+v, want the readable copy's", turns)
	}
}

func TestMergeChildCopies(t *testing.T) {
	a := []byte(`{"timestamp":"2026-12-20T13:00:01.000Z","n":"a"}`)
	b := []byte(`{"timestamp":"2026-12-20T13:00:02.000Z","n":"b"}`)
	c := []byte(`{"timestamp":"2026-12-20T13:00:03.000Z","n":"c"}`)
	str := func(ls [][]byte) string {
		var out []string
		for _, l := range ls {
			out = append(out, string(l[len(l)-3]))
		}
		return strings.Join(out, ",")
	}
	// A line a copy repeats on its own is not a common event; only what an earlier copy had is.
	if got := str(mergeChildCopies([][][]byte{{a, b, b}, {a, b, c}})); got != `a,b,b,c` {
		t.Fatalf("merged %s", got)
	}
	// Lines are put in the order of their time, whichever copy they came from.
	if got := str(mergeChildCopies([][][]byte{{a, c}, {a, b, c}})); got != `a,b,c` {
		t.Fatalf("merged %s", got)
	}
	if got := mergeChildCopies([][][]byte{{a, b}}); len(got) != 2 {
		t.Fatalf("a single copy is returned as it is, got %d lines", len(got))
	}
}

// A day directory that vanishes between the listing of its parent and its own read is not an empty
// day: the sweep lists again instead of memoizing a short answer.
func TestSubagentLogsListAgainWhenADayDirectoryVanishes(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	orig := listDir
	t.Cleanup(func() { listDir = orig })
	gone := 2 // the first listing and the one that checks it both meet the missing directory
	listDir = func(dir string) ([]os.DirEntry, error) {
		if gone > 0 && strings.HasSuffix(filepath.ToSlash(dir), "/2026/12/20") {
			gone--
			return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.ENOENT}
		}
		return orig(dir)
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 2 {
		t.Fatalf("SubagentLogs = %v, want both children after the re-list", got)
	}
}

// With no sessions directory at all there is nothing to find, and that is a complete answer.
func TestListRolloutsOfAMissingRootIsComplete(t *testing.T) {
	all, ok := listRollouts(filepath.Join(t.TempDir(), "nope"), time.Time{})
	if len(all) != 0 || !ok {
		t.Fatalf("listRollouts = %v ok=%t", all, ok)
	}
}

// Readers of one parent that find the memo stale share a sweep.
func TestSubagentLogsShareOneSweepAmongConcurrentReaders(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	orig := listDir
	t.Cleanup(func() { listDir = orig })
	var rootReads atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	listDir = func(dir string) ([]os.DirEntry, error) {
		if dir == root && rootReads.Add(1) == 1 {
			close(entered)
			<-release // hold the first sweep while the others arrive
		}
		return orig(dir)
	}
	const readers = 6
	var wg sync.WaitGroup
	results := make([][][]string, readers)
	run := func(i int) {
		defer wg.Done()
		results[i] = agentImpl{}.SubagentLogs(m)
	}
	wg.Add(1)
	go run(0)
	<-entered
	for i := 1; i < readers; i++ {
		wg.Add(1)
		go run(i)
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	for i, got := range results {
		if len(got) != 2 {
			t.Fatalf("reader %d got %v", i, got)
		}
	}
	// One sweep lists the root twice (the listing and its check); a second sweep would make four.
	if n := rootReads.Load(); n != 2 {
		t.Fatalf("the root was listed %d times, want 2 (one sweep)", n)
	}
}

// A memo nobody can be served from any more is dropped when the next one is stored, and a first
// line no sweep has asked for in an hour is forgotten.
func TestSweepBookkeepingIsTrimmed(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	childSweepsMu.Lock()
	childSweeps["stale-key"] = childSweep{at: time.Now().Add(-time.Hour)}
	childSweepsMu.Unlock()
	spawnMetas.Store("/gone/rollout-x.jsonl", spawnEntry{used: time.Now().Add(-2 * spawnMetaIdle)})
	spawnMetas.Store("/kept/rollout-y.jsonl", spawnEntry{used: time.Now()})
	spawnMetasPrunedAt.Store(0)
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 2 {
		t.Fatalf("SubagentLogs = %v", got)
	}
	childSweepsMu.Lock()
	_, stale := childSweeps["stale-key"]
	childSweepsMu.Unlock()
	if stale {
		t.Fatal("an expired sweep was kept")
	}
	if _, ok := spawnMetas.Load("/gone/rollout-x.jsonl"); ok {
		t.Fatal("a first line unused for an hour was kept")
	}
	if _, ok := spawnMetas.Load("/kept/rollout-y.jsonl"); !ok {
		t.Fatal("a recently used first line was dropped")
	}
	spawnMetas.Delete("/kept/rollout-y.jsonl")
}

// A file restored over a path is a different file: its first line is read again.
func TestReadSpawnMetaReadsAReplacedFileAgain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	spawnMetas.Range(func(k, _ any) bool { spawnMetas.Delete(k); return true })
	p := putSubRollout(t, "2026-12-20T22-59-00", subChild, metaLine(subChild, spawnSource(subParent), 0))
	if meta, ok := readSpawnMeta(p); !ok || meta.parent != subParent || meta.start != 0 {
		t.Fatalf("first read = %+v ok=%t", meta, ok)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	putSubRollout(t, "2026-12-20T22-59-00", subChild, metaLine(subChild, spawnSource(subOther), 3))
	if meta, ok := readSpawnMeta(p); !ok || meta.parent != subOther || meta.start != 3 {
		t.Fatalf("after the file was replaced: %+v ok=%t, want the new parent", meta, ok)
	}
}

// The parent is read through the chat's shared parse, which persists a view_image result as it
// folds the line in. When the usage read is the first to see the new lines, it must do it too.
func TestSubagentLogsPersistsTheParentsViewImages(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	agentImpl{}.SubagentLogs(m)
	f, err := os.OpenFile(rolloutPath(subParent), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write([]byte(`{"timestamp":"2026-12-20T13:59:00.000Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"call_view9","input":"const r = await tools.view_image({path:\"/tmp/a.png\"});\nimage(r.image_url);"}}` + "\n" +
		`{"timestamp":"2026-12-20T13:59:01.000Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_view9","output":[{"type":"input_text","text":"ok"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}}` + "\n"))
	f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	agentImpl{}.SubagentLogs(m) // the first reader of the appended lines
	img := filepath.Join(os.Getenv("HOME"), ".cache", "agent-fleet", "codex-view-image", session.UUID(m.Dir, m.Name), "call_view9-0.png")
	if _, err := os.Stat(img); err != nil {
		t.Fatalf("the screenshot was not persisted by the first reader: %v", err)
	}
}

// paddedMeta is a session_meta whose source and ordinal come after a long field, as codex's
// base_instructions put them, so no fixed-size head of the line tells two versions apart.
func paddedMeta(id, parent string, start int) []byte {
	return []byte(`{"type":"session_meta","payload":{"id":"` + id + `","base_instructions":"` + strings.Repeat("x", 600) +
		`","source":` + spawnSource(parent) + `,"subagent_history_start_ordinal":` + strconv.Itoa(start) + `}}`)
}

// A restore over the same path that changes only what comes after a long field is read again, even
// when the file is the same size and keeps its inode.
func TestReadSpawnMetaReadsAChangeBeyondTheHead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	spawnMetas.Range(func(k, _ any) bool { spawnMetas.Delete(k); return true })
	p := putSubRollout(t, "2026-12-20T22-59-00", subChild, paddedMeta(subChild, subParent, 3))
	if meta, ok := readSpawnMeta(p); !ok || meta.parent != subParent || meta.start != 3 {
		t.Fatalf("first read = %+v ok=%t", meta, ok)
	}
	fi, _ := os.Stat(p)
	body := append(paddedMeta(subChild, subOther, 5), '\n')
	f, err := os.OpenFile(p, os.O_WRONLY, 0) // in place: the inode stays and the size does not change
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write(body)
	f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	later := fi.ModTime().Add(time.Second) // a restore stamps its own time
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if meta, ok := readSpawnMeta(p); !ok || meta.parent != subOther || meta.start != 5 {
		t.Fatalf("after the in-place restore: %+v ok=%t, want the new parent and ordinal", meta, ok)
	}
}

func changeTimeOf(fi os.FileInfo) syscall.Timespec {
	return fi.Sys().(*syscall.Stat_t).Ctim
}

// An in-place restore of the same size that puts the old mtime back (cp -p, rsync -t) still moves
// the change time, so the remembered first line is not served for it.
func TestReadSpawnMetaReadsARestoreThatKeptTheOldMtime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	spawnMetas.Range(func(k, _ any) bool { spawnMetas.Delete(k); return true })
	p := putSubRollout(t, "2026-12-20T22-59-00", subChild, paddedMeta(subChild, subParent, 3))
	if meta, ok := readSpawnMeta(p); !ok || meta.parent != subParent {
		t.Fatalf("first read = %+v ok=%t", meta, ok)
	}
	fi, _ := os.Stat(p)
	time.Sleep(20 * time.Millisecond) // the kernel's change time ticks coarsely
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write(append(paddedMeta(subChild, subOther, 5), '\n'))
	f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	// Chtimes moves the change time too; on a filesystem that ticks coarsely it may land on the
	// tick the file had before, so go again until it differs.
	for i := 0; ; i++ {
		if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
			t.Fatal(err)
		}
		if now, _ := os.Stat(p); changeTimeOf(now) != changeTimeOf(fi) {
			break
		}
		if i == 100 {
			t.Fatal("the change time never moved")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if now, _ := os.Stat(p); now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) || !os.SameFile(now, fi) {
		t.Fatalf("the restore changed more than the content: %v -> %v", fi, now)
	}
	if meta, ok := readSpawnMeta(p); !ok || meta.parent != subOther || meta.start != 5 {
		t.Fatalf("after the restore: %+v ok=%t, want the new parent and ordinal", meta, ok)
	}
}

// What cannot be read as a session_meta first line is an error, not a child with no boundary.
func TestSubagentTurnsRefuseAFileWithoutItsFirstLine(t *testing.T) {
	subagentFixture(t, true)
	p := putSubRollout(t, "2026-12-20T22-57-48", subChild,
		assistantSays("2026-12-20T13:57:50.000Z", "no meta"), tokens("2026-12-20T13:57:51.000Z", 500, 0, 50))
	if turns, err := (agentImpl{}).SubagentTurns([]string{p}); err == nil {
		t.Fatalf("a rollout without a session_meta was read as %d turns", len(turns))
	}
}

// A path that was listed as a rollout and is a named pipe when the body is read does not hold the
// usage read.
func TestSubagentTurnsDoNotWaitOnANamedPipe(t *testing.T) {
	subagentFixture(t, true)
	fifo := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(fifo, 0o755); err != nil {
		t.Fatal(err)
	}
	fifo = filepath.Join(fifo, "rollout-2026-12-20T22-57-48-"+subChild+".jsonl")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no named pipes here:", err)
	}
	done := make(chan error, 1)
	go func() { _, err := agentImpl{}.SubagentTurns([]string{fifo}); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a named pipe was read as a rollout")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SubagentTurns blocked on a named pipe")
	}
}

// A subagent created after the day's listing was taken but before the parent's stamp is not lost:
// the sweep sees the listing change and goes again, so what is memoized has the child.
func TestSubagentLogsAreNotMemoizedFromAStaleListing(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	orig := listDir
	t.Cleanup(func() { listDir = orig })
	var late string
	listDir = func(dir string) ([]os.DirEntry, error) {
		out, err := orig(dir)
		// The children's day has just been listed; now a child appears and the parent notes it.
		if late == "" && strings.HasSuffix(filepath.ToSlash(dir), "/2026/12/20") {
			late = putSubRollout(t, "2026-12-20T22-59-10", "01a293c4-0000-7000-8000-000000000005",
				metaLine("01a293c4-0000-7000-8000-000000000005", spawnSource(subParent), 0),
				assistantSays("2026-12-20T13:59:11.000Z", "late"), tokens("2026-12-20T13:59:12.000Z", 10, 0, 1))
			f, ferr := os.OpenFile(rolloutPath(subParent), os.O_APPEND|os.O_WRONLY, 0)
			if ferr == nil {
				f.Write(append(assistantSays("2026-12-20T13:59:13.000Z", "spawned another"), '\n'))
				f.Close()
			}
		}
		return out, err
	}
	got := agentImpl{}.SubagentLogs(m)
	if late == "" || !slices.ContainsFunc(got, func(g []string) bool { return g[0] == late }) {
		t.Fatalf("SubagentLogs = %v, want the child created during the sweep", got)
	}
	listDir = orig
	if again := (agentImpl{}).SubagentLogs(m); len(again) != len(got) {
		t.Fatalf("the memoized answer = %v, want %v", again, got)
	}
}

// A directory that cannot be read for a moment makes a short listing, which looks the same twice
// in a row; it must not be memoized, or the children in it are lost until the parent grows.
func TestSubagentLogsAreNotMemoizedFromAnUnreadableDirectory(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	orig := listDir
	t.Cleanup(func() { listDir = orig })
	down := true
	listDir = func(dir string) ([]os.DirEntry, error) {
		if down && strings.HasSuffix(filepath.ToSlash(dir), "/2026/12/20") {
			return nil, syscall.EIO
		}
		return orig(dir)
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 0 {
		t.Fatalf("SubagentLogs = %v while the children's directory cannot be read", got)
	}
	down = false // the storage is back; the parent's rollout did not change
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 2 {
		t.Fatalf("SubagentLogs = %v after the directory came back, want both children", got)
	}
}

// A stat of an opened rollout that fails for a moment is not a verdict that the file is no rollout.
func TestSubagentLogsRetryAChildWhoseStatFailedForAMoment(t *testing.T) {
	m := subagentFixture(t, true)
	child, grand := writeSubagents(t)
	orig := statOpened
	t.Cleanup(func() { statOpened = orig })
	failures := 3 // the sweep goes again up to three times; all of them meet the fault
	statOpened = func(f *os.File) (os.FileInfo, error) {
		if failures > 0 && strings.Contains(f.Name(), subChild) {
			failures--
			return nil, syscall.EIO
		}
		return orig(f)
	}
	if got := (agentImpl{}).SubagentLogs(m); slices.ContainsFunc(got, func(g []string) bool { return g[0] == child }) {
		t.Fatalf("SubagentLogs = %v, the failed child should be missing for now", got)
	}
	got := (agentImpl{}).SubagentLogs(m) // nothing was appended anywhere
	if len(got) != 2 || got[0][0] != child || got[1][0] != grand {
		t.Fatalf("SubagentLogs = %v on the retry, want both", got)
	}
}

// A child whose first line is not complete yet is not left out of a memoized answer: nothing
// would look at that file again until its parent grew.
func TestSubagentLogsAreNotMemoizedWhileAChildIsBeingCreated(t *testing.T) {
	m := subagentFixture(t, true)
	child := putSubRollout(t, "2026-12-20T22-57-48", subChild)
	half := metaLine(subChild, spawnSource(subParent), 0)
	if err := os.WriteFile(child, half[:30], 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 0 {
		t.Fatalf("SubagentLogs = %v before the child's first line exists", got)
	}
	if err := os.WriteFile(child, append(half, '\n'), 0o600); err != nil { // the parent's rollout does not change
		t.Fatal(err)
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 1 || got[0][0] != child {
		t.Fatalf("SubagentLogs = %v after the first line was completed, want the child", got)
	}
}

// The present time bounds nothing: rollouts under days that have not come (a clock that ran ahead
// and was set back) are found.
func TestSubagentLogsFindsChildrenInLaterDirectories(t *testing.T) {
	m := subagentFixture(t, true)
	child := putSubRolloutIn(t, "2099/01/01", "2099-01-01T00-00-00", subChild,
		metaLine(subChild, spawnSource(subParent), 0), assistantSays("2099-01-01T00:00:01.000Z", "x"))
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 1 || got[0][0] != child {
		t.Fatalf("SubagentLogs = %v, want the child under 2099", got)
	}
}

// A rollout cut off before its first line is complete is not a rollout with nothing in it.
func TestSubagentTurnsRefuseAnEmptyOrCutFile(t *testing.T) {
	subagentFixture(t, true)
	empty := putSubRollout(t, "2026-12-20T22-57-48", subChild)
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (agentImpl{}).SubagentTurns([]string{empty}); err == nil {
		t.Fatal("an empty rollout was read as no usage")
	}
	if err := os.WriteFile(empty, metaLine(subChild, spawnSource(subParent), 3)[:50], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (agentImpl{}).SubagentTurns([]string{empty}); err == nil {
		t.Fatal("a rollout cut inside its first line was read as no usage")
	}
}

// Copies of one thread that disagree on where its own events begin are read by the largest
// ordinal: the stretch only one of them blanks was charged to the parent. The turns, ids included,
// are those of that copy alone, so a copy that turns up later does not bill them again.
func TestSubagentTurnsBlankTheHistoryByTheLargestOrdinal(t *testing.T) {
	subagentFixture(t, true)
	sum := func(turns []transcript.Turn) (got []string) {
		for _, tn := range turns {
			got = append(got, fmt.Sprintf("%s %s %d/%d/%d", tn.AnchorID, tn.Role, tn.InTok, tn.OutTok, tn.CacheRead))
		}
		return got
	}
	right := putSubRollout(t, "2026-12-20T22-57-47", subChild, forkedChildLines(4)...)
	alone, err := agentImpl{}.SubagentTurns([]string{right})
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []int{4, 2, 1, 0} {
		other := putSubRollout(t, "2026-12-20T22-57-48", subChild, forkedChildLines(start)...)
		for _, paths := range [][]string{{right, other}, {other, right}} {
			turns, err := agentImpl{}.SubagentTurns(paths)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := sum(turns), sum(alone); !slices.Equal(got, want) {
				t.Errorf("ordinals 4 and %d: turns = %q, want those of the copy with 4: %q", start, got, want)
			}
		}
	}
}

// A line of the history is blanked in another copy as often as the history has it, no more: a
// repeat past that is the child's own.
func TestBlankHistoryMatchesLinesAsOftenAsTheHistoryHasThem(t *testing.T) {
	m, h, own := []byte("meta"), []byte("h"), []byte("own")
	got := blankHistory([]childCopy{
		{lines: [][]byte{m, h, h, own}, inherited: 2},
		{lines: [][]byte{m, h, h, own}, inherited: 1},
	})
	str := func(ls [][]byte) string { return string(bytes.Join(ls, []byte(","))) }
	if a, b := str(got[0]), str(got[1]); a != "{},{},h,own" || b != "{},{},h,own" {
		t.Fatalf("blanked %q and %q", a, b)
	}
}

// A reader whose look at the memo missed, and that gets the lock only after another sweep has
// ended, takes that sweep's answer instead of reading the tree again.
func TestSubagentLogsLookAtTheMemoAgainBeforeSweeping(t *testing.T) {
	m := subagentFixture(t, true)
	writeSubagents(t)
	root := filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
	origList, origMissed := listDir, memoMissed
	t.Cleanup(func() { listDir, memoMissed = origList, origMissed })
	rootReads := 0
	listDir = func(dir string) ([]os.DirEntry, error) {
		if dir == root {
			rootReads++
		}
		return origList(dir)
	}
	raced := false
	memoMissed = func() {
		if raced {
			return
		}
		raced = true
		agentImpl{}.SubagentLogs(m) // a whole sweep, between the first reader's miss and its lock
	}
	if got := (agentImpl{}).SubagentLogs(m); len(got) != 2 {
		t.Fatalf("SubagentLogs = %v", got)
	}
	// One sweep lists the root twice (the listing and its check).
	if !raced || rootReads != 2 {
		t.Fatalf("raced=%t, the root was listed %d times, want 2 (one sweep)", raced, rootReads)
	}
}
