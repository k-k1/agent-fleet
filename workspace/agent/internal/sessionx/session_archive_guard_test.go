package sessionx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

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
		// Launched by a member from a handoff proposal: origin=user keeps the lineage.
		{"listed handoff launch is not a run child", func(home string) {
			writeGuardMeta(t, home, "proposal", session.OriginUser, "root", false)
		}, http.StatusOK, ""},
		// The child was moved; its target's raw meta says origin=user and carries the role in its
		// queue lineage. The source is gone.
		{"listed move target of a child", func(home string) {
			session.WriteMeta(session.Meta{Name: "review", Dir: home, Kind: session.KindClaude, Origin: session.OriginUser,
				QueueMove: &session.QueueMoveLineage{Previous: []string{"review-old"}, Origin: session.OriginSession, Parent: "root"}})
		}, http.StatusConflict, errCodeRunChildListed},
		{"listed grandchild under a moved, archived child", func(home string) {
			session.WriteMeta(session.Meta{Name: "review", Dir: home, Kind: session.KindClaude, Origin: session.OriginUser, Archived: true,
				QueueMove: &session.QueueMoveLineage{Previous: []string{"review-old"}, Origin: session.OriginSession, Parent: "root"}})
			writeGuardMeta(t, home, "grandkid", session.OriginSession, "review-old", false)
		}, http.StatusConflict, errCodeRunChildListed},
		// The source of a child's move was reopened as a member's session; the run's child is the
		// target, on the shelf.
		{"reopened move source is not a run child", func(home string) {
			session.WriteMeta(session.Meta{Name: "review-old", Dir: home, Kind: session.KindClaude, Origin: session.OriginSession,
				OriginSession: "root", QueueSuccessor: "review"})
			session.WriteMeta(session.Meta{Name: "review", Dir: home, Kind: session.KindClaude, Origin: session.OriginUser, Archived: true,
				QueueMove: &session.QueueMoveLineage{Previous: []string{"review-old"}, Origin: session.OriginSession, Parent: "root"}})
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
			session.WriteMeta(session.Meta{Name: "root", Dir: home, Kind: session.KindClaude, Origin: session.OriginQueue, QueueDelivery: "d1"})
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

// The run's root was moved: its target is what the Console archives, and the children started on
// the old name are its children.
func TestArchiveUnlessRunChildFollowsAMovedParent(t *testing.T) {
	home := guardTestHome(t)
	session.WriteMeta(session.Meta{Name: "launch", Dir: home, Kind: session.KindClaude, Origin: session.OriginQueue, QueueDelivery: "d1",
		Archived: true, QueueSuccessor: "replacement"})
	session.WriteMeta(session.Meta{Name: "replacement", Dir: home, Kind: session.KindClaude, Origin: session.OriginUser,
		QueueMove: &session.QueueMoveLineage{Previous: []string{"launch"}, Origin: session.OriginQueue, Delivery: "d1"}})
	writeGuardMeta(t, home, "kid", session.OriginSession, "launch", false)
	if code, errCode := postArchive(t, "replacement", "unless_run_child=1"); code != http.StatusConflict || errCode != errCodeRunChildListed {
		t.Fatalf("archive answered %d %q, want 409 %s", code, errCode, errCodeRunChildListed)
	}
	if isArchived(t, "replacement") {
		t.Fatal("the moved root was archived over its listed child")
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
	// The refusal gave the gate back: a restore of root can take it at once.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	x, err := lockForRestore(ctx, "root")
	if err != nil {
		t.Fatalf("the gate is still held after the refusal: %v", err)
	}
	x.Unlock()
}

// A meta that becomes unreadable between the first check and the mark refuses under the lock too.
func TestArchiveUnlessRunChildRefusesAListUnreadableAtTheMark(t *testing.T) {
	home := guardTestHome(t)
	writeGuardMeta(t, home, "root", session.OriginQueue, "", false)
	beforeArchiveMark = func(string) {
		if err := os.WriteFile(session.MetaPath("broken"), []byte("{not json"), 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeArchiveMark = nil })
	if code, errCode := postArchive(t, "root", "unless_run_child=1"); code != http.StatusServiceUnavailable || errCode != "session_list_unreadable" {
		t.Fatalf("archive answered %d %q, want 503 session_list_unreadable", code, errCode)
	}
	if isArchived(t, "root") {
		t.Fatal("root was archived with an unreadable list")
	}
}
