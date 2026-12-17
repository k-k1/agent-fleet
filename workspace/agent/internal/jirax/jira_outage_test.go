package jirax

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// Every subcommand the Agent answers for the jira wrapper names the status watch after a 5xx of a
// Jira Cloud site, once, after its own error; not after another status, a success, or a site that
// may be self-hosted.
func TestJiraHelpersHintStatusWatchOnlyOn5xxOfTheCloud(t *testing.T) {
	oldWait := jiraRetryBase
	jiraRetryBase = time.Millisecond
	t.Cleanup(func() { jiraRetryBase = oldWait })
	hint := "agent-fleet: Jira answered 503 (" + watch.StatusHint("jira") + ")\n"

	type cmd struct {
		name string
		// lookup: the attachment lookup before download / delete answers 200, so the status is
		// the second call's.
		lookup bool
		run    func(c *secrets.JiraCreds, dir string) (int, string)
	}
	attach := func(args ...string) func(*secrets.JiraCreds, string) (int, string) {
		return func(c *secrets.JiraCreds, dir string) (int, string) {
			argv := append([]string(nil), args...)
			for i, a := range argv {
				switch a {
				case "FILE":
					argv[i] = writeFile(t, dir, "a.txt", "a")
				case "OUT":
					argv[i] = dir + "/out"
				}
			}
			rc, _, errs := runAttach(c, argv...)
			return rc, errs
		}
	}
	comment := func(args ...string) func(*secrets.JiraCreds, string) (int, string) {
		return func(c *secrets.JiraCreds, _ string) (int, string) {
			rc, _, errs := runComment(c, "", args...)
			return rc, errs
		}
	}
	cmds := []cmd{
		{name: "comment add", run: comment("issue", "comment", "add", "T-1", "hi")},
		{name: "comment edit", run: comment("issue", "comment", "edit", "T-1", "10", "-b", "hi")},
		{name: "comment delete", run: comment("issue", "comment", "delete", "T-1", "10")},
		{name: "attachment list", run: attach("issue", "attachment", "list", "T-1")},
		{name: "attachment add", run: attach("issue", "attachment", "add", "T-1", "FILE")},
		{name: "attachment download lookup", run: attach("issue", "attachment", "download", "T-1", "501", "-o", "OUT")},
		{name: "attachment download", lookup: true, run: attach("issue", "attachment", "download", "T-1", "501", "-o", "OUT")},
		{name: "attachment delete lookup", run: attach("issue", "attachment", "delete", "T-1", "501")},
		{name: "attachment delete", lookup: true, run: attach("issue", "attachment", "delete", "T-1", "501")},
		{name: "description", run: func(c *secrets.JiraCreds, _ string) (int, string) {
			var errb bytes.Buffer
			rc := jiraDescriptionRun(c, []string{"T-1"}, strings.NewReader("text"), &errb)
			return rc, errb.String()
		}},
	}
	for _, site := range []struct {
		url   string
		cloud bool
	}{
		{"https://acme.atlassian.net", true},
		{"https://ACME.atlassian.net:443/", true},
		{"https://jira.example.com", false},
		{"https://acme.atlassian.net.example.com", false},
		{"https://acme.atlassian.net:8443", false},
	} {
		for _, code := range []int{503, 404, 200} {
			for _, k := range cmds {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					if k.lookup && r.Method == "GET" && r.URL.Query().Get("fields") == "attachment" {
						io.WriteString(w, issueWithAttachments)
						return
					}
					w.WriteHeader(code)
					switch {
					case code != 200:
						io.WriteString(w, `{"errorMessages":["Jira answered 503 once"]}`)
					case strings.HasSuffix(r.URL.Path, "/attachments"):
						io.WriteString(w, `[]`)
					default:
						io.WriteString(w, `{}`)
					}
				}))
				old := CloudAPIBase
				CloudAPIBase = srv.URL
				c := &secrets.JiraCreds{AuthKind: "oauth", AccessToken: "at", CloudID: "cid", Site: site.url}
				rc, errs := k.run(c, t.TempDir())
				CloudAPIBase = old
				srv.Close()

				want := site.cloud && code == 503
				if got := strings.Count(errs, "agent-fleet: "); got != map[bool]int{true: 1, false: 0}[want] {
					t.Errorf("%s at %s, %d: %d hint lines in %q", k.name, site.url, code, got, errs)
					continue
				}
				if want && (rc == 0 || !strings.HasSuffix(errs, hint)) {
					t.Errorf("%s at %s, %d: rc=%d, stderr %q does not end with the hint", k.name, site.url, code, rc, errs)
				}
			}
		}
	}
}

// Only the final answer counts: a PUT that failed with 503 after its GET answered names the watch,
// and a 503 that a re-sent attempt turned into a success or a 4xx names none.
func TestJiraHelpersHintOnlyTheLastAttempt(t *testing.T) {
	oldWait := jiraRetryBase
	jiraRetryBase = time.Millisecond
	t.Cleanup(func() { jiraRetryBase = oldWait })
	for _, tc := range []struct {
		name string
		puts []int // the answers of successive PUTs; the last repeats
		rc   int
		hint bool
	}{
		{"put 503", []int{503}, 1, true},
		{"503 then 200", []int{503, 200}, 0, false},
		{"503 then 404", []int{503, 404}, 1, false},
		{"404", []int{404}, 1, false},
	} {
		var puts int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if r.Method == "GET" {
				io.WriteString(w, `{}`)
				return
			}
			code := tc.puts[min(puts, len(tc.puts)-1)]
			puts++
			w.WriteHeader(code)
			io.WriteString(w, `{"errorMessages":["x"]}`)
		}))
		old := CloudAPIBase
		CloudAPIBase = srv.URL
		c := &secrets.JiraCreds{AuthKind: "oauth", AccessToken: "at", CloudID: "cid", Site: "https://acme.atlassian.net"}
		rc, _, errs := runComment(c, "", "issue", "comment", "edit", "T-1", "10", "-b", "hi")
		CloudAPIBase = old
		srv.Close()
		hints := map[bool]int{true: 1, false: 0}[tc.hint]
		last := !tc.hint || strings.HasSuffix(errs, "agent-fleet: Jira answered 503 ("+watch.StatusHint("jira")+")\n")
		if rc != tc.rc || strings.Count(errs, "agent-fleet: ") != hints || !last || puts < len(tc.puts) {
			t.Errorf("%s: rc=%d puts=%d stderr %q, want rc=%d hint=%v", tc.name, rc, puts, errs, tc.rc, tc.hint)
		}
	}
}
