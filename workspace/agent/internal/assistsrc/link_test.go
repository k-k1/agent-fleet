package assistsrc

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
)

// The members the Google servers, and the APIs behind them, name a record's page by. Google Chat
// answers in Markdown, which has no member to name one.
func TestALinkIsFoundUnderTheNamesTheServersUse(t *testing.T) {
	s := &Service{}
	for name, c := range map[string]struct{ body, want string }{
		"gmail thread":      {`{"id":"a","viewUrl":"https://mail.example.com/t","messages":[{"viewUrl":"https://mail.example.com/m"}]}`, "https://mail.example.com/t"},
		"drive":             {`{"id":"a","viewUrl":"https://drive.example.com/v"}`, "https://drive.example.com/v"},
		"drive api":         {`{"id":"a","webContentLink":"https://drive.example.com/dl","webViewLink":"https://drive.example.com/w"}`, "https://drive.example.com/w"},
		"calendar":          {`{"id":"a","htmlLink":"https://cal.example.com/e"}`, "https://cal.example.com/e"},
		"tasks":             {`{"id":"a","selfLink":"https://tasks.example.com/api","webViewLink":"https://tasks.example.com/t"}`, "https://tasks.example.com/t"},
		"not https":         {`{"id":"a","viewUrl":"http://mail.example.com/t"}`, ""},
		"with a user":       {`{"id":"a","viewUrl":"https://u@mail.example.com/t"}`, ""},
		"only further down": {`{"id":"a","messages":[{"viewUrl":"https://mail.example.com/m"}]}`, ""},
	} {
		if got := s.linkOf(Record{body: []byte(c.body)}); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// An answer with a text and a structured form and no id is one record of both joined.
func TestALinkIsTakenFromTheStructuredFormOfAnAnswerWithBoth(t *testing.T) {
	s := &Service{}
	_, recs, _ := records("src", mcpc.Answer{Text: "Results", Structured: []byte(`{"title":"Design review","webViewLink":"https://drive.example.com/r"}`)})
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	if got := s.linkOf(recs[0]); got != "https://drive.example.com/r" {
		t.Errorf("link %q", got)
	}
}
