package claude

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		if !moveConversation(testSlotSID, convB, source) {
			t.Fatalf("source %q refused", source)
		}
	}
	if got := leftIDs(testSlotSID); !slices.Equal(got, []string{testSlotSID}) {
		t.Fatalf("left = %v, want the first conversation once", got)
	}
	for _, source := range []string{"", "clear", "compact"} {
		if moveConversation(testSlotSID, testSlotSID, source) {
			t.Errorf("a late %q hook of the left conversation was taken", source)
		}
	}
	if got := LiveSID(testSlotSID); got != convB {
		t.Fatalf("LiveSID = %q after late hooks, want %q", got, convB)
	}
	// The member resumes the earlier one: it is current again, and the one left is above it.
	if !moveConversation(testSlotSID, testSlotSID, "resume") {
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
	if !ClearedFresh(testSlotSID, convB) {
		t.Error("ClearedFresh = false for the empty new conversation")
	}
	// Also when claude has since deleted the log that was left: that is not this conversation.
	if err := os.Remove(filepath.Join(cfg, "projects", "-tmp-repo", testSlotSID+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if lostTranscript(testSlotSID) {
		t.Error("the deleted earlier log stops the new conversation")
	}
	NoteTalked(testSlotSID)
	if ClearedFresh(testSlotSID, convB) {
		t.Error("ClearedFresh = true after a turn")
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
	if got := launch(); !strings.Contains(got, "compact|clear|startup") {
		t.Errorf("an emptied launch does not hook startup: %s", got)
	}
}
