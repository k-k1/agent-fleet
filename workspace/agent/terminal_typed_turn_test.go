package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// A prompt typed straight into a cursor terminal goes through no send and no hook. Its turn start
// must be told with the transcript that shows it, or a queue run's answer read takes its answer for
// the run's.
func TestTypedPromptIsATurnStartOnceTheTranscriptShowsIt(t *testing.T) {
	// The note an empty Enter leaves carries an older mark, which would hide one taken too late.
	for name, emptyFirst := range map[string]bool{"typed-cursor": false, "typed-cursor-empty": true} {
		t.Run(name, func(t *testing.T) { testTypedPrompt(t, name, emptyFirst) })
	}
}

func testTypedPrompt(t *testing.T, name string, emptyFirst bool) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	t.Cleanup(sessionx.WaitPaneActs) // after the Setenv: a key's act is written to the meta detached
	const chat = "11111111-2222-4333-8444-555555555555"
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCursor}
	session.WriteMeta(m)
	agents.NewSidStore("cursor-sid").Write(session.UUID(m.Dir, name), chat)
	path := filepath.Join(cursor.Home(), "projects", "p", "agent-transcripts", chat, chat+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	add := func(user, answer string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		_, err = f.WriteString(`{"role":"user","message":{"content":[{"type":"text","text":"` + user + `"}]}}
{"role":"assistant","message":{"content":[{"type":"text","text":"` + answer + `"}]}}
{"type":"turn_ended","status":"success"}
`)
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func() (turns int, start string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/sessions/"+name+"/answer-turns", nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		sessionx.HandleSessionAnswerTurns(rec, req)
		var reply struct {
			Messages []any `json:"messages"`
			Turn     *struct {
				StartAt string `json:"startAt"`
			} `json:"turn"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || reply.Turn == nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return len(reply.Messages), reply.Turn.StartAt
	}
	var done atomic.Bool
	typed := func(b string, write func()) {
		t.Helper()
		if !gatedInput(name, &done, write, []byte(b)) {
			t.Fatal("the input was refused")
		}
	}

	add("the task", "Done: the run")
	if emptyFirst {
		typed("\r", func() {})
	}
	before, start := read()
	if before == 0 || start != "" {
		t.Fatalf("control: %d turns, start %q after an Enter that submitted nothing", before, start)
	}
	// The answer can be there as soon as the Enter is in.
	run := time.Now()
	window := agents.PersonEnterWindow
	agents.PersonEnterWindow = 0 // only the notes themselves count here
	defer func() { agents.PersonEnterWindow = window }()
	agents.NotePrompt(name, run)
	typed("something else\r", func() {
		if agents.LastPromptOfRun(name, run) {
			t.Error("the run's prompt is still the last one while the keys go out")
		}
		add("something else", "Done: the person's")
		agents.NotePrompt(name, run) // a run whose Enter went in just before
	})
	if agents.LastPromptOfRun(name, run) {
		t.Error("the run's prompt counts as later than what the person typed")
	}
	after, start := read()
	if after <= before || start == "" {
		t.Fatalf("%d then %d turns, start %q: the typed prompt is shown without its start", before, after, start)
	}
}
