package assistmain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// asker is a fixture whose session s1 waits on a question.
type asker struct {
	*fixture
	replied []string
	reply   func() error
}

func asks(t *testing.T) *asker {
	a := &asker{fixture: setup(t), reply: func() error { return nil }}
	f := fact("session", "question")
	f.Answer = &sessionx.AskOffer{Session: "s1", Created: "c1", AskID: "ask-1", Question: "Pick one", Choices: []sessionx.AskChoice{{Label: "A"}, {Label: "B"}}}
	a.own.Facts = []assistfacts.Fact{f}
	a.wire(a.k)
	return a
}

func (a *asker) wire(k *Keeper) {
	var mu sync.Mutex
	k.Reply = func(ctx context.Context, o sessionx.AskOffer, choice int) error {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.replied = append(a.replied, o.AskID+":"+o.Choices[choice].Label)
		return a.reply()
	}
}

func (a *asker) press() AnswerPress {
	a.Helper()
	v := a.open()
	if len(v.Questions) != 1 || len(v.Given) != 0 {
		a.Fatalf("questions %+v, given %+v", v.Questions, v.Given)
	}
	return AnswerPress{Ask: v.Questions[0].Ask, Choice: 1, Label: "B"}
}

func TestAnAnswerGoesOutOnce(t *testing.T) {
	for name, c := range map[string]struct {
		reply error
		state string
	}{"sent": {nil, AnswerSent}, "unknown": {sessionx.ErrAskUnknown, AnswerUnknown}} {
		t.Run(name, func(t *testing.T) {
			a := asks(t)
			p := a.press()
			a.reply = func() error { return c.reply }
			// The member's page can go away at once.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			out, err := a.k.Answer(ctx, p)
			if err != nil || out.Session != "s1" || out.State != c.state || out.Receipt == "" {
				t.Fatalf("%+v %v", out, err)
			}
			v := a.open()
			if len(v.Questions) != 0 || len(v.Given) != 1 || v.Given[0] != (Given{Key: "session:question", Version: "v", Label: "B", State: c.state}) {
				t.Errorf("questions %+v, given %+v", v.Questions, v.Given)
			}
			p.Choice, p.Label = 0, "A"
			if _, err := a.k.Answer(context.Background(), p); !errors.Is(err, ErrGiven) || len(a.replied) != 1 {
				t.Errorf("again: %v, replied %v", err, a.replied)
			}
			// The same words asked again are another asking.
			a.own.Facts[0].Answer.AskID = "ask-2"
			if a.press(); len(a.replied) != 1 {
				t.Error(a.replied)
			}
		})
	}
}

func TestAnAnswerThatDidNotGoOutCanBePressedAgain(t *testing.T) {
	for _, refused := range []error{sessionx.ErrAskStale, sessionx.ErrAskRefused} {
		a := asks(t)
		p := a.press()
		a.reply = func() error { return refused }
		if _, err := a.k.Answer(context.Background(), p); !errors.Is(err, refused) {
			t.Fatal(err)
		}
		a.reply = func() error { return nil }
		if out, err := a.k.Answer(context.Background(), a.press()); err != nil || out.State != AnswerSent {
			t.Errorf("%+v %v", out, err)
		}
	}
}

// Before anything is sent the press is on disk, so an Agent that dies then does not send it again.
func TestAnAnswerIsWrittenDownFirst(t *testing.T) {
	a := asks(t)
	p := a.press()
	var given []Given
	a.reply = func() error { given = a.open().Given; return nil }
	if _, err := a.k.Answer(context.Background(), p); err != nil || len(given) != 1 || given[0].State != AnswerUnknown {
		t.Errorf("%v %+v", err, given)
	}
}

func TestTwoAgentsAnswerOnce(t *testing.T) {
	a := asks(t)
	p := a.press()
	two := a.keeper(a.k.Path())
	two.Reply = a.k.Reply
	var wg sync.WaitGroup
	for _, k := range []*Keeper{a.k, two, a.k, two} {
		wg.Go(func() { _, _ = k.Answer(context.Background(), p) })
	}
	wg.Wait()
	if len(a.replied) != 1 {
		t.Error(a.replied)
	}
}

func TestAnswersThatCannotBeKeptSendNothing(t *testing.T) {
	for name, body := range map[string]string{"damaged": "{", "without its fields": `[{"id":"x"}]`} {
		a := asks(t)
		p := a.press()
		if err := os.WriteFile(a.k.answersPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.k.Answer(context.Background(), p); err == nil || len(a.replied) != 0 {
			t.Errorf("%s: %v %v", name, err, a.replied)
		}
		if v := a.open(); len(v.Questions) != 0 || len(v.Facts) != 1 {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

func TestAFactSeenEarlierHasNoAnswer(t *testing.T) {
	a := asks(t)
	a.own.Facts[0].Seen = assistfacts.SeenLast
	if v := a.open(); len(v.Questions) != 0 {
		t.Errorf("%+v", v.Questions)
	}
}

func TestAnswerRefusesAPressThatDoesNotFit(t *testing.T) {
	a := asks(t)
	for name, change := range map[string]func(*AnswerPress){
		"another label": func(p *AnswerPress) { p.Label = "A" },
		"no choice":     func(p *AnswerPress) { p.Choice = -1 },
		"past the last": func(p *AnswerPress) { p.Choice = 2 },
		"no asking":     func(p *AnswerPress) { p.Ask.AskID = "" },
	} {
		p := a.press()
		change(&p)
		if _, err := a.k.Answer(context.Background(), p); !errors.Is(err, ErrBadAnswer) {
			t.Errorf("%s: %v", name, err)
		}
	}
	rec := httptest.NewRecorder()
	handleAnswer(rec, httptest.NewRequest(http.MethodPost, "/assistant/answer", strings.NewReader(`{}`)), a.k)
	if rec.Code != http.StatusForbidden || len(a.replied) != 0 {
		t.Errorf("without a signature: %d %s, %v", rec.Code, rec.Body, a.replied)
	}
}

// A press whose outcome is not known keeps its asking from a second one however long that waits, and
// also when the session is away meanwhile: the trash gives it back with the same asking.
func TestAnUnknownAnswerStays(t *testing.T) {
	a := asks(t)
	p := a.press()
	a.reply = func() error { return sessionx.ErrAskUnknown }
	if _, err := a.k.Answer(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	a.k.Sight = func(string, string) sessionx.ThreadSight { return sessionx.ThreadSight{Read: true, Gone: true} }
	a.later(keepThread + time.Hour)
	other := p
	other.Ask.Session, other.Ask.AskID = "s2", "ask-9"
	if _, err := a.k.Answer(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if _, err := a.k.Answer(context.Background(), p); !errors.Is(err, ErrGiven) {
		t.Error(err)
	}
}

func (a *asker) later(d time.Duration) {
	now := a.k.Now().Add(d)
	a.k.Now = func() time.Time { return now }
}

// A runtime can lose an answer that was sent and put the same question again.
func TestAnAnswerIsNotTakenAsGivenWhileItsQuestionWaits(t *testing.T) {
	a := asks(t)
	if _, err := a.k.Answer(context.Background(), a.press()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{AnswerSent, AnswerUnknown} {
		if v := a.open(); len(v.Questions) != 0 || len(v.Given) != 1 || v.Given[0].State != want {
			t.Errorf("want %s: %+v", want, v.Given)
		}
		a.later(answerSettles + time.Second)
	}
	p := AnswerPress{Ask: *a.own.Facts[0].Answer, Choice: 1, Label: "B"}
	a.later(keepThread + time.Hour)
	other := p
	other.Ask.Session, other.Ask.AskID = "s2", "ask-9"
	if _, err := a.k.Answer(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if _, err := a.k.Answer(context.Background(), p); !errors.Is(err, ErrGiven) {
		t.Errorf("months later: %v", err)
	}
}
