package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
		return moveConversationAt(testSlotSID, id, source, at.Add(time.Duration(sec)*time.Second)) == moveTaken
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

// A fresh start after a reset sets aside the current conversation only, and takes an id of its own.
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
	if _, err := os.Stat(cur); !os.IsNotExist(err) {
		t.Errorf("the current conversation is still there: %v", err)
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
	if moveConversation(theirs, convC, "clear") != moveTaken {
		t.Fatal("setup")
	}
	for _, id := range []string{theirs, convC} {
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

// A fresh start whose ledger cannot be written leaves the conversation where it was.
func TestAFreshStartThatCannotBeRecordedSetsNothingAside(t *testing.T) {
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

func failLedgerWrites(t *testing.T) {
	t.Helper()
	old := writeChain
	writeChain = func(string, conversationChain) error { return errors.New("disk full") }
	t.Cleanup(func() { writeChain = old })
}
