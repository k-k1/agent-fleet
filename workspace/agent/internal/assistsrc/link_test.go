package assistsrc

import "testing"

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
