package sessionx

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func TestCodexForkMirrorPagesAndUsage(t *testing.T) {
	isolateAgentState(t)
	const parent = "019f9830-aaaa-7b43-a606-f61767644baa"
	const child = "019f9830-bbbb-7b43-a606-f61767644bbb"
	m := session.Meta{Name: "fork", Kind: session.KindCodex, Driver: session.DriverManaged, Dir: t.TempDir(), Title: "Fork"}
	codex.RememberSid(session.UUID(m.Dir, m.Name), child)
	dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "13")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(id, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "rollout-sample-"+id+".jsonl"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	exchange := func(id string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"task_started","turn_id":%[1]q}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%[1]q}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"reply"}]}}
{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":10,"output_tokens":2}}}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":%[1]q}}
`, id)
	}
	src := `{"type":"session_meta","payload":{"id":"` + parent + `"}}` + "\n"
	for i := range 26 {
		src += exchange(strconv.Itoa(i))
	}
	header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}}}`+"\n", child, parent, strings.Count(src, "\n"), len(src))
	type page struct {
		Messages          []transcript.Turn
		Cursor, FirstLine int
		HasMore, Reset    bool
		MissingPrefix     bool
	}
	read := func(query string) page {
		t.Helper()
		rec := httptest.NewRecorder()
		handleGenericMessages(rec, httptest.NewRequest("GET", "/messages?limit=50&"+query, nil), m, false, "idle")
		var p page
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
			t.Fatalf("messages: %d %v", rec.Code, err)
		}
		return p
	}

	write(child, header+exchange("local"))
	partial := read("tail=1")
	if !partial.MissingPrefix || len(partial.Messages) != 2 || partial.Messages[0].Text != "local" {
		t.Fatalf("partial page: missingPrefix=%t messages=%d", partial.MissingPrefix, len(partial.Messages))
	}
	since := "since=" + strconv.Itoa(partial.Cursor)
	if next := read(since); next.Reset || next.Cursor != partial.Cursor || len(next.Messages) > 1 {
		t.Fatal("local poll replayed the page")
	}
	write(parent, src+exchange("excluded"))
	tail := read(since)
	if tail.MissingPrefix || !tail.Reset || tail.Cursor != 54 || len(tail.Messages) != 50 || !tail.HasMore || tail.FirstLine != 4 {
		t.Fatalf("recovered page: missingPrefix=%t reset=%t cursor=%d messages=%d first=%d", tail.MissingPrefix, tail.Reset, tail.Cursor, len(tail.Messages), tail.FirstLine)
	}
	older := read("before=" + strconv.Itoa(tail.FirstLine))
	if older.HasMore || len(older.Messages) != 4 {
		t.Fatalf("older page: messages=%d hasMore=%t", len(older.Messages), older.HasMore)
	}
	all := append(older.Messages, tail.Messages...)
	for i, msg := range all {
		want := strconv.Itoa(i / 2)
		if i >= 52 {
			want = "local"
		}
		if msg.AnchorID != want || i > 0 && msg.Idx <= all[i-1].Idx {
			t.Fatalf("message %d: idx=%d anchor=%q, want %q", i, msg.Idx, msg.AnchorID, want)
		}
	}

	_, load := UsageSourceOf(m)
	billed, fresh := load()
	if !fresh || len(TextTurns(m)) != 54 {
		t.Fatal("stale usage or incomplete search transcript")
	}
	for _, turns := range [][]transcript.Turn{billed, UsageTurns(m)} {
		if got := AggregateUsage(turns).Cumulative; got.Turns != 1 || got.Spend != 12 {
			t.Fatalf("child billed inherited turns: %+v", got)
		}
	}
	write(child, header+exchange("local")+exchange("next"))
	if delta := read("since=54"); len(delta.Messages) != 2 || delta.Messages[0].Text != "next" || delta.Cursor != 56 || delta.Reset {
		t.Fatalf("delta: cursor=%d messages=%d reset=%t", delta.Cursor, len(delta.Messages), delta.Reset)
	}
}
