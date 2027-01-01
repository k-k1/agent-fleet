package sessionx

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// liveStub is a kind with a live handle: the real agent with LiveContext answered by the test.
type liveStub struct {
	agents.Agent
	lc agents.LiveContext
	ok bool
}

func (s liveStub) LiveContext(string) (agents.LiveContext, bool) { return s.lc, s.ok }

func TestOverlayLiveUsage(t *testing.T) {
	zero, five := 0.0, 5.0
	base, _ := agentreg.Lookup(session.KindKiro)
	cases := []struct {
		name        string
		lc          agents.LiveContext
		ok          bool
		previous    *usagex.ContextUsage
		wantCtx     bool
		wantCredits float64
	}{
		{"no live handle leaves usage unchanged", agents.LiveContext{}, false, nil, false, 7},
		{"metered credits replace, even a live 0", agents.LiveContext{Tokens: 10, Window: 100, Pct: 10, WindowSource: "estimated", Model: "kiro-m", Credits: &zero}, true, nil, true, 0},
		{"a reported figure replaces", agents.LiveContext{Tokens: 10, Window: 100, Pct: 10, WindowSource: "recorded", Credits: &five}, true, &usagex.ContextUsage{Tokens: 8}, true, 5},
		{"an unmetered kind keeps the existing credits", agents.LiveContext{Tokens: 10, Window: 100, Pct: 10}, true, nil, true, 7},
		{"unknown live context clears a stale reading", agents.LiveContext{Unknown: true, Credits: &five}, true, &usagex.ContextUsage{Tokens: 8}, false, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer agentreg.SwapForTest(session.KindKiro, liveStub{Agent: base, lc: c.lc, ok: c.ok})()
			var u sessionUsage
			u.Context = c.previous
			u.Cumulative.Credits = 7
			overlayLiveUsage(session.Meta{Kind: session.KindKiro, Name: "n"}, &u)
			if (u.Context != nil) != c.wantCtx {
				t.Fatalf("context = %v, want present=%v", u.Context, c.wantCtx)
			}
			if u.Cumulative.Credits != c.wantCredits {
				t.Errorf("credits = %v, want %v", u.Cumulative.Credits, c.wantCredits)
			}
			if c.wantCtx && (u.Context.Tokens != c.lc.Tokens || u.Context.Fresh != c.lc.Tokens ||
				u.Context.Window != c.lc.Window || u.Context.Pct != c.lc.Pct ||
				u.Context.WindowSource != c.lc.WindowSource || u.Context.Model != c.lc.Model) {
				t.Errorf("context = %+v, want the live figures %+v", u.Context, c.lc)
			}
		})
	}
}

type nonblockingContextStub struct{ agents.Agent }

func (nonblockingContextStub) TryLiveContext(string) (agents.LiveContext, bool) {
	return agents.LiveContext{Unknown: true}, true
}

func TestOverlayNonblockingLiveUsage(t *testing.T) {
	m := session.Meta{Kind: session.KindPi, Name: "n"}
	base, _ := agentreg.Lookup(m.Kind)
	defer agentreg.SwapForTest(m.Kind, nonblockingContextStub{Agent: base})()
	u := sessionUsage{Context: &usagex.ContextUsage{Tokens: 25}}
	overlayLiveUsage(m, &u)
	if u.Context == nil {
		t.Fatal("the shared pass read the response-time snapshot")
	}
	overlayNonblockingLiveUsage(m, &u)
	if u.Context != nil {
		t.Fatalf("response retained an unknown context: %+v", u.Context)
	}
}

func TestStoppedPiContextUsesNativeCompactionBoundary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "pi-context", Dir: t.TempDir(), Kind: session.KindPi, Driver: session.DriverManaged, Title: "Context fixture"}
	dir := filepath.Join(paths.AgentStateDir(), "pi-sessions", session.UUID(m.Dir, m.Name))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"identity":{"id":"conversation","file":"native.jsonl"},"route":{"route":"gemini-api","connection":"fixture"},"model":"google/gemini-4-hydrogen","modelWindow":1000}`
	if err := os.WriteFile(filepath.Join(dir, "conversation.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	const compacted = `{"type":"session","id":"conversation"}
{"type":"message","id":"before","message":{"role":"assistant","content":"before","usage":{"input":80,"output":20}}}
{"type":"compaction","id":"compact","usage":{"input":50,"output":10}}
`
	const answer = `{"type":"message","id":"after","message":{"role":"assistant","content":"after","usage":{"input":25,"output":5}}}` + "\n"
	for _, resumed := range []bool{false, true} {
		var wantTokens, wantIn, wantOut int
		history := compacted
		if resumed {
			history += answer
			wantTokens, wantIn, wantOut = 30, 155, 35
		} else {
			wantIn, wantOut = 130, 30
		}
		if err := os.WriteFile(filepath.Join(dir, "native.jsonl"), []byte(history), 0600); err != nil {
			t.Fatal(err)
		}
		// The session context is supplied even when this poll has no new turns.
		recorder := httptest.NewRecorder()
		handleGenericMessages(recorder, httptest.NewRequest("GET", "/messages?since=2", nil), m, false, "idle")
		var page struct{ Context *transcript.Context }
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil || page.Context == nil || !page.Context.Preferred || page.Context.Tokens != wantTokens || page.Context.Unknown == resumed {
			t.Fatalf("stopped messages context = %+v, %v", page.Context, err)
		}
		u := completeUsage(m, mainUsage.get(m, time.Now()))
		if u.Cumulative.InTok != wantIn || u.Cumulative.OutTok != wantOut {
			t.Fatalf("billing usage changed: %+v", u.Cumulative)
		}
		td, _ := AgentOf(m.Kind).Transcript(m)
		card := foldOverviewFacts(td.Turns)
		if !resumed {
			if u.Context != nil || card.ctx != nil {
				t.Fatalf("older usage leaked into context: usage=%+v, card=%+v", u.Context, card.ctx)
			}
		} else if u.Context == nil || u.Context.Tokens != wantTokens || u.Context.Window != 1000 || u.Context.WindowSource != "recorded" || card.ctx == nil || card.ctx.Fresh != wantTokens || card.ctx.Window != 1000 {
			t.Fatalf("post-compaction context: usage=%+v, card=%+v", u.Context, card.ctx)
		}
	}
	stubOverviewTranscript(t, func(m session.Meta) (agents.TranscriptData, bool) {
		return AgentOf(m.Kind).Transcript(m)
	})
	overviewFactsFor(m, true)
	waitOverviewFactsIdle(t)
	before := overviewFactsFor(m, true)
	if before.ctx == nil || before.say != "after" || len(before.spends) == 0 {
		t.Fatalf("failed to warm the overview: %+v", before)
	}
	if err := os.WriteFile(filepath.Join(dir, "native.jsonl"), []byte(`{"type":"session","id":"wrong"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if f := overviewFactsFor(m, false); f.ctx != nil {
		t.Fatalf("the stopping overview reused the live snapshot: %+v", f.ctx)
	}
	waitOverviewFactsIdle(t)
	after := overviewFactsFor(m, false)
	if after.ctx != nil || after.say != before.say || len(after.spends) != len(before.spends) {
		t.Fatalf("unreadable history did not clear only the overview context: %+v", after)
	}
	path := filepath.Join(dir, "native.jsonl")
	if err := os.WriteFile(path, []byte(compacted+answer), 0600); err != nil {
		t.Fatal(err)
	}
	m = stampHalted(m, false, false)
	overviewFactsFor(m, false)
	waitOverviewFactsIdle(t)
	if f := overviewFactsFor(m, false); f.ctx == nil || f.ctx.Fresh != 30 {
		t.Fatalf("first stop never cached a complete reading: %+v", f.ctx)
	}
	const nextAnswer = `{"type":"message","id":"next","message":{"role":"assistant","content":"after restart","usage":{"input":40,"output":2}}}` + "\n"
	if err := os.WriteFile(path, []byte(compacted+answer+nextAnswer), 0600); err != nil {
		t.Fatal(err)
	}
	// The list never observed the restart between these two stops.
	m = stampHalted(m, false, false)
	if f := overviewFactsFor(m, false); f.ctx != nil {
		t.Fatalf("the second stop returned the previous generation's context: %+v", f.ctx)
	}
	waitOverviewFactsIdle(t)
	if f := overviewFactsFor(m, false); f.ctx == nil || f.ctx.Fresh != 42 {
		t.Fatalf("the second stop did not refresh the overview: %+v", f.ctx)
	}

	recordProcessStarted(m)
	const lastAnswer = `{"type":"message","id":"last","message":{"role":"assistant","content":"before exit","usage":{"input":49,"output":2}}}` + "\n"
	if err := os.WriteFile(path, []byte(compacted+answer+nextAnswer+lastAnswer), 0600); err != nil {
		t.Fatal(err)
	}
	// This run ended on its own before any list poll saw it alive.
	if f := overviewFactsFor(m, false); f.ctx != nil || f.say == "" || len(f.spends) == 0 {
		t.Fatalf("the unobserved run left stale context or lost the previous answer: %+v", f)
	}
	waitOverviewFactsIdle(t)
	if f := overviewFactsFor(m, false); f.ctx == nil || f.ctx.Fresh != 51 || f.say != "before exit" {
		t.Fatalf("the unobserved run did not refresh the stopped overview: %+v", f)
	}
}

func TestJoinedUsagePassSuppressesEarlierSavedContext(t *testing.T) {
	m := session.Meta{Name: "pi-joined-pass", Kind: session.KindPi}
	u := sessionUsage{
		Context: &usagex.ContextUsage{Tokens: 80}, savedContext: true,
		Cumulative: cumulativeUsage{InTok: 75, OutTok: 5},
	}
	request := time.Now()
	p := &usagePass{res: map[string]usagePassRow{
		usagePassKey(m): {usage: u, readAt: request.Add(-time.Second)},
	}}
	rows, pending := p.collect([]session.Meta{m}, request)
	if pending != 0 || len(rows) != 1 || rows[0].Context != nil || rows[0].Cumulative != u.Cumulative {
		t.Fatalf("joined pass kept stale context or changed cumulative usage: %+v, pending=%d", rows, pending)
	}
	p.res[usagePassKey(m)] = usagePassRow{usage: u, readAt: request}
	rows, pending = p.collect([]session.Meta{m}, request)
	if pending != 0 || len(rows) != 1 || rows[0].Context == nil || rows[0].Context.Tokens != 80 {
		t.Fatalf("fresh pass dropped its saved context: %+v, pending=%d", rows, pending)
	}
	partial := AggregateUsage([]transcript.Turn{{Role: "assistant", InTok: 75, OutTok: 5,
		ContextSnapshot: &transcript.Context{Tokens: 80, Window: 1000, Incomplete: true}}})
	if partial.Context != nil || partial.Cumulative.InTok != 75 || partial.Cumulative.OutTok != 5 {
		t.Fatalf("a provisional usage snapshot changed context or billing: %+v", partial)
	}
}
