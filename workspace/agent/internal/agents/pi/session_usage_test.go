package pi

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestReadSessionUsageIncludesEveryBillableEntry(t *testing.T) {
	const session = `{"type":"session","id":"session"}
{"type":"message","id":"user","message":{"role":"user","usage":{"input":90}}}
{"type":"message","id":"assistant","timestamp":"2026-12-21T01:00:00Z","message":{"role":"assistant","provider":"p","model":"m","usage":{"input":10,"output":2,"cacheRead":3,"cacheWrite":4}}}
{"type":"message","id":"tool","message":{"role":"toolResult","usage":{"input":5}}}
{"type":"compaction","id":"compact","usage":{"output":6}}
{"type":"branch_summary","id":"summary","usage":{"cacheRead":7}}
{"type":"usage","id":"separate","provider":"q","model":"n","usage":{"cacheWrite":8}}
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

func TestReadSessionUsageDoesNotTreatAnIncompleteTailAsCommitted(t *testing.T) {
	const row = `{"type":"usage","id":"a","usage":{"input":12}}`
	got, err := readSessionUsage(strings.NewReader(row + "\n" + strings.Replace(row, `"a"`, `"b"`, 1)))
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(got) != 1 || got[0].EntryID != "a" {
		t.Fatalf("read with unterminated tail = %+v, %v", got, err)
	}
}

func TestReadSessionUsageRefusesDuplicateUsageEntry(t *testing.T) {
	const row = `{"type":"usage","id":"a","usage":{"input":12}}`
	got, err := readSessionUsage(strings.NewReader(row + "\n" + row + "\n"))
	if err == nil || len(got) != 1 || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("read with duplicate usage entry = %+v, %v", got, err)
	}
}
