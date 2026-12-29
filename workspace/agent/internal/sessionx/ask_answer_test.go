package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func pickOne(options ...string) transcript.Question {
	q := transcript.Question{Header: "Pick one", Question: "Pick one"}
	for _, o := range options {
		q.Options = append(q.Options, transcript.Option{Label: o, Description: "Option " + o})
	}
	return q
}

func TestAskOfferOf(t *testing.T) {
	type in struct {
		m     session.Meta
		alive bool
		a     Ask
		q     *transcript.Question
	}
	for name, c := range map[string]struct {
		change func(*in)
		ok     bool
	}{
		"a question":                {func(*in) {}, true},
		"in a terminal of claude":   {func(x *in) { x.m.Kind, x.m.Driver = session.KindClaude, "" }, true},
		"in another terminal":       {func(x *in) { x.m.Driver = "" }, false},
		"stopped":                   {func(x *in) { x.alive = false }, false},
		"a plan":                    {func(x *in) { x.a.Kind = "plan" }, false},
		"a tool approval":           {func(x *in) { x.a.Permission = true }, false},
		"no id":                     {func(x *in) { x.a.ID = "" }, false},
		"a session without a birth": {func(x *in) { x.m.CreatedAt = "" }, false},
		"a form":                    {func(x *in) { x.a.Questions = append(x.a.Questions, pickOne("C")) }, false},
		"several choices":           {func(x *in) { x.q.MultiSelect = true }, false},
		"free text alone":           {func(x *in) { x.q.Options = nil }, false},
		"an empty question":         {func(x *in) { x.q.Question = " \n" }, false},
		"lines and an emoji":        {func(x *in) { x.q.Question = "One\n\ttwo 👩‍💻" }, true},
		"too long":                  {func(x *in) { x.q.Question = strings.Repeat("あ", maxAskQuestion+1) }, false},
		"text turned around":        {func(x *in) { x.q.Question = "Delete \u202egnihton" }, false},
		"hidden text in the header": {func(x *in) { x.q.Header = "a\u200bb" }, false},
		"a hidden label":            {func(x *in) { x.q.Options[1].Label = "A\u2060" }, false},
		"a control in a detail":     {func(x *in) { x.q.Options[1].Description = "a\x1b[8m" }, false},
		"an empty label":            {func(x *in) { x.q.Options[1].Label = " " }, false},
		"labels that look the same": {func(x *in) { x.q.Options[1].Label = " A " }, false},
		"a preview to compare":      {func(x *in) { x.q.Options[1].Preview = "code" }, false},
		"a long label":              {func(x *in) { x.q.Options[1].Label = strings.Repeat("x", maxAskLabel+1) }, false},
		"many options":              {func(x *in) { *x.q = pickOne(strings.Split("abcdefghijk", "")...) }, false},
	} {
		x := in{m: session.Meta{Name: "s1", CreatedAt: "c1", Kind: session.KindCodex, Driver: session.DriverManaged}, alive: true,
			a: Ask{Kind: "question", ID: "ask-1", Questions: []transcript.Question{pickOne("A", "B")}}}
		x.q = &x.a.Questions[0]
		c.change(&x)
		o, ok := AskOfferOf(x.m, x.alive, x.a)
		if ok != c.ok {
			t.Errorf("%s: %v", name, ok)
		}
		if ok && (o.Session != "s1" || o.Created != "c1" || o.AskID != "ask-1" || o.Question != x.q.Question || len(o.Choices) != 2) {
			t.Errorf("%s: %+v", name, o)
		}
	}
}

// askDriver has a running handle and nothing else: resuming one would panic.
type askDriver struct {
	agents.Driver
	h agents.ThreadHandle
}

func (d askDriver) LiveHandle(session.Meta) (agents.ThreadHandle, bool) { return d.h, d.h != nil }

func TestAnswerManagedAsk(t *testing.T) {
	for name, c := range map[string]struct {
		change func(o *AskOffer, m *session.Meta, h *fakeHandle)
		gone   bool
		want   error
		sent   bool
	}{
		"answered":        {want: nil, sent: true},
		"another asking":  {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.AskID = "ask-0" }, want: ErrAskStale},
		"other words":     {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Question = "Pick 1" }, want: ErrAskStale},
		"another header":  {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Header = "x" }, want: ErrAskStale},
		"another option":  {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Choices[0].Label = "C" }, want: ErrAskStale},
		"another session": {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Created = "c0" }, want: ErrAskStale},
		"archived":        {change: func(_ *AskOffer, m *session.Meta, _ *fakeHandle) { m.Archived = true }, want: ErrAskStale},
		"retired":         {change: func(_ *AskOffer, m *session.Meta, _ *fakeHandle) { m.RetiredAt = "t" }, want: ErrAskStale},
		"nothing pending": {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.snap.Interaction = nil }, want: ErrAskStale},
		"a tool approval": {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.snap.Interaction.Permission = true }, want: ErrAskStale},
		"not running":     {gone: true, want: ErrAskStale},
		"settled meanwhile": {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) {
			h.respErr = fmt.Errorf("x: %w", agents.ErrInteractionNotPending)
		}, want: ErrAskStale, sent: true},
		"the connection broke": {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.respErr = errors.New("EOF") }, want: ErrAskUnknown, sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			withTempHome(t)
			m := session.Meta{Name: "asker", CreatedAt: "c1", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
			h := &fakeHandle{snap: agents.ThreadSnapshot{Interaction: &agents.Interaction{ID: "ask-1", Kind: agents.InteractionQuestion, Questions: []transcript.Question{pickOne("A", "B")}}}}
			o := AskOffer{Session: m.Name, Created: "c1", AskID: "ask-1", Header: "Pick one", Question: "Pick one",
				Choices: []AskChoice{{"A", "Option A"}, {"B", "Option B"}}}
			if c.change != nil {
				c.change(&o, &m, h)
			}
			session.WriteMeta(m)
			d := askDriver{h: h}
			if c.gone {
				d.h = nil
			}
			prev := managedDrivers[session.KindCodex]
			managedDrivers[session.KindCodex] = d
			t.Cleanup(func() { managedDrivers[session.KindCodex] = prev })
			if err := AnswerAsk(context.Background(), o, 1); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if (h.responded != nil) != c.sent {
				t.Fatalf("sent = %+v", h.responded)
			}
			if c.sent && (h.responded.ID != "ask-1" || h.responded.Decision != agents.DecisionAnswer || h.responded.Answers[0].Options[0] != 1) {
				t.Errorf("sent = %+v", h.responded)
			}
		})
	}
}

// terminalAsk is a claude terminal that waits on a question with the options A, B and C. The fake
// dialog follows the keys: the file "row" is its highlight (from 1), and Enter takes it away.
func terminalAsk(t *testing.T, s tmuxScreen) (o AskOffer, sid string, sent func() []string) {
	t.Helper()
	m, sid := planFileEnv(t, "")
	m.CreatedAt = "c1"
	session.WriteMeta(m)
	raw, err := json.Marshal([]transcript.Question{pickOne("A", "B", "C")})
	if err != nil {
		t.Fatal(err)
	}
	status.Persist(sid, "question")
	status.WritePendingQuestionCall(sid, raw, "toolu_1")
	a, ok := PendingAskOf(m, true)
	if !ok {
		t.Fatal("no question")
	}
	if o, ok = AskOfferOf(m, true, a); !ok {
		t.Fatalf("no offer of %+v", a)
	}
	rule := strings.Repeat("─", 60)
	s.screen = rule + "\n ☐ Pick one\n\nPick one\n\n  1. A\n     Option A\n  2. B\n     Option B\n  3. C\n     Option C\n  4. Type something.\n" + rule + "\n  5. Chat about this\n\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"
	if s.capture == "" {
		s.capture = `r=$(cat row 2>/dev/null || echo 1); [ "$r" = gone ] || sed "s/^  $r\./❯ $r./" screen`
	}
	if s.send == "" {
		s.send = fakeDialogKeys
	}
	return o, sid, s.install(t)
}

const fakeDialogKeys = `r=$(cat row 2>/dev/null || echo 1); case $key in Down) echo $((r+1)) >row;; Up) echo $((r-1)) >row;; Enter) echo gone >row;; esac`

func TestAnswerTerminalAsk(t *testing.T) {
	was := keyGapPause
	keyGapPause = func(time.Duration) {}
	t.Cleanup(func() { keyGapPause = was })
	at := func(row string) string {
		return `[ -e row ] || echo ` + row + ` >row; r=$(cat row); [ "$r" = gone ] || sed "s/^  $r\./❯ $r./" screen`
	}
	for name, c := range map[string]struct {
		screen tmuxScreen
		choice int
		before func(sid string, o *AskOffer)
		want   error
		keys   string
	}{
		"the first":                {choice: 0, keys: "%3 Enter"},
		"the last":                 {choice: 2, keys: "%3 Down,%3 Down,%3 Enter"},
		"up from a moved one":      {screen: tmuxScreen{capture: at("3")}, choice: 1, keys: "%3 Up,%3 Enter"},
		"beside a split":           {screen: tmuxScreen{split: true}, choice: 0, keys: "%3 Enter"},
		"no dialog on the screen":  {screen: tmuxScreen{capture: "echo busy"}, want: ErrAskScreen},
		"no screen":                {screen: tmuxScreen{capture: "exit 1"}, want: ErrAskScreen},
		"in copy mode":             {screen: tmuxScreen{panes: `sed 's/^%3 0/%3 1/' launched`}, want: ErrAskScreen},
		"the highlight stays":      {screen: tmuxScreen{send: ":"}, choice: 1, want: ErrAskScreen, keys: "%3 Down"},
		"the dialog stays":         {screen: tmuxScreen{send: ":"}, choice: 0, want: ErrAskUnknown, keys: "%3 Enter"},
		"unreadable after the key": {screen: tmuxScreen{capture: `[ ! -e row ] || exit 1; sed "s/^  1\./❯ 1./" screen`}, choice: 0, want: ErrAskUnknown, keys: "%3 Enter"},
		"asked again in the same words": {before: func(sid string, _ *AskOffer) {
			raw, _, _ := status.PendingQuestionCall(sid)
			status.WritePendingQuestionCall(sid, raw, "toolu_2")
		}, want: ErrAskStale},
		"answered elsewhere":    {before: func(sid string, _ *AskOffer) { status.RemovePendingQuestion(sid) }, want: ErrAskStale},
		"another session":       {before: func(_ string, o *AskOffer) { o.Created = "c0" }, want: ErrAskStale},
		"a choice it lacks":     {choice: 3, want: ErrAskStale},
		"replaced in the moves": {choice: 1, screen: tmuxScreen{send: fakeDialogKeys + `; [ "$key" != Down ] || rm -f "$PENDING"`}, want: ErrAskStale, keys: "%3 Down"},
	} {
		t.Run(name, func(t *testing.T) {
			o, sid, sent := terminalAsk(t, c.screen)
			t.Setenv("PENDING", filepath.Join(paths.AgentStateDir(), "pending-question", sid+".json"))
			if c.before != nil {
				c.before(sid, &o)
			}
			if err := AnswerAsk(context.Background(), o, c.choice); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if got := strings.Join(sent(), ","); got != c.keys {
				t.Errorf("keys = %q, want %q", got, c.keys)
			}
		})
	}
}

// A stop or the Console's own keys hold the terminal: nothing is typed beside them.
func TestAnswerTerminalAskWaitsForOtherKeys(t *testing.T) {
	o, _, sent := terminalAsk(t, tmuxScreen{})
	gate := planKeyGate(o.Session)
	gate.RLock()
	err := AnswerAsk(context.Background(), o, 0)
	gate.RUnlock()
	if !errors.Is(err, ErrAskScreen) || len(sent()) != 0 {
		t.Errorf("%v %v", err, sent())
	}
	if err := AnswerAsk(context.Background(), o, 0); err != nil {
		t.Error(err)
	}
}
