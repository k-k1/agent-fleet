package sessionx

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
		"in a terminal":             {func(x *in) { x.m.Kind, x.m.Driver = session.KindClaude, "" }, false},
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
		policy bool
		want   error
		sent   bool
	}{
		"answered":          {want: nil, sent: true},
		"another asking":    {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.AskID = "ask-0" }, want: ErrAskStale},
		"other words":       {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Question = "Pick 1" }, want: ErrAskStale},
		"another header":    {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Header = "x" }, want: ErrAskStale},
		"another option":    {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Choices[0].Label = "C" }, want: ErrAskStale},
		"another session":   {change: func(o *AskOffer, _ *session.Meta, _ *fakeHandle) { o.Created = "c0" }, want: ErrAskStale},
		"archived":          {change: func(_ *AskOffer, m *session.Meta, _ *fakeHandle) { m.Archived = true }, want: ErrAskStale},
		"retired":           {change: func(_ *AskOffer, m *session.Meta, _ *fakeHandle) { m.RetiredAt = "t" }, want: ErrAskStale},
		"nothing pending":   {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.snap.Interaction = nil }, want: ErrAskStale},
		"a tool approval":   {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.snap.Interaction.Permission = true }, want: ErrAskStale},
		"not running":       {gone: true, want: ErrAskStale},
		"no longer allowed": {policy: true, want: ErrAskRefused},
		"settled meanwhile": {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) {
			h.respErr = fmt.Errorf("x: %w", agents.ErrInteractionNotPending)
		}, want: ErrAskStale, sent: true},
		"refused by the runtime": {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.respErr = agents.ReplyNotTaken(errors.New("400")) }, want: ErrAskRefused, sent: true},
		"the connection broke":   {change: func(_ *AskOffer, _ *session.Meta, h *fakeHandle) { h.respErr = errors.New("EOF") }, want: ErrAskUnknown, sent: true},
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
			if c.policy {
				usePolicy(t, zenOnly)
			}
			wasAlive := managedAlive
			managedAlive = func(session.Meta) bool { return !c.gone }
			t.Cleanup(func() { managedAlive = wasAlive })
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

// endsTurn is a runtime whose turn ends before its Respond returns.
type endsTurn struct {
	*fakeHandle
	end func()
}

func (h endsTurn) Respond(r agents.InteractionReply) error { h.end(); return h.fakeHandle.Respond(r) }

func TestAnswerAskBesideOthers(t *testing.T) {
	withTempHome(t)
	m := session.Meta{Name: "asker", CreatedAt: "c1", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	session.WriteMeta(m)
	sid := session.UUID(m.Dir, m.Name)
	h := &fakeHandle{snap: agents.ThreadSnapshot{Interaction: &agents.Interaction{ID: "ask-1", Kind: agents.InteractionQuestion, Questions: []transcript.Question{pickOne("A", "B")}}}}
	o := AskOffer{Session: m.Name, Created: "c1", AskID: "ask-1", Header: "Pick one", Question: "Pick one", Choices: []AskChoice{{"A", "Option A"}, {"B", "Option B"}}}
	wasAlive, prev := managedAlive, managedDrivers[session.KindCodex]
	managedAlive = func(session.Meta) bool { return true }
	t.Cleanup(func() { managedAlive, managedDrivers[session.KindCodex] = wasAlive, prev })

	managedDrivers[session.KindCodex] = askDriver{h: h}
	gate := retireGate(m.Name)
	gate.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	err := AnswerAsk(ctx, o, 1)
	cancel()
	gate.Unlock()
	if !errors.Is(err, ErrAskRefused) || h.responded != nil {
		t.Errorf("beside a retire: %v, sent %+v", err, h.responded)
	}
	if err := AnswerAsk(ctx, o, 1); !errors.Is(err, ErrAskRefused) || h.responded != nil {
		t.Errorf("after the wait: %v, sent %+v", err, h.responded)
	}

	for end, want := range map[string]string{"": "working", "idle": "idle"} {
		status.Persist(sid, "question")
		managedDrivers[session.KindCodex] = askDriver{h: endsTurn{h, func() {
			if end != "" {
				status.Persist(sid, end)
			}
		}}}
		if err := AnswerAsk(context.Background(), o, 1); err != nil {
			t.Fatal(err)
		}
		if st, _ := status.Read(sid); st.State != want {
			t.Errorf("the turn's end %q left %q, want %q", end, st.State, want)
		}
	}
	// The runtime writes the end down first and lets go of its question after.
	status.PersistTurnEnd(sid, "idle")
	managedDrivers[session.KindCodex] = askDriver{h: h}
	if err := AnswerAsk(context.Background(), o, 1); err != nil {
		t.Fatal(err)
	}
	if st, _ := status.Read(sid); !st.TurnEnd {
		t.Errorf("an end from before the answer became %+v", st)
	}
	status.Remove(sid)
	if err := AnswerAsk(context.Background(), o, 1); err != nil {
		t.Fatal(err)
	}
	if st, ok := status.Read(sid); ok {
		t.Errorf("a stopped session got the state %+v", st)
	}
	// Neither the retire gate nor its wait is held while the runtime is written to.
	managedDrivers[session.KindCodex] = askDriver{h: endsTurn{h, func() {
		if !gate.TryLock() {
			t.Error("a retire has to wait for the runtime")
			return
		}
		gate.Unlock()
	}}}
	if err := AnswerAsk(context.Background(), o, 1); err != nil {
		t.Fatal(err)
	}
}
