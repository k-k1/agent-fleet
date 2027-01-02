package assistsrc

import (
	"fmt"
	"strings"
	"testing"
)

// thread is a GitHub notification as a mail server answers it: a long copy list before the words.
func thread(ccs int) string {
	var names, to []string
	for i := range ccs {
		to = append(to, fmt.Sprintf(`"reviewer-%02d@example.com"`, i))
		names = append(names, fmt.Sprintf(`{"address":"reviewer-%02d@example.com","displayName":"Reviewer %d"}`, i, i))
	}
	names = append(names, `{"address":"notifications@example.com","displayName":"Mika Sato"}`)
	return `{"id":"18c2a9f0d1e4b7a3","messageCount":1,"messages":[{"addressDisplayNames":[` + strings.Join(names, ",") + `],` +
		`"ccRecipients":[` + strings.Join(to, ",") + `],"date":"2026-10-01T14:05:00+09:00","id":"18c2a9f0d1e4b7a3",` +
		`"labelIds":["CATEGORY_UPDATES","INBOX"],"sender":"notifications@example.com","snippet":"The build of main failed on step test.",` +
		`"subject":"[example/repo] Run failed: CI - main","viewUrl":"https://mail.example.com/18c2a9f0d1e4b7a3"}],"viewUrl":"https://mail.example.com/t"}`
}

func TestAMailThreadReadsAsWhoWhatAndWhen(t *testing.T) {
	want := Plain{Title: "[example/repo] Run failed: CI - main", Who: "Mika Sato", When: "2026-10-01 14:05", Text: "The build of main failed on step test."}
	if got := Plainly(thread(40)); got != want {
		t.Errorf("%+v", got)
	}
	told, cut := forModel(thread(40), 1200)
	for _, part := range []string{want.Title, want.Who, want.When, want.Text} {
		if !strings.Contains(told, part) {
			t.Errorf("the model is not told %q:\n%s", part, told)
		}
	}
	for _, part := range []string{"18c2a9f0", "https://", "CATEGORY_", "{", "reviewer-20@"} {
		if strings.Contains(told, part) {
			t.Errorf("the model is told %q:\n%s", part, told)
		}
	}
	if len([]rune(told)) > 1200 || cut {
		t.Errorf("%d %v", len([]rune(told)), cut)
	}
}

// What was stored of an earlier record is JSON cut anywhere.
func TestACutRecordIsReadAsFarAsItGoes(t *testing.T) {
	full := thread(0)
	if got := Plainly(full[:strings.Index(full, `"viewUrl"`)]); got.Title == "" || got.Text == "" {
		t.Errorf("%+v", got)
	}
	if got := Plainly(thread(40)[:200]); got.Readable() || strings.ContainsAny(got.Who+got.When, "{\"") {
		t.Errorf("%+v", got)
	}
}

func TestOtherShapesReadWithoutTheirIds(t *testing.T) {
	for record, want := range map[string]Plain{
		`{"id":"ev1a2b3c4d5e6f","summary":"Design review","start":{"dateTime":"2026-10-02T10:00:00+09:00"},"end":{"dateTime":"2026-10-02T11:00:00+09:00"},"organizer":{"email":"kei@example.com"},"htmlLink":"https://cal.example.com/e"}`: {Title: "Design review", Who: "kei@example.com", When: "2026-10-02 10:00"},
		`{"id":"1Zx9QpLmN0aBcD3FgH","name":"Budget 2027.xlsx","mimeType":"application/vnd.ms-excel","modifiedTime":"2026-09-30T08:00:00Z","owners":[{"displayName":"Aki"}],"webViewLink":"https://drive.example.com/x"}`:                   {Title: "Budget 2027.xlsx", When: "2026-09-30 08:00"},
		`{"name":"spaces/AAAA/messages/BBBB.CCCC","sender":{"name":"users/1234567890","displayName":"Rin"},"createTime":"2026-10-01T03:04:05Z","text":"Can you check the release notes?"}`:                                                 {Who: "Rin", When: "2026-10-01 03:04", Text: "Can you check the release notes?"},
		`{"id":"MTIzNDU2Nzg5MDEyMzQ1Njc","title":"File the expense report","due":"2026-10-05","status":"needsAction","notes":"Receipts are in the drawer"}`:                                                                                {Title: "File the expense report", When: "2026-10-05", Text: "Receipts are in the drawer"},
		`{"id":"9f8e7d6c5b4a39281706","labelIds":["INBOX"]}`: {},
		"Nothing is scheduled today.":                        {Text: "Nothing is scheduled today."},
	} {
		if got := Plainly(record); got != want {
			t.Errorf("%s\n got %+v\nwant %+v", record, got, want)
		}
	}
}

func TestJSONInAFenceOrAStringIsNotShownAsText(t *testing.T) {
	want := Plain{Title: "Design review"}
	for _, record := range []string{
		"```json\n{\"id\":\"e1\",\"summary\":\"Design review\"}\n```",
		`{"content":"{\"summary\":\"Design review\"}"}`,
	} {
		if got := Plainly(record); got != want {
			t.Errorf("%s: %+v", record, got)
		}
	}
	for _, record := range []string{`{"content":"{\"broken"}`, "```\n{\"zz\n```"} {
		if got := Plainly(record); got.Readable() {
			t.Errorf("%s: %+v", record, got)
		}
	}
	if got := Plainly("[example/repo] Run failed"); got.Text != "[example/repo] Run failed" {
		t.Errorf("%+v", got)
	}
}

func TestAPlainArrayIsNotShownAsText(t *testing.T) {
	for _, empty := range []string{"[]", "[1,2]", "[true]"} {
		if got := Plainly(empty); got.Readable() {
			t.Errorf("%s: %+v", empty, got)
		}
	}
}

// A text that is a JSON string holding JSON is read as that JSON, and shown as nothing when cut.
func TestAStringOfJSONIsNeverShownAsText(t *testing.T) {
	whole := `"{\"id\":\"r1\",\"summary\":\"Design review\"}"`
	if p := Plainly(whole); p.Title != "Design review" || p.Text != "" {
		t.Errorf("%+v", p)
	}
	if got, _ := forModel(whole, 100); got != "title: Design review" {
		t.Errorf("%q", got)
	}
	for _, cut := range []string{`"{\"id\":\"r1\",\"summa`, `"[{\"id\":\"r1\"`, `"{\n  \"id\": \"r1\",\n  \"summ`, `"[\r\n\t{\n  \"id\": \"r`} {
		if p := Plainly(cut); p != (Plain{}) {
			t.Errorf("%q: %+v", cut, p)
		}
	}
	if p := Plainly(`"Quoted" words of a mail`); p.Text != `"Quoted" words of a mail` {
		t.Errorf("%+v", p)
	}
}

func TestAStoredFormHoldingJSONIsEmptied(t *testing.T) {
	stored := Plain{Title: "Design", Text: `"{\n  \"id\": \"r1\",\n  \"summ…`}
	if p := stored.Cleaned(); p.Text != "" || p.Title != "Design" {
		t.Errorf("%+v", p)
	}
	if p := (Plain{Text: "[repo] Run failed"}).Cleaned(); p.Text == "" {
		t.Error("prose was emptied")
	}
}
