package claude

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	convB = "11111111-0000-4000-8000-00000000000b"
	convC = "11111111-0000-4000-8000-00000000000c"
)

func writeConversation(t *testing.T, cfg, id string, rows ...string) string {
	t.Helper()
	p := writeSlotJSONL(t, cfg, "-tmp-repo", id)
	if err := os.WriteFile(p, []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func userRow(uuid, ts, text string) string {
	return `{"type":"user","uuid":"` + uuid + `","timestamp":"` + ts + `","message":{"role":"user","content":"` + text + `"}}`
}

func leftIDs(slot string) []string {
	chain, _ := chains.Read(slot)
	var out []string
	for _, c := range chain.Left {
		out = append(out, c.ID)
	}
	return out
}

// One entry per change of conversation: a hook repeated, a compaction or a resume under the same id
// adds none, and a late hook of a conversation already left moves nothing.
func TestOneLedgerEntryPerChangeOfConversation(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "two"))

	for _, source := range []string{"clear", "clear", "compact", "resume", ""} {
		if moveConversation(testSlotSID, convB, source) != moveTaken {
			t.Fatalf("source %q refused", source)
		}
	}
	if got := leftIDs(testSlotSID); !slices.Equal(got, []string{testSlotSID}) {
		t.Fatalf("left = %v, want the first conversation once", got)
	}
	for _, source := range []string{"", "clear", "compact"} {
		if moveConversation(testSlotSID, testSlotSID, source) == moveTaken {
			t.Errorf("a late %q hook of the left conversation was taken", source)
		}
	}
	if got := LiveSID(testSlotSID); got != convB {
		t.Fatalf("LiveSID = %q after late hooks, want %q", got, convB)
	}
	// The member resumes the earlier one: it is current again, and the one left is above it.
	if moveConversation(testSlotSID, testSlotSID, "resume") != moveTaken {
		t.Fatal("a resume back was refused")
	}
	if got := leftIDs(testSlotSID); !slices.Equal(got, []string{convB}) || LiveSID(testSlotSID) != testSlotSID {
		t.Fatalf("left = %v live = %q, want B left and the first live", got, LiveSID(testSlotSID))
	}
}

// A stop right after /clear, before anything reached the new log: the launch is a new conversation
// under the new id. The one left is not resumed, and nothing is passed to --resume.
func TestTheLedgerOutranksAMissingLog(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	talked.Write(testSlotSID, testSlotSID)
	moveConversation(testSlotSID, convB, "clear")

	if got := LiveSID(testSlotSID); got != convB {
		t.Fatalf("LiveSID = %q, want the new id %q", got, convB)
	}
	cmd := buildProgram(testSlotSID, "", "", "", "", "", true)
	if !strings.Contains(cmd, "--session-id '"+convB+"'") && !strings.Contains(cmd, "--session-id "+convB) {
		t.Errorf("launch = %s, want --session-id %s", cmd, convB)
	}
	if strings.Contains(cmd, "--resume") {
		t.Errorf("launch resumes: %s", cmd)
	}
	if lostTranscript(testSlotSID) {
		t.Error("a conversation with no turn counts as a lost one")
	}
	if !NeedsBlock(testSlotSID, convB) {
		t.Error("NeedsBlock = false for the empty new conversation")
	}
	// Also when claude has since deleted the log that was left: that is not this conversation.
	if err := os.Remove(filepath.Join(cfg, "projects", "-tmp-repo", testSlotSID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if lostTranscript(testSlotSID) {
		t.Error("the deleted earlier log stops the new conversation")
	}
	NoteTalked(testSlotSID)
	if NeedsBlock(testSlotSID, convB) {
		t.Error("NeedsBlock = true after a turn")
	}
}

// A line's number does not change at a reset, so a cursor into the conversation left goes on into
// the next; a log claude deleted leaves its divider, and what is appended to a left log later moves
// nothing.
func TestHistoryKeepsLineNumbers(t *testing.T) {
	cfg := isolateSlot(t)
	first := writeConversation(t, cfg, testSlotSID,
		userRow("a1", "2027-01-01T00:00:00Z", "one"), userRow("a2", "2027-01-01T00:00:01Z", "two"))
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "three"))
	moveConversation(testSlotSID, convB, "clear")
	if err := os.WriteFile(first, []byte(userRow("a1", "2027-01-01T00:00:00Z", "one")+"\n"+
		userRow("a2", "2027-01-01T00:00:01Z", "two")+"\n"+userRow("a3", "2027-01-01T00:00:02Z", "late")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	current, _, _ := TranscriptRead(testSlotSID)
	h := HistoryOf(testSlotSID, current)
	if h.Base != 3 || len(h.Lines) != 4 {
		t.Fatalf("base %d len %d, want 3 and 4", h.Base, len(h.Lines))
	}
	if h.Lines[0] != nil {
		t.Error("a left conversation was read before a window reached it")
	}
	h.Load(0, len(h.Lines))
	turns := CollectTurns(h.Lines, 0, len(h.Lines))
	var got []string
	for _, tn := range turns {
		got = append(got, tn.Text)
	}
	want := []string{"one", "two", "Conversation reset", "three"}
	if !slices.Equal(got, want) {
		t.Fatalf("turns = %q, want %q", got, want)
	}
	if !turns[2].Reset || turns[2].ResetGone || turns[2].TS == "" || turns[3].Idx != 3 {
		t.Errorf("divider %+v, next idx %d", turns[2], turns[3].Idx)
	}

	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	h = HistoryOf(testSlotSID, current)
	turns = CollectTurns(h.Lines, 0, len(h.Lines))
	if len(turns) != 2 || !turns[0].Reset || !turns[0].ResetGone {
		t.Fatalf("with the log gone: %+v, want a divider that says so and then the current one", turns)
	}
}

// Every reader of a whole conversation has what was said before a reset, and a call is counted once.
func TestWholeConversationReadersCrossAReset(t *testing.T) {
	cfg := isolateSlot(t)
	dir := t.TempDir()
	m := session.Meta{Name: "coord1", Kind: session.KindClaude, Dir: dir}
	session.WriteMeta(m)
	slot := session.UUID(dir, m.Name)
	answer := func(uuid, ts, req string) string {
		return `{"type":"assistant","uuid":"` + uuid + `","requestId":"` + req + `","timestamp":"` + ts +
			`","message":{"role":"assistant","content":[{"type":"text","text":"` + uuid + `"}],"usage":{"input_tokens":10,"output_tokens":5}}}`
	}
	writeConversation(t, cfg, slot, userRow("a1", "2027-01-01T00:00:00Z", "before"), answer("a2", "2027-01-01T00:00:01Z", "r1"))
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "after"), answer("b2", "2027-01-01T01:00:01Z", "r2"))
	moveConversation(slot, convB, "clear")

	texts := func(ts []string) string { return strings.Join(ts, "|") }
	var full, search []string
	for _, tn := range (agentImpl{}).FullTurns(m) {
		full = append(full, tn.Text)
	}
	for _, tn := range (agentImpl{}).TextTurns(m) {
		search = append(search, tn.Text)
	}
	want := "before|a2|Conversation reset|after|b2"
	if texts(full) != want || texts(search) != want {
		t.Errorf("export %q, search %q, want %q", texts(full), texts(search), want)
	}

	src, ok := agentImpl{}.UsageSource(m)
	if !ok {
		t.Fatal("no usage source")
	}
	turns, ok := src.Turns()
	out := 0
	for _, tn := range turns {
		out += tn.OutTok
	}
	if !ok || out != 10 {
		t.Errorf("usage output tokens = %d ok=%v, want 10: both conversations, each once", out, ok)
	}
	if got := len((agentImpl{}).UsageTurns(m)); got != len(turns) {
		t.Errorf("UsageTurns has %d turns, the ledger's source %d", got, len(turns))
	}
}

// The launch of an emptied conversation is a "startup" to claude, so only that launch hooks it.
func TestOnlyAnEmptiedLaunchHooksStartup(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	launch := func() string {
		return buildProgramPinned(nil, testSlotSID, "", "", "", "", "", true, false, "coord", false)
	}
	if got := launch(); strings.Contains(got, "startup") {
		t.Errorf("an ordinary resume hooks startup: %s", got)
	}
	moveConversation(testSlotSID, convB, "clear")
	if got := launch(); !strings.Contains(got, "compact|clear|startup|resume") {
		t.Errorf("an emptied launch does not hook startup: %s", got)
	}
}

// A switch is one write of the conversation ledger: whatever the sid ledger says after a stop between
// the two, the conversation left is not resumed, nor taken for the backup.
func TestTheConversationLedgerIsTheCommitPoint(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	moveConversation(testSlotSID, convB, "clear")
	sids.Remove(testSlotSID)
	if LiveSID(testSlotSID) != convB || recordedLogID(testSlotSID) != convB {
		t.Errorf("without the sid ledger: live %q, backup %q", LiveSID(testSlotSID), recordedLogID(testSlotSID))
	}
	sids.Write(testSlotSID, convC) // an older value left behind
	if LiveSID(testSlotSID) != convB {
		t.Errorf("a stale sid ledger won: %q", LiveSID(testSlotSID))
	}
	// A ledger that cannot be written changes neither.
	if err := os.Remove(chains.Path(testSlotSID)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(chains.Path(testSlotSID), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	sids.Remove(testSlotSID)
	moveConversation(testSlotSID, convB, "clear")
	if got := sids.Read(testSlotSID); got != "" {
		t.Errorf("the sid ledger moved without the conversation ledger: %q", got)
	}
}

// Conversations with nothing to show are retired too, and no late hook goes back to any of them: not
// a resume either, when its process is older than the last change.
func TestLateHooksOfRetiredConversationsAreIgnored(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	at := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	move := func(id, source string, sec int) bool {
		return moveConversationAt(testSlotSID, id, source, at.Add(time.Duration(sec)*time.Second), false) == moveTaken
	}
	// Two resets in a row: B never had anything in it.
	move(convB, "clear", 1)
	move(convC, "clear", 3)
	for _, c := range []struct {
		id, source string
		sec        int
	}{{convB, "clear", 4}, {convB, "compact", 4}, {convB, "", 4}, {testSlotSID, "", 4}, {testSlotSID, "resume", 2}, {convB, "resume", 2},
		{"99999999-0000-4000-8000-00000000000f", "clear", 2}} {
		if move(c.id, c.source, c.sec) {
			t.Errorf("%s %q of second %d was taken", c.id, c.source, c.sec)
		}
	}
	if LiveSID(testSlotSID) != convC {
		t.Fatalf("live = %q", LiveSID(testSlotSID))
	}
	t.Setenv("AF_SESSION_NAME", "nobody")
	if !move(testSlotSID, "resume", 5) || LiveSID(testSlotSID) != testSlotSID {
		t.Errorf("the member's resume was refused: %q", LiveSID(testSlotSID))
	}
}

// What the ledger names is an id, its logs are plain files of this session, and its lengths are bounded.
func TestTheLedgerReadsOnlyThisSessionsLogs(t *testing.T) {
	cfg := isolateSlot(t)
	secret := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(secret, []byte(userRow("s", "2027-01-01T00:00:00Z", "secret")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeConversation(t, cfg, convB, userRow("b", "2027-01-01T00:00:00Z", "kept"))
	if err := os.Symlink(secret, filepath.Join(cfg, "projects", "-tmp-repo", convC+".jsonl")); err != nil {
		t.Fatal(err)
	}
	other := session.Meta{Name: "other", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(other)
	theirs := session.UUID(other.Dir, other.Name)
	writeConversation(t, cfg, theirs, userRow("t", "2027-01-01T00:00:00Z", "theirs"))
	if moveConversation(testSlotSID, "../../x", "clear") == moveTaken || moveConversation(testSlotSID, "*", "clear") == moveTaken {
		t.Error("something that is no id was taken")
	}
	if err := chains.Write(testSlotSID, conversationChain{Current: "../x", Left: []leftConversation{
		{ID: "*", Lines: 1}, {ID: convC, Lines: 1}, {ID: theirs, Lines: 1}, {ID: convB, Lines: 1 << 40}, {ID: "nothing-here", Lines: -5},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := ConversationLogs(testSlotSID); len(got) != 1 || !strings.Contains(got[0], convB) {
		t.Errorf("logs = %v, want B alone", got)
	}
	if LiveSID(testSlotSID) != testSlotSID {
		t.Errorf("live = %q", LiveSID(testSlotSID))
	}
	if h := HistoryOf(testSlotSID, nil); h.Base > maxLeftLines+10 {
		t.Errorf("base = %d", h.Base)
	}
}

// A log that is gone keeps its place, a window does not start inside it, and of two logs under one id
// the conversation is read, not the newer stub.
func TestALeftLogKeepsItsPlaceAndItsConversation(t *testing.T) {
	cfg := isolateSlot(t)
	p := writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"), userRow("a2", "2027-01-01T00:00:01Z", "two"))
	moveConversation(testSlotSID, convB, "clear")
	stub := writeSlotJSONL(t, cfg, "-tmp-other", testSlotSID)
	if err := os.WriteFile(stub, []byte(`{"type":"bridge-session"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	_ = os.Chtimes(stub, later, later)
	forgetPaths()
	if got := ConversationLogs(testSlotSID); len(got) != 1 || got[0] != p {
		t.Errorf("logs = %v, want the conversation %s", got, p)
	}
	before := HistoryOf(testSlotSID, nil).Base
	_, _ = os.Remove(p), os.Remove(stub)
	forgetPaths()
	h := HistoryOf(testSlotSID, nil)
	if h.Base != before || h.Widen(1) != 0 || h.Widen(before) != before {
		t.Errorf("base %d -> %d, widen %d %d", before, h.Base, h.Widen(1), h.Widen(before))
	}
	// The current conversation has no log yet: the left one is still counted.
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	forgetPaths()
	src, ok := (agentImpl{}).UsageSource(session.Meta{Name: "sess", Kind: session.KindClaude, Dir: "/tmp/repo"})
	_ = ok
	if src.Turns == nil {
		t.Fatal("no source")
	}
}

// A fresh start after a reset keeps every log and takes an id of its own.
func TestAFreshStartKeepsWhatAResetLeft(t *testing.T) {
	cfg := isolateSlot(t)
	kept := writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	moveConversation(testSlotSID, convB, "clear")
	cur := writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "two"))
	forgetPaths()
	if err := StartFresh(testSlotSID); err != nil {
		t.Fatal(err)
	}
	forgetPaths()
	next := LiveSID(testSlotSID)
	if next == testSlotSID || next == convB || !conversationID.MatchString(next) {
		t.Fatalf("the fresh conversation is %q", next)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("the conversation above the reset was set aside: %v", err)
	}
	if _, err := os.Stat(cur); err != nil {
		t.Errorf("a log was moved: %v", err)
	}
	if got := leftIDs(testSlotSID); !slices.Equal(got, []string{testSlotSID}) {
		t.Errorf("left = %v", got)
	}
	if !strings.Contains(buildProgram(testSlotSID, "", "", "", "", "", true), "--session-id '"+next+"'") {
		t.Error("the launch does not start the new id")
	}
}

// The block is owed to a conversation until its log holds it: a stop between the new log and the hook
// leaves a "resume" that has to give it.
func TestAResumeIsHookedUntilTheBlockArrived(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	moveConversation(testSlotSID, convB, "clear")
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "/clear"))
	forgetPaths()
	launch := func() string {
		return buildProgramPinned(nil, testSlotSID, "", "", "", "", "", true, false, "coord", false)
	}
	if !NeedsBlock(testSlotSID, convB) || !strings.Contains(launch(), "compact|clear|startup|resume") {
		t.Errorf("a conversation without its block: %s", launch())
	}
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "/clear"),
		`{"type":"attachment","attachment":{"type":"hook_additional_context","content":["x (project context, given again, part 1 of 1)"]}}`)
	forgetPaths()
	if NeedsBlock(testSlotSID, convB) || strings.Contains(launch(), "resume|") || strings.Contains(launch(), "|startup") {
		t.Errorf("a conversation that has it: %s", launch())
	}
}

// forgetPaths drops the memo of log paths, for a test that adds a second log under an id.
func forgetPaths() {
	jsonlMemo.mu.Lock()
	defer jsonlMemo.mu.Unlock()
	jsonlMemo.seen = nil
}

// Ids borrowed from another session are not recorded, and a ledger that names one reads nothing of it.
func TestAnotherSessionsIDsAreNotTaken(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	other := session.Meta{Name: "other", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(other)
	theirs := session.UUID(other.Dir, other.Name)
	writeConversation(t, cfg, convC, userRow("c1", "2027-01-01T00:00:00Z", "theirs now"))
	// One they were in and said nothing in: retired, in no other list.
	gone := "99999999-0000-4000-8000-00000000000e"
	moveConversation(theirs, gone, "clear")
	if moveConversation(theirs, convC, "clear") != moveTaken {
		t.Fatal("setup")
	}
	for _, id := range []string{theirs, convC, gone} {
		if got := moveConversation(testSlotSID, id, "resume"); got != moveForeign {
			t.Errorf("%s: %v", id, got)
		}
	}
	if LiveSID(testSlotSID) != testSlotSID {
		t.Errorf("live = %q", LiveSID(testSlotSID))
	}
	for _, id := range []string{theirs, convC} {
		if err := chains.Write(testSlotSID, conversationChain{Current: id, Left: []leftConversation{{ID: id, Lines: 1}}}); err != nil {
			t.Fatal(err)
		}
		_, path, _, h := ReadHistory(testSlotSID, false)
		if !strings.Contains(path, testSlotSID) || len(h.Load(0, len(h.Lines))) != 0 {
			t.Errorf("%s: read %s", id, path)
		}
	}
	if err := chains.Write(testSlotSID, conversationChain{Retired: []string{convC}}); err != nil {
		t.Fatal(err)
	}
	talked.Write(testSlotSID, convC)
	if id, _ := talkedID(testSlotSID); LiveSID(testSlotSID) != testSlotSID || recordedLogID(testSlotSID) != testSlotSID || id == convC {
		t.Errorf("resume %q, backup %q, talked %q", LiveSID(testSlotSID), recordedLogID(testSlotSID), id)
	}
	if LiveSID(theirs) != convC {
		t.Errorf("the owner lost it: %q", LiveSID(theirs))
	}
	if got := RemovableLogs(testSlotSID, rawJSONLPaths(convC)); len(got) != 0 {
		t.Errorf("a delete would take %v", got)
	}
}

// A project directory that is a link out of the projects directory is neither read as a left
// conversation nor removed.
func TestALogBehindALinkedDirectoryIsLeftAlone(t *testing.T) {
	cfg := isolateSlot(t)
	outside := t.TempDir()
	p := filepath.Join(outside, convC+".jsonl")
	if err := os.WriteFile(p, []byte(userRow("c", "2027-01-01T00:00:00Z", "x")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeConversation(t, cfg, convB, userRow("b", "2027-01-01T00:00:00Z", "kept"))
	if err := os.Symlink(outside, filepath.Join(cfg, "projects", "-elsewhere")); err != nil {
		t.Fatal(err)
	}
	if err := chains.Write(testSlotSID, conversationChain{Left: []leftConversation{{ID: convB, Lines: 1}, {ID: convC, Lines: 1}}}); err != nil {
		t.Fatal(err)
	}
	if got := ConversationLogs(testSlotSID); len(got) != 1 {
		t.Errorf("logs = %v", got)
	}
	if got := RemovableLogs(testSlotSID, []string{filepath.Join(cfg, "projects", "-elsewhere", convC+".jsonl")}); len(got) != 0 {
		t.Errorf("a delete would take %v", got)
	}
}

// A change that cannot be recorded is not one: the caller drops the hook.
func TestAnUnrecordedSwitchIsNotTaken(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	failLedgerWrites(t)
	if got := moveConversation(testSlotSID, convB, "clear"); got != moveFailed {
		t.Errorf("result %v", got)
	}
	if LiveSID(testSlotSID) != testSlotSID || sids.Read(testSlotSID) != "" {
		t.Errorf("live %q sid %q", LiveSID(testSlotSID), sids.Read(testSlotSID))
	}
}

// A fresh start whose ledger cannot be written changes nothing.
func TestAFreshStartThatCannotBeRecordedChangesNothing(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	moveConversation(testSlotSID, convB, "clear")
	cur := writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "two"))
	forgetPaths()
	failLedgerWrites(t)
	if err := StartFresh(testSlotSID); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(cur); err != nil || LiveSID(testSlotSID) != convB {
		t.Errorf("current log %v, live %q", err, LiveSID(testSlotSID))
	}
}

// The ledger alone starts a slot over: no log is moved, so nothing can be left half moved. The backup
// is the one thing set aside; when that fails the start goes on, and the next backup tries again
// before it writes.
func TestAFreshStartGoesOnWhenTheBackupCannotBeMoved(t *testing.T) {
	cfg := isolateSlot(t)
	m := session.Meta{Name: "sess", Kind: session.KindClaude, Dir: "/tmp/repo"}
	session.WriteMeta(m)
	slot := session.UUID(m.Dir, m.Name)
	log := writeConversation(t, cfg, slot, userRow("a1", "2027-01-01T00:00:00Z", "one"),
		`{"type":"assistant","message":{"role":"assistant","content":"x"}}`)
	if err := BackupTranscript(m); err != nil {
		t.Fatal(err)
	}
	slotDir, err := backupSlotDir(slot)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(slotDir)
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if err := StartFresh(slot); err != nil {
		t.Fatalf("the start stopped: %v", err)
	}
	if next := LiveSID(slot); next == slot {
		t.Fatal("the slot did not move")
	}
	if _, err := os.Stat(log); err != nil {
		t.Errorf("the log was moved: %v", err)
	}
	if backupOwed.Read(slot) == "" {
		t.Fatal("the move of the backup is not owed")
	}
	if err := BackupTranscript(m); err == nil {
		t.Error("a backup was written over the one not yet set aside")
	}
	_ = os.Chmod(root, 0o700)
	if err := BackupTranscript(m); err != nil {
		t.Fatal(err)
	}
	if kept, _ := filepath.Glob(slotDir + ".superseded.*"); len(kept) != 1 || backupOwed.Read(slot) != "" {
		t.Errorf("kept = %v, owed %q", kept, backupOwed.Read(slot))
	}
}

// A change the Agent cannot write is held, gone by and written at the next try. Only an Agent that
// restarted before that has lost it, and says so.
func TestAnUnwrittenSwitchIsHeldAndRetried(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	disk := failLedgerWrites(t)
	if !HoldSwitch(testSlotSID, convB, "clear", time.Now()) {
		t.Fatal("not held")
	}
	if LiveSID(testSlotSID) != convB || ConversationUnsaved(testSlotSID) != UnsavedPending || HistoryOf(testSlotSID, nil).Base != 2 {
		t.Fatalf("held: live %q, %q", LiveSID(testSlotSID), ConversationUnsaved(testSlotSID))
	}
	// A later hook of the same conversation retries, and so does a poll.
	if moveConversationAt(testSlotSID, convB, "", time.Now(), true) != moveHeld {
		t.Error("the later hook lost the held change")
	}
	SaveUnsaved(testSlotSID)
	if ConversationUnsaved(testSlotSID) != UnsavedPending {
		t.Error("dropped while it cannot be written")
	}
	disk()
	SaveUnsaved(testSlotSID)
	if c, ok := chains.Read(testSlotSID); !ok || c.Current != convB || ConversationUnsaved(testSlotSID) != "" || LiveSID(testSlotSID) != convB {
		t.Fatalf("after the disk recovered: %+v %q", c, ConversationUnsaved(testSlotSID))
	}

	// The next change fails too, and the Agent restarts before it can be written.
	failLedgerWrites(t)
	HoldSwitch(testSlotSID, convC, "clear", time.Now())
	forgetHeld()
	if LiveSID(testSlotSID) != convB || ConversationUnsaved(testSlotSID) != UnsavedLost {
		t.Errorf("after a restart: live %q, %q", LiveSID(testSlotSID), ConversationUnsaved(testSlotSID))
	}
}

// A hook process that cannot write hands the change to the Agent, and acts only if that took it.
func TestAHookHandsOverWhatItCannotWrite(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	failLedgerWrites(t)
	took, asked := false, ""
	defer func(old func(string, string, string, time.Time) bool) { HandOffSwitch = old }(HandOffSwitch)
	HandOffSwitch = func(_, live, _ string, _ time.Time) bool { asked = live; return took }
	t.Setenv("AF_SESSION_NAME", "sess")
	session.WriteMeta(session.Meta{Name: "sess", Kind: session.KindClaude, Dir: "/tmp/repo"})
	slot := session.UUID("/tmp/repo", "sess")
	if got := NormalizeHookStartSID(convB, "clear"); got != "" || asked != convB {
		t.Errorf("not taken: %q, asked %q", got, asked)
	}
	took = true
	if got := NormalizeHookStartSID(convB, "clear"); got != slot {
		t.Errorf("taken: %q", got)
	}
}

// Every function that takes an id from a ledger is listed here with how it answers "is it ours". A
// new one fails until it is.
func TestEveryReaderOfALedgerIsListed(t *testing.T) {
	want := map[string]string{
		"owner.go:ownsConversation":      "the answer itself",
		"owner.go:claims":                "what the others hold: never used as ours",
		"claude.go:SubagentLogs":         "asks ownsConversation for each left id",
		"unsaved.go:SaveUnsaved":         "a yes or no, no id",
		"chain.go:readChain":             "the one reader of the file",
		"chain.go:recordedID":            "asks ownsConversation",
		"chain.go:lastLeft":              "asks ownsConversation",
		"chain.go:moveConversationAt":    "asks ownsConversation before it records",
		"chain.go:freshConversation":     "takes the id recordedID gave",
		"chain.go:NeedsBlock":            "compares with the id of the hook, which moveConversationAt passed",
		"chain.go:snapshot":              "asks ownsConversation",
		"chain.go:HasReset":              "a yes or no, no id",
		"talked.go:NoteTalked":           "compares and stores what LiveSID gave",
		"talked.go:talkedID":             "asks ownsConversation",
		"talked.go:lostTranscript":       "compares with the chain of this slot, then talkedID",
		"unsaved.go:saveHeld":            "writes back what moveConversationAt checked",
		"unsaved.go:saved":               "compares the note with the ids just written",
		"chain.go:settleDisputed":        "asks ownsConversation",
		"unsaved.go:ConversationUnsaved": "a state, no id",
	}
	reads := regexp.MustCompile(`\b(sids|talked|chains|unsaved)\.Read\(|\breadChain\(|\bheldChain\(`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range tree.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name == "heldChain" {
				continue
			}
			if reads.Match(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset]) {
				got[f+":"+fn.Name.Name] = true
			}
		}
	}
	for k := range got {
		if want[k] == "" {
			t.Errorf("%s reads an id from a ledger: route it through ownsConversation and list it", k)
		}
	}
	for k := range want {
		if !got[k] {
			t.Errorf("%s is listed and reads none", k)
		}
	}
}

// The first reset arriving between the two reads gives the old conversation alone or the new one with
// it above, never the new one alone.
func TestAResetDuringAReadKeepsTheHistory(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "two"))
	defer func(old func()) { afterSidRead = old }(afterSidRead)
	afterSidRead = func() {
		afterSidRead = func() {}
		moveConversation(testSlotSID, convB, "clear")
	}
	_, path, _, h := ReadHistory(testSlotSID, false)
	if !strings.Contains(path, convB) || h.Base != 2 {
		t.Errorf("read %s above %d lines", path, h.Base)
	}
}

// A window of the current conversation opens no left log, whatever their number.
func TestALiveReadOpensNoLeftLog(t *testing.T) {
	cfg := isolateSlot(t)
	chain := conversationChain{Current: convB}
	for i := range 20 {
		id := fmt.Sprintf("11111111-0000-4000-8000-%012d", i)
		writeConversation(t, cfg, id, userRow("u"+id, "2027-01-01T00:00:00Z", "x"))
		chain.Left = append(chain.Left, leftConversation{ID: id, Lines: 1})
	}
	if err := chains.Write(testSlotSID, chain); err != nil {
		t.Fatal(err)
	}
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "two"))
	opened := 0
	defer func(old func(string) [][]byte) { readLeft = old }(readLeft)
	readLeft = func(p string) [][]byte { opened++; return readJSONLLines(p) }
	_, _, _, h := ReadHistory(testSlotSID, true)
	h.Load(h.Base, len(h.Lines))
	if opened != 0 || h.Base != 40 {
		t.Errorf("opened %d, base %d", opened, h.Base)
	}
}

// Parts of a block that arrived in part only are all given again.
func TestAPartOfTheBlockIsNotTheBlock(t *testing.T) {
	part := func(n int) []byte {
		return []byte(fmt.Sprintf(`{"attachment":{"type":"hook_additional_context","content":["%s, part %d of 2)"]}}`, ResetBlockMarker, n))
	}
	if holdsBlock([][]byte{part(1)}) || holdsBlock([][]byte{part(2), part(2)}) {
		t.Error("one part counted as the block")
	}
	if !holdsBlock([][]byte{part(2), part(1)}) {
		t.Error("both parts not counted")
	}
}

// failLedgerWrites makes the ledger unwritable; the returned func lets it be written again.
func failLedgerWrites(t *testing.T) func() {
	t.Helper()
	old := writeChain
	writeChain = func(string, conversationChain) error { return errors.New("disk full") }
	restore := func() { writeChain = old }
	t.Cleanup(func() { restore(); forgetHeld() })
	return restore
}

// forgetHeld is what a restart of the Agent does to the changes it holds.
func forgetHeld() {
	held.Lock()
	defer held.Unlock()
	held.chains = nil
}

func init() { claimsTTL = 0 }

// Two ledgers from before the check name one id. The slot in it keeps it while the other has only
// retired it; the other never takes it, not when the first has moved on either.
func TestAnIDTwoOldLedgersHoldIsNobodysOnceRetired(t *testing.T) {
	cfg := isolateSlot(t)
	other := session.Meta{Name: "other", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(other)
	owner := session.UUID(other.Dir, other.Name)
	later := session.Meta{Name: "later", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(later)
	slot := session.UUID(later.Dir, later.Name)
	shared := writeConversation(t, cfg, convB, userRow("b", "2027-01-01T00:00:00Z", "shared"))
	writeConversation(t, cfg, slot, userRow("a", "2027-01-01T00:00:00Z", "own"))
	// The owner is in it and moved long ago; this slot left it since.
	if err := chains.Write(owner, conversationChain{Current: convB, MovedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := chains.Write(slot, conversationChain{Left: []leftConversation{{ID: convB, Lines: 1}}, Retired: []string{convB}, MovedAt: 2}); err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		t.Helper()
		if moveConversation(slot, convB, "resume") != moveForeign || LiveSID(slot) != slot ||
			len(ConversationLogs(slot)) != 0 || len(RemovableLogs(slot, []string{shared})) != 0 {
			t.Errorf("%s: this slot takes the id", when)
		}
	}
	if LiveSID(owner) != convB {
		t.Errorf("the slot in it lost it: %q", LiveSID(owner))
	}
	refused("while the owner is in it")
	if moveConversation(owner, convC, "clear") != moveTaken {
		t.Fatal("the owner's reset")
	}
	refused("after the owner's reset")
	if len(ConversationLogs(owner)) != 0 || len(RemovableLogs(owner, []string{shared})) != 0 {
		t.Error("an id nothing decides was given to one of them")
	}
}

// A start whose conversation two slots are in starts fresh, says so above, and leaves the file.
func TestALaunchOfADisputedConversationStartsFresh(t *testing.T) {
	cfg := isolateSlot(t)
	m := session.Meta{Name: "sess", Kind: session.KindClaude, Dir: t.TempDir()}
	other := session.Meta{Name: "other", Kind: session.KindClaude, Dir: t.TempDir()}
	session.WriteMeta(m)
	session.WriteMeta(other)
	slot, theirs := session.UUID(m.Dir, m.Name), session.UUID(other.Dir, other.Name)
	shared := writeConversation(t, cfg, convB, userRow("b", "2027-01-01T00:00:00Z", "shared"))
	writeConversation(t, cfg, slot, userRow("a", "2027-01-01T00:00:00Z", "older"))
	for _, s := range []string{slot, theirs} {
		if err := chains.Write(s, conversationChain{Current: convB}); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := launchOf(t, m)
	if err != nil || strings.Contains(plan.Program, "--resume") {
		t.Fatalf("plan %q err %v, want a fresh start", plan.Program, err)
	}
	h := HistoryOf(slot, nil)
	if h.Base != 1 || !strings.Contains(string(h.Lines[0]), `"gone":true`) {
		t.Errorf("the mirror does not say so: %d %s", h.Base, h.Lines)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Errorf("the log: %v", err)
	}
}

// A hook commits A→C without knowing that the Agent holds A→B: the ledger gets both, in that order,
// once, and stays on C.
func TestAHeldSwitchGoesInBeforeWhatAHookWroteSince(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	writeConversation(t, cfg, convB, userRow("b1", "2027-01-01T01:00:00Z", "two"))
	disk := failLedgerWrites(t)
	if !HoldSwitch(testSlotSID, convB, "clear", time.Now().Add(-time.Minute)) {
		t.Fatal("not held")
	}
	pending, _ := heldChain(testSlotSID)
	disk()
	forgetHeld() // the hook is a process of its own
	if moveConversationAt(testSlotSID, convC, "clear", time.Now(), false) != moveTaken {
		t.Fatal("the hook's change")
	}
	for range 2 {
		hold(testSlotSID, pending)
		SaveUnsaved(testSlotSID)
		c, _ := chains.Read(testSlotSID)
		if got := leftIDs(testSlotSID); !slices.Equal(got, []string{testSlotSID, convB}) || c.Current != convC || LiveSID(testSlotSID) != convC {
			t.Fatalf("left %v, current %q", got, c.Current)
		}
	}
	if ConversationUnsaved(testSlotSID) != "" {
		t.Errorf("still %q", ConversationUnsaved(testSlotSID))
	}
}

// What the Agent holds, merged with what is on disk: one, two and three changes against a ledger that
// has none of them, one of them, all of them, or went on to another id.
func TestHeldChangesAreMergedWithTheLedger(t *testing.T) {
	cfg := isolateSlot(t)
	const a, b, c, e, d = testSlotSID, convB, convC, "99999999-0000-4000-8000-00000000000e", "99999999-0000-4000-8000-00000000000d"
	for _, id := range []string{a, b, c, e, d} {
		writeConversation(t, cfg, id, userRow("u"+id, "2027-01-01T00:00:00Z", "said"))
	}
	at := func(minute int) time.Time { return time.Date(2027, 1, 1, 0, minute, 0, 0, time.UTC) }
	// chain is the ledger after moving along ids, the first change at the given minute.
	chain := func(minute int, ids ...string) conversationChain {
		var out conversationChain
		for i := 1; i < len(ids); i++ {
			now := at(minute + i - 1)
			out.Left = append(out.Left, leftConversation{ID: ids[i-1], At: now.Format(time.RFC3339), Lines: 1})
			out.Retired = append(out.Retired, ids[i-1])
			out.Current, out.MovedAt = ids[i], now.UnixNano()
		}
		return out
	}
	for changes, ids := range [][]string{{a, b}, {a, b, c}, {a, b, c, e}} {
		pending := chain(1, ids...)
		// A hook writes later than what is held, knowing only of the conversation before it.
		hooks := func(to string) conversationChain { return chain(30, a, to) }
		for _, tc := range []struct {
			name string
			disk conversationChain
			live string
		}{
			{"none", conversationChain{}, ids[len(ids)-1]},
			{"the first", hooks(ids[1]), ids[1]},
			{"a middle one", hooks(ids[(len(ids)-1+1)/2]), ids[(len(ids)-1+1)/2]},
			{"the last", hooks(ids[len(ids)-1]), ids[len(ids)-1]},
			{"all", pending, ids[len(ids)-1]},
			{"a new one", hooks(d), d},
		} {
			name := fmt.Sprintf("%d changes, ledger has %s", changes+1, tc.name)
			got := withHeld(testSlotSID, tc.disk, true, pending)
			want := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == tc.live })
			var left []string
			for i, l := range got.Left {
				left = append(left, l.ID)
				if i > 0 && l.At < got.Left[i-1].At {
					t.Errorf("%s: times %+v", name, got.Left)
				}
			}
			retired := slices.Sorted(slices.Values(got.Retired))
			if got.Current != tc.live || !slices.Equal(left, want) || !slices.Equal(retired, slices.Sorted(slices.Values(want))) {
				t.Errorf("%s: live %q left %v retired %v, want %q %v", name, got.Current, left, got.Retired, tc.live, want)
			}
			if again := withHeld(testSlotSID, got, true, pending); !reflect.DeepEqual(again, got) {
				t.Errorf("%s: merged twice: %+v, once %+v", name, again, got)
			}
		}
	}
}

// The block's hook may run before or after the one that records the switch: both name the same one.
func TestTheConversationFollowedIsTheSameBeforeAndAfterTheSwitchIsRecorded(t *testing.T) {
	cfg := isolateSlot(t)
	writeConversation(t, cfg, testSlotSID, userRow("a1", "2027-01-01T00:00:00Z", "one"))
	if got := ComingFrom(testSlotSID, convB); got != testSlotSID {
		t.Errorf("before: %q", got)
	}
	moveConversation(testSlotSID, convB, "clear")
	if got := ComingFrom(testSlotSID, convB); got != testSlotSID {
		t.Errorf("after: %q", got)
	}
}
