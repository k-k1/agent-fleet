package teamsx

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	filesOn  = `{"clientId":"c","directoryId":"` + testDirectory + `","post":true,"files":true}`
	fileGUID = "153fa47d-18c9-4179-be08-9879815a9f90"
)

// filer is a poster whose tenant allows files, with a channel folder that takes them.
type filer struct {
	*poster
	home string
	// puts are the uploads: path, query and content.
	puts []string
	// put answers an upload; 0 breaks the connection.
	put int
}

func newFiler(t *testing.T) *filer {
	t.Helper()
	f := &filer{poster: newPoster(t), home: t.TempDir(), put: http.StatusCreated}
	f.bridge.app = filesOn
	update(t, func(s *secrets.Data) { s.Teams.Scope += " Files.ReadWrite.All" })
	f.json("/v1.0/teams/"+testTeam+"/channels/"+testChannel+"/filesFolder",
		map[string]any{"id": "root1", "parentReference": map[string]any{"driveId": "b!d1"}})
	upload := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPut {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		f.puts = append(f.puts, r.URL.Path+"?"+r.URL.RawQuery+" "+string(b))
		if f.put == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(f.put)
		_, _ = w.Write([]byte(`{"id":"i1","name":"report 1.pdf","error":{"code":"accessDenied","message":"private detail"}}`))
	}
	for _, name := range []string{"report.pdf", "notes #1.md"} {
		f.routes["/v1.0/drives/b!d1/items/root1:/"+name+":/content"] = upload
	}
	f.json("/v1.0/drives/b!d1/items/i1", map[string]any{"eTag": `"{` + strings.ToUpper(fileGUID) + `},1"`,
		"webDavUrl": "https://contoso.example/sites/Ops/General/report%201.pdf"})
	old := OpenFile
	OpenFile = func(p string) (*os.File, string, error) {
		file, err := os.Open(p)
		if err != nil {
			// The card's own spelling opens it too.
			if file, err = os.Open(filepath.Join(f.home, p)); err != nil {
				return nil, "", errors.New("target is not an existing regular file")
			}
			return file, p, nil
		}
		rel, _ := filepath.Rel(f.home, p)
		return file, rel, nil
	}
	t.Cleanup(func() { OpenFile = old })
	f.write(t, "out/report.pdf", "PDF")
	return f
}

func (f *filer) write(t *testing.T, name, content string) {
	t.Helper()
	p := filepath.Join(f.home, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *filer) with(names ...string) string {
	for i, n := range names {
		names[i] = `"` + filepath.Join(f.home, n) + `"`
	}
	return strings.TrimSuffix(newPost, "}") + `,"files":[` + strings.Join(names, ",") + `]}`
}

func TestAnApprovedPostCarriesItsFiles(t *testing.T) {
	f := newFiler(t)
	f.asked = func() {
		if len(f.puts) != 0 {
			t.Error("uploaded before the approval")
		}
	}
	w := f.post(f.with("out/report.pdf"))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"files":["report 1.pdf"]`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if c := f.cards[0]; len(c.Files) != 1 || c.Files[0].Name != "report.pdf" || c.Files[0].Path != "out/report.pdf" || c.Files[0].Size != 3 {
		t.Errorf("card %+v", c.Files)
	}
	if len(f.puts) != 1 || !strings.HasSuffix(f.puts[0], "/report.pdf:/content?@microsoft.graph.conflictBehavior=rename PDF") {
		t.Errorf("uploads %q", f.puts)
	}
	if got := f.sent[0]; !strings.Contains(got, `\u003cattachment id=\"`+fileGUID+`\"\u003e\u003c/attachment\u003e"}`) ||
		!strings.Contains(got, `"attachments":[{"id":"`+fileGUID+`","contentType":"reference","contentUrl":"https://contoso.example/sites/Ops/General/report%201.pdf","name":"report 1.pdf"}]`) {
		t.Errorf("sent %s", got)
	}
}

func TestAFileNameIsEscaped(t *testing.T) {
	f := newFiler(t)
	f.write(t, ".af-work/s1/notes #1.md", "# Notes")
	if w := f.post(f.with(".af-work/s1/notes #1.md")); w.Code != 200 || len(f.puts) != 1 {
		t.Errorf("%d %s, uploads %q", w.Code, w.Body.String(), f.puts)
	}
}

func TestNoFileLeavesWithoutAnApproval(t *testing.T) {
	f := newFiler(t)
	f.write(t, "out/other/report.pdf", "2")
	f.write(t, "repo/.env", "TOKEN=x")
	f.write(t, ".config/gh/hosts.yml", "x")
	f.write(t, "out/empty.md", "")
	f.write(t, "out/a:b.md", "x")
	f.write(t, "out/big.bin", strings.Repeat("x", maxFileBytes))
	for _, names := range [][]string{{"missing.pdf"}, {"repo/.env"}, {".config/gh/hosts.yml"}, {"out/empty.md"}, {"out/a:b.md"},
		{"out/report.pdf", "out/other/report.pdf"}, {"out/report.pdf", "out/big.bin"},
		{"out/report.pdf", "1", "2", "3", "4", "5"}} {
		f.want(t, f.with(names...), "teams_bad_request", 0)
	}
	f.bridge.app = postingOn
	f.want(t, f.with("out/report.pdf"), "teams_files_off", 0)
	f.bridge.app = filesOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Send" })
	f.want(t, f.with("out/report.pdf"), "teams_files_not_granted", 0)
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Send Files.ReadWrite.All" })
	folder := "/v1.0/teams/" + testTeam + "/channels/" + testChannel + "/filesFolder"
	old := f.routes[folder]
	delete(f.routes, folder)
	f.want(t, f.with("out/report.pdf"), "teams_files_no_folder", 0)
	f.routes[folder] = old
	if len(f.cards) != 0 {
		t.Errorf("asked %+v", f.cards)
	}
	// After the card: a file that changed, or a switch that was turned off.
	f.asked = func() { f.write(t, "out/report.pdf", "swapped") }
	f.want(t, f.with("out/report.pdf"), "teams_file_changed", 0)
	f.asked = func() { f.bridge.app = postingOn }
	f.want(t, f.with("out/report.pdf"), "teams_files_off", 0)
	if len(f.puts) != 0 {
		t.Errorf("uploads %q", f.puts)
	}
}

func TestAnUploadIsTriedOnce(t *testing.T) {
	f := newFiler(t)
	for i, c := range []struct {
		status int
		code   string
	}{{403, "teams_upload_refused"}, {500, "teams_upload_unknown"}, {302, "teams_upload_unknown"}, {0, "teams_upload_unknown"}} {
		f.put = c.status
		s := f.post(f.with("out/report.pdf")).Body.String()
		f.answering.Lock()
		if !strings.Contains(s, `"`+c.code+`"`) || strings.Contains(s, "private detail") || len(f.sent) != 0 {
			t.Errorf("%d: %s, sent %v", c.status, s, f.sent)
		}
		if again := strings.Contains(s, "Do NOT try again"); again != (c.code == "teams_upload_unknown") {
			t.Errorf("%d: %s", c.status, s)
		}
		if len(f.puts) != i+1 {
			t.Errorf("%d: %d uploads", c.status, len(f.puts))
		}
		f.answering.Unlock()
	}
}

// A file that is in the channel although its post failed is named, so that somebody can remove it.
func TestAFileLeftBehindIsNamed(t *testing.T) {
	f := newFiler(t)
	left := func(code string) {
		t.Helper()
		if s := f.post(f.with("out/report.pdf")).Body.String(); !strings.Contains(s, code) || !strings.Contains(s, "report 1.pdf") {
			t.Errorf("want %s, got %s", code, s)
		}
	}
	f.status = 403
	left("teams_post_refused")
	f.status = 500
	left("teams_post_unknown")
	f.json("/v1.0/drives/b!d1/items/i1", map[string]any{})
	left("teams_upload_not_attached")
}

func TestFilesAreOfferedOnlyWhereTheyWork(t *testing.T) {
	f := newFiler(t)
	offered := func() bool {
		w := httptest.NewRecorder()
		HandleTools(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return strings.Contains(w.Body.String(), `"files":true`)
	}
	if !offered() {
		t.Error("not offered")
	}
	f.bridge.app = postingOn
	if offered() {
		t.Error("offered while the tenant does not allow it")
	}
	f.bridge.app = filesOn
	update(t, func(s *secrets.Data) { s.Teams.Scope = "ChannelMessage.Send" })
	if offered() {
		t.Error("offered without the scope")
	}
}

// Nobody looks at the files of a run that posts by itself.
func TestAScheduledRunAttachesNothing(t *testing.T) {
	s := newScheduled(t)
	s.want(t, strings.TrimSuffix(newPost, "}")+`,"files":["/x/report.pdf"]}`, "teams_files_need_card", 0)
	s.wantTold(t)
	if len(s.cards) != 0 {
		t.Errorf("%d cards", len(s.cards))
	}
}
