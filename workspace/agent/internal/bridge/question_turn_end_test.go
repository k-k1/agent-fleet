package bridge

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

type fullTextProvider struct {
	flakyProvider
	full bool
}

func (p *fullTextProvider) Caps() Caps { return Caps{CanSend: true, FullText: p.full} }

// The end of a turn that leaves a question open belongs to two event groups, and a connection may
// have either one off.
func TestDrainTurnEndOnAQuestion(t *testing.T) {
	const both, asks, ends = "question,answer-ready", "question", "answer-ready"
	for _, c := range []struct {
		name, kind, body, events string
		full                     bool
		want                     string
	}{
		{"first told", "question", "text", both, false, "question"},
		{"questions only", "question", "text", asks, false, "question"},
		{"questions off", "question", "text", ends, false, "answer-ready"},
		{"both off", "question", "text", "exit", false, ""},
		{"told before", "answer-ready", "text", both, false, ""},
		{"told before, the text is new", "answer-ready", "text", both, true, "answer-ready"},
		{"told before, no text", "answer-ready", "", both, true, ""},
		{"told before, questions off", "answer-ready", "", ends, false, "answer-ready"},
		{"told before, turn ends off", "answer-ready", "text", asks, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			Enqueue(Message{Kind: c.kind, Body: c.body, Questions: json.RawMessage(`[]`), OnQuestion: true})
			p := &fullTextProvider{flakyProvider{events: strings.Split(c.events, ",")}, c.full}
			drainWith([]Provider{p})
			got := ""
			if len(p.got) > 0 {
				got = p.got[0].Kind
			}
			if got != c.want {
				t.Errorf("sent as %q, want %q", got, c.want)
			}
			if got == "answer-ready" && c.kind == "question" && p.got[0].Questions != nil {
				t.Error("a turn's end went out with the question's buttons")
			}
			if n := len(queueFiles(queueDir())); n != 0 {
				t.Errorf("queue = %d", n)
			}
		})
	}
}

// The turn's text alone would not say that an answer is awaited.
func TestQuestionKeepsItsHeadlineAboveTheTurnsText(t *testing.T) {
	m := Message{Kind: "question", SessionName: "s1", DisplayName: "Proj", Body: "Two ways to do it."}
	headline := strings.SplitN(m.Text("en"), "\n", 2)[0]
	for _, full := range []bool{true, false} {
		d := (&discordProvider{creds: secrets.DiscordCreds{Token: "t", UserID: "u", Lang: "en", FullText: full}}).buildMessages(m)
		s := (&slackProvider{creds: secrets.SlackCreds{BotToken: "b", UserID: "u", Lang: "en", FullText: full}}).buildSlackMessages(m)
		for name, text := range map[string]string{"discord": d[0].content, "slack": s[0].text} {
			if !strings.Contains(text, headline) || strings.Contains(text, m.Body) != full {
				t.Errorf("%s, full text %v: %q", name, full, text)
			}
		}
	}
}

// A connection's delivery cursor counts the parts of one form of the message, so the form stays once
// a part is out. The settings of the moment still decide whether anything goes out.
func TestTurnEndRetriesFollowTheSettings(t *testing.T) {
	for _, c := range []struct {
		name, before, after string
		landed              int
		want                string
	}{
		{"questions on, a part is out", "answer-ready", "question,answer-ready", 1, "answer-ready"},
		{"questions on, nothing is out", "answer-ready", "question,answer-ready", 0, "question"},
		{"questions off, a part is out", "question,answer-ready", "answer-ready", 1, ""},
		{"questions off, nothing is out", "question,answer-ready", "answer-ready", 0, "answer-ready"},
		{"all off", "question", "exit", 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			Enqueue(Message{Kind: "question", Body: "text", OnQuestion: true})
			p := &partProvider{resumableFake: resumableFake{total: 2, failAt: c.landed}, events: strings.Split(c.before, ",")}
			drainWith([]Provider{p})
			p.events, p.kind = strings.Split(c.after, ","), ""
			drainWith([]Provider{p})
			if p.kind != c.want {
				t.Errorf("the retry went out as %q, want %q", p.kind, c.want)
			}
		})
	}
}

type partProvider struct {
	resumableFake
	events []string
	kind   string
}

func (p *partProvider) Wants(key string) bool { return EventEnabled(p.events, key) }
func (p *partProvider) SendFrom(m Message, from int) (int, error) {
	p.kind = m.Kind
	return p.resumableFake.SendFrom(m, from)
}
