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

// A connection's delivery cursor counts the parts of one form of the message.
func TestTurnEndKeepsItsFormAcrossRetries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Enqueue(Message{Kind: "question", Body: "text", OnQuestion: true})
	p := &fullTextProvider{flakyProvider{events: []string{"answer-ready"}, failLeft: 1}, false}
	drainWith([]Provider{p})
	p.events = []string{"question", "answer-ready"} // the member turns questions on before the retry
	drainWith([]Provider{p})
	if len(p.got) != 1 || p.got[0].Kind != "answer-ready" {
		t.Fatalf("sent %+v, want the answer-ready the first attempt started", p.got)
	}
}
