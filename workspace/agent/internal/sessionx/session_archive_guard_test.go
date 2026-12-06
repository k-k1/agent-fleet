package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func guardTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	return home
}

func writeGuardMeta(t *testing.T, home, name, origin, parent string, archived bool) {
	t.Helper()
	m := session.Meta{Name: name, Dir: home, Kind: session.KindClaude, Origin: origin, OriginSession: parent}
	if archived {
		markArchived(&m)
	}
	session.WriteMeta(m)
}

func postArchive(t *testing.T, name, query string) (int, string) {
	t.Helper()
	target := "/sessions/" + name + "/archive"
	if query != "" {
		target += "?" + query
	}
	req := httptest.NewRequest(http.MethodPost, target, nil)
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	HandleArchiveSession(rec, req)
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Error.Code
}

func isArchived(t *testing.T, name string) bool {
	t.Helper()
	m, ok := session.ReadMeta(name)
	if !ok {
		t.Fatalf("meta %s is gone", name)
	}
	return m.Archived
}

// The conditional archive refuses while anything the run started below the session is listed,
// following the run's edges through archived sessions, and archives once all of it is shelved.
func TestArchiveUnlessRunChildRefusesWhileRunChildListed(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(home string)
		wantCode int
		wantErr  string
	}{
		{"listed child", func(home string) {
			writeGuardMeta(t, home, "kid", session.OriginSession, "root", false)
		}, http.StatusConflict, errCodeRunChildListed},
		{"listed grandchild under an archived child", func(home string) {
			writeGuardMeta(t, home, "kid", session.OriginSession, "root", true)
			writeGuardMeta(t, home, "grandkid", session.OriginSession, "kid", false)
		}, http.StatusConflict, errCodeRunChildListed},
		{"every descendant shelved", func(home string) {
			writeGuardMeta(t, home, "kid", session.OriginSession, "root", true)
			writeGuardMeta(t, home, "grandkid", session.OriginSession, "kid", true)
		}, http.StatusOK, ""},
		// A member's handoff names its source in origin_session too, but is not part of the run.
		{"listed handoff is not a run child", func(home string) {
			writeGuardMeta(t, home, "fork", session.OriginHandoff, "root", false)
		}, http.StatusOK, ""},
		{"listed child of another session", func(home string) {
			writeGuardMeta(t, home, "other", session.OriginSession, "elsewhere", false)
		}, http.StatusOK, ""},
		// A meta that cannot be read may be a listed child.
		{"unreadable meta", func(home string) {
			if err := os.WriteFile(session.MetaPath("broken"), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, http.StatusServiceUnavailable, "session_list_unreadable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := guardTestHome(t)
			writeGuardMeta(t, home, "root", session.OriginQueue, "", false)
			tc.setup(home)
			code, errCode := postArchive(t, "root", "unless_run_child=1")
			if code != tc.wantCode || errCode != tc.wantErr {
				t.Fatalf("archive answered %d %q, want %d %q", code, errCode, tc.wantCode, tc.wantErr)
			}
			if got, want := isArchived(t, "root"), tc.wantCode == http.StatusOK; got != want {
				t.Fatalf("root archived=%v, want %v", got, want)
			}
		})
	}
}

// Without the condition the archive is as before: a listed child does not hold its parent.
func TestArchiveWithoutConditionIgnoresRunChildren(t *testing.T) {
	home := guardTestHome(t)
	writeGuardMeta(t, home, "root", session.OriginQueue, "", false)
	writeGuardMeta(t, home, "kid", session.OriginSession, "root", false)
	if code, errCode := postArchive(t, "root", ""); code != http.StatusOK {
		t.Fatalf("archive answered %d %q, want 200", code, errCode)
	}
	if !isArchived(t, "root") {
		t.Fatal("root was not archived")
	}
}

func TestArchiveUnlessRunChildRejectsOtherValues(t *testing.T) {
	home := guardTestHome(t)
	writeGuardMeta(t, home, "root", session.OriginQueue, "", false)
	for _, q := range []string{"unless_run_child=true", "unless_run_child=", "unless_run_child=1&unless_run_child=1"} {
		if code, _ := postArchive(t, "root", q); code != http.StatusBadRequest {
			t.Fatalf("%s: answered %d, want 400", q, code)
		}
	}
	if isArchived(t, "root") {
		t.Fatal("a refused request archived the session")
	}
}

// The window the issue is about: the child is shelved when the archive's first check runs and
// restored before the shelf mark. The check under the meta lock sees it and writes nothing.
func TestArchiveUnlessRunChildSeesChildRestoredBeforeTheMark(t *testing.T) {
	home := guardTestHome(t)
	writeGuardMeta(t, home, "root", session.OriginQueue, "", false)
	writeGuardMeta(t, home, "kid", session.OriginSession, "root", true)
	restored := false
	beforeArchiveMark = func(name string) {
		if name != "root" || restored {
			return
		}
		restored = true
		if _, ok := RestoreSession("kid"); !ok {
			t.Error("restoring the child failed")
		}
	}
	t.Cleanup(func() { beforeArchiveMark = nil })
	code, errCode := postArchive(t, "root", "unless_run_child=1")
	if !restored {
		t.Fatal("the seam never ran")
	}
	if code != http.StatusConflict || errCode != errCodeRunChildListed {
		t.Fatalf("archive answered %d %q, want 409 %s", code, errCode, errCodeRunChildListed)
	}
	if isArchived(t, "root") {
		t.Fatal("root was archived over a restored child")
	}
}
