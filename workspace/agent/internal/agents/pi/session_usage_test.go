package pi

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func TestReadSessionUsageIncludesEveryBillableEntry(t *testing.T) {
	const session = `{"type":"session","id":"session"}
{"type":"message","id":"user","message":{"role":"user","usage":{"input":90}}}
{"type":"message","id":"assistant","timestamp":"2026-12-21T01:00:00Z","message":{"role":"assistant","provider":"p","model":"m","usage":{"input":10,"output":2,"cacheRead":3,"cacheWrite":4}}}
{"type":"message","id":"tool","message":{"role":"toolResult","usage":{"input":5}}}
{"type":"compaction","id":"compact","usage":{"output":6}}
{"type":"branch_summary","id":"summary","usage":{"cacheRead":7}}
{"type":"usage","id":"separate","parentId":7,"provider":"q","model":"n","usage":{"cacheWrite":8,"totalTokens":"unknown"}}
{"type":"message","id":"no-usage","message":{"role":"assistant"}}
`
	got, err := readSessionUsage(strings.NewReader(session))
	if err != nil {
		t.Fatal(err)
	}
	want := []sessionUsageRecord{
		{EntryID: "assistant", Timestamp: "2026-12-21T01:00:00Z", Provider: "p", Model: "m",
			Tokens: sessionTokens{Input: 10, Output: 2, CacheRead: 3, CacheWrite: 4}},
		{EntryID: "tool", Tokens: sessionTokens{Input: 5}},
		{EntryID: "compact", Tokens: sessionTokens{Output: 6}},
		{EntryID: "summary", Tokens: sessionTokens{CacheRead: 7}},
		{EntryID: "separate", Provider: "q", Model: "n", Tokens: sessionTokens{CacheWrite: 8}},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
}

func TestStoredContextUsesLastValidAssistantAfterCompaction(t *testing.T) {
	const header = `{"type":"session","id":"session"}` + "\n"
	const before = `{"type":"message","id":"before","message":{"role":"assistant","usage":{"input":80,"output":20}}}` + "\n"
	const compact = `{"type":"compaction","id":"compact","usage":{"input":50,"output":10}}` + "\n"
	const invalid = `{"type":"message","id":"abort","message":{"role":"assistant","stopReason":"aborted","usage":{"input":60}}}
{"type":"message","id":"error","message":{"role":"assistant","stopReason":"error","usage":{"input":70}}}
{"type":"message","id":"empty","message":{"role":"assistant","usage":{}}}
{"type":"message","id":"tool","message":{"role":"toolResult","usage":{"input":90}}}
{"type":"usage","id":"extra","usage":{"input":120}}` + "\n"
	const after = `{"type":"message","id":"after","message":{"role":"assistant","usage":{"input":10,"output":2,"cacheRead":4,"cacheWrite":1,"totalTokens":18}}}` + "\n"
	const branch = `{"type":"message","id":"before","parentId":null,"message":{"role":"assistant","usage":{"input":80,"output":20}}}
{"type":"compaction","id":"compact","parentId":"before"}
{"type":"message","id":"answer","parentId":"compact","message":{"role":"assistant","usage":{"input":12,"output":3}}}
{"type":"message","id":"branch","parentId":"before","message":{"role":"user","content":"another branch"}}` + "\n"
	cases := []struct {
		name, entries                       string
		modelWindow, wantTokens, wantWindow int
		wantSource                          string
		wantError                           bool
	}{
		{"legacy window is unknown", before + invalid, 0, 0, 0, "", false},
		{"older usage without total tokens", before + invalid, 12000, 100, 12000, "recorded", false},
		{"compacted transcript has no context", before + compact + invalid, 12000, 0, 0, "", false},
		{"valid reply restores context", before + compact + after + invalid, 12000, 18, 12000, "recorded", false},
		{"a sibling compaction does not reset this branch", branch, 12000, 100, 12000, "recorded", false},
		{"context edit clears the branch's last reading", branch + `{"type":"context_edit","id":"edit","parentId":"branch"}` + "\n", 12000, 0, 0, "", false},
		{"a later answer cannot repair a missing parent", strings.Replace(branch, `"parentId":"compact"`, `"parentId":"missing"`, 1) + `{"type":"message","id":"late","parentId":"answer","message":{"role":"assistant","usage":{"input":8}}}` + "\n", 12000, 0, 0, "", false},
		{"a later answer cannot repair an invalid parent", strings.Replace(branch, `"parentId":"compact"`, `"parentId":17`, 1) + `{"type":"message","id":"late","parentId":"answer","message":{"role":"assistant","usage":{"input":8}}}` + "\n", 12000, 0, 0, "", false},
		{"a duplicate nonbilling ID makes its branch ambiguous", branch + `{"type":"label","id":"compact","parentId":"branch"}` + "\n" + `{"type":"message","id":"late","parentId":"answer","message":{"role":"assistant","usage":{"input":8}}}` + "\n", 12000, 0, 0, "", false},
		{"incomplete tail cannot prove context", before + `{"type":"compaction"`, 12000, 0, 0, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, accounting := range []bool{false, true} {
				record := storedConversation{Identity: conversation{ID: "session"}, Model: "fixture/echo", ModelWindow: optionalContextNumber(tc.modelWindow)}
				turns, err := readTurns(strings.NewReader(header+tc.entries), record, accounting)
				if (err != nil) != tc.wantError {
					t.Fatalf("readTurns(accounting=%v): %v", accounting, err)
				}
				c := transcript.LatestContextSnapshot(turns)
				if c == nil || !c.Preferred || c.Unknown != (tc.wantTokens == 0) || c.Tokens != tc.wantTokens || c.Window != tc.wantWindow || c.WindowSource != tc.wantSource {
					t.Fatalf("context (accounting=%v) = %+v", accounting, c)
				}
			}
		})
	}
}

func TestReadSessionUsageDoesNotTreatAnIncompleteTailAsCommitted(t *testing.T) {
	const row = `{"type":"usage","id":"a","usage":{"input":12}}`
	got, err := readSessionUsage(strings.NewReader(row + "\n" + strings.Replace(row, `"a"`, `"b"`, 1)))
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(got) != 1 || got[0].EntryID != "a" {
		t.Fatalf("read with unterminated tail = %+v, %v", got, err)
	}
}

func TestNativeContextRequiresIDAndExplicitParent(t *testing.T) {
	const header = `{"type":"session","id":"session","version":3}` + "\n"
	const answer = `{"type":"message","id":"answer","parentId":null,"message":{"role":"assistant","usage":{"input":10,"output":2}}}` + "\n"
	for name, entries := range map[string]string{
		"missing leaf ID": answer + `{"type":"label","parentId":"answer"}` + "\n",
		"missing parent":  strings.Replace(answer, `,"parentId":null`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			record := storedConversation{Identity: conversation{ID: "session"}, ModelWindow: 12000}
			turns, err := readTurns(strings.NewReader(header+entries), record, true)
			if err != nil || len(turns) != 2 || turns[0].InTok != 10 {
				t.Fatalf("context-only validation lost billed usage: %+v, %v", turns, err)
			}
			if c := transcript.LatestContextSnapshot(turns); c == nil || !c.Unknown {
				t.Fatalf("incomplete native lineage reported a context: %+v", c)
			}
		})
	}
}

func TestReadSessionUsageRefusesDuplicateUsageEntry(t *testing.T) {
	const row = `{"type":"usage","id":"a","usage":{"input":12}}`
	got, err := readSessionUsage(strings.NewReader(row + "\n" + row + "\n"))
	if err == nil || len(got) != 1 || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("read with duplicate usage entry = %+v, %v", got, err)
	}
}
