package sessionx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

func pollWatches(t *testing.T, handler func(*httptest.ResponseRecorder), rec *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	handler(rec)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body.String())
	}
	return body
}

// The transcript poll carries the session's live watches as a slim row, and nothing at all when
// there are none. A notify-parent watch shows on the parent, not the child.
func TestMessagesCarryLiveWatches(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	dir := t.TempDir()
	for _, m := range []session.Meta{
		{Name: "p", Dir: dir, Kind: session.KindClaude, Title: "t"},
		{Name: "c", Dir: dir, Kind: session.KindClaude, Title: "t", OriginSession: "p", Origin: session.OriginSession},
	} {
		n := m.Name
		session.WriteMeta(m)
		writeFile(t, filepath.Join(home, ".claude", "projects", "p", session.UUID(dir, n)+".jsonl"), promptRow("p1")+"\n")
	}
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}))
	poll := func(name string) map[string]json.RawMessage {
		req := httptest.NewRequest("GET", "/sessions/"+name+"/messages?since=1", nil)
		req.SetPathValue("name", name)
		return pollWatches(t, func(rec *httptest.ResponseRecorder) { HandleSessionMessages(rec, req) }, httptest.NewRecorder())
	}

	if _, has := poll("p")["watches"]; has {
		t.Fatal("a session without watches sent a watches key")
	}
	sub, err := watchEngine().Subscribe(t.Context(), watch.Request{Owner: "p", Requester: "c", Source: "github", Ref: "o/r#1",
		Types: []string{"pr.merged"}, Until: watch.UntilDeadline})
	if err != nil {
		t.Fatal(err)
	}
	raw, has := poll("p")["watches"]
	if !has {
		t.Fatal("the owner's poll has no watches")
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 {
		t.Fatalf("rows = %s (%v)", raw, err)
	}
	r := rows[0]
	if r["id"] != sub.ID || r["source"] != "github" || r["ref"] != "o/r#1" || r["by"] != "c" {
		t.Fatalf("row = %v", r)
	}
	for _, internal := range []string{"owner", "subject", "told", "pending", "wake_id", "wake", "tag", "builtin", "notify"} {
		if _, leaked := r[internal]; leaked {
			t.Fatalf("row leaks internal field %q: %v", internal, r)
		}
	}
	if _, has := poll("c")["watches"]; has {
		t.Fatal("the child's poll shows its parent's watch")
	}
}

// The generic (non-claude) path answers with the same key.
func TestGenericMessagesCarryLiveWatches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	t.Cleanup(agentreg.SwapForTest(session.KindMuse, fakeApprovalAgent{}))
	m := session.Meta{Name: "slot-watches-wire", Dir: t.TempDir(), Kind: session.KindMuse, Driver: session.DriverManaged}
	session.WriteMeta(m)
	useWatchEngine(t, watch.New(watchDiskStore{}, newWatchSink(), stubSource{}))
	if _, err := watchEngine().Subscribe(t.Context(), watch.Request{Owner: m.Name, Source: "github", Ref: "o/r#1",
		Types: []string{"pr.merged"}, Until: watch.UntilDeadline}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handleGenericMessages(rec, httptest.NewRequest("GET", "/api/sessions/"+m.Name+"/messages", nil), m, true, "idle")
	if !strings.Contains(rec.Body.String(), `"watches":[{`) {
		t.Fatalf("no watches in %s", rec.Body.String())
	}
}

func TestWatchRowOfFormatsTimesAndNeverNullsTypes(t *testing.T) {
	due := time.Date(2026, 11, 12, 3, 4, 5, 0, time.FixedZone("x", 9*3600))
	row := watchRowOf(watch.Listed{Subscription: watch.Subscription{ID: "w", Due: due, Expires: due.Add(time.Hour)}, LastErr: "boom"})
	if row.Due != "2026-11-11T18:04:05Z" || row.Expires != "2026-11-11T19:04:05Z" || row.Error != "boom" || row.Types == nil {
		t.Fatalf("row = %+v", row)
	}
	if r := watchRowOf(watch.Listed{Subscription: watch.Subscription{Name: "Support >\n Questions"}}); r.Name != "Support > Questions" {
		t.Errorf("name = %q", r.Name)
	}
	if r := watchRowOf(watch.Listed{}); r.Due != "" || r.Expires != "" {
		t.Fatalf("zero times formatted: %+v", r)
	}
}

// A provider error can be arbitrarily long; the poll carries a bounded, valid-UTF-8 copy.
func TestWatchRowOfBoundsALongError(t *testing.T) {
	long := strings.Repeat("あ", 5000) + "\n" + strings.Repeat("x", 5000)
	row := watchRowOf(watch.Listed{Subscription: watch.Subscription{ID: "w"}, LastErr: long})
	if n := utf8.RuneCountInString(row.Error); n != watchErrorRunes || !utf8.ValidString(row.Error) || !strings.HasSuffix(row.Error, "…") {
		t.Fatalf("error runes = %d valid=%v: %q", n, utf8.ValidString(row.Error), row.Error)
	}
	if got := watchRowOf(watch.Listed{LastErr: "HTTP 502\n  bad gateway"}).Error; got != "HTTP 502 bad gateway" {
		t.Fatalf("short error = %q", got)
	}
}

// A pull request's view rides the row, bounded and on one line (it is the author's text, repeated
// on every poll answer); a row without a view carries none of its fields.
func TestWatchRowOfCarriesTheViewBounded(t *testing.T) {
	polled := time.Date(2026, 11, 12, 9, 55, 0, 0, time.UTC)
	long := strings.Repeat("あ", 500)
	row := watchRowOf(watch.Listed{
		Subscription: watch.Subscription{ID: "w"},
		LastPoll:     polled.Add(5 * time.Minute), // a later failed read does not make the view newer
		View: &watch.SubjectView{
			ReadAt: polled, Stale: true,
			Title: "  Fix\n the\tthing " + long, State: watch.ViewOpen, Merge: watch.MergeConflict,
			Checks: watch.ViewChecks{State: watch.ChecksRunning, Total: 12, Pending: 9, Failed: 1},
		},
	})
	if !strings.HasPrefix(row.Title, "Fix the thing あ") || utf8.RuneCountInString(row.Title) != watchTitleRunes || !strings.HasSuffix(row.Title, "…") {
		t.Fatalf("title = %q (%d runes)", row.Title, utf8.RuneCountInString(row.Title))
	}
	if row.Stale != true || row.State != "open" || row.Merge != "conflict" || row.PolledAt != "2026-11-12T09:55:00Z" ||
		row.Checks == nil || *row.Checks != (watchChecksWire{State: "running", Total: 12, Pending: 9, Failed: 1}) {
		t.Fatalf("row = %+v", row)
	}

	b, _ := json.Marshal(watchRowOf(watch.Listed{Subscription: watch.Subscription{ID: "w", Source: "time"}, LastPoll: polled}))
	for _, k := range []string{"title", "state", "checks", "merge", "polledAt"} {
		if strings.Contains(string(b), `"`+k+`"`) {
			t.Fatalf("a row without a view has %q: %s", k, b)
		}
	}
	// A view with no CI state (nothing ran) has no checks object: it must not read as passed.
	if r := watchRowOf(watch.Listed{View: &watch.SubjectView{Title: "t", State: watch.ViewOpen}}); r.Checks != nil {
		t.Fatalf("checks = %+v", r.Checks)
	}
}

// The Console cuts a long last error; the status watch hint has to survive the cut.
func TestWatchRowKeepsTheStatusHintOfALongPath(t *testing.T) {
	long := strings.Repeat("r", 90)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pulls/7") {
			_, _ = w.Write([]byte(`{"number":7,"state":"open","head":{"sha":"` + strings.Repeat("a", 40) + `"}}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	gh := watch.NewGitHub(func() (string, error) { return "tok", nil }, nil)
	gh.API = srv.URL
	_, _, _, err := gh.Poll(context.Background(), watch.SubjectID("github:"+long+"/"+long+"#7"), nil, nil)
	if err == nil {
		t.Fatal("no error")
	}
	got := watchRowOf(watch.Listed{LastErr: err.Error()}).Error
	if !strings.HasSuffix(got, "…") || !strings.Contains(got, "types=status.recovered") {
		t.Fatalf("row error = %q", got)
	}
}
