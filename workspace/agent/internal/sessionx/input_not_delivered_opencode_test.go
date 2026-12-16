package sessionx

// A prompt an opencode Terminal session never received (#6398): the same verdict as for the
// hook-less kinds, read off opencode's store, plus the synchronous answer to a confirm send.

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// ocStore creates the parts of opencode's database the delivery check reads, under $HOME.
func ocStore(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".local", "share", "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(3000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, agent TEXT, model TEXT,
			directory TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE session_inbox (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			payload TEXT NOT NULL, time_created INTEGER NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// ocAccept is opencode taking a prompt now: the first one's conversation and user message.
func ocAccept(t *testing.T, db *sql.DB, dir string) {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT OR IGNORE INTO session_v2 VALUES ('ses_1', NULL, 'build', '{}', ?, ?, ?)`, dir, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_1', 'ses_1', 'user', 1, ?, ?, '{}')`, now, now); err != nil {
		t.Fatal(err)
	}
}

func ocSession(t *testing.T, name string) (session.Meta, string, *sql.DB) {
	t.Helper()
	withTempHome(t)
	m := session.Meta{Name: name, Kind: session.KindOpencode, Driver: session.DriverTUI, Dir: t.TempDir(),
		CreatedAt: time.Now().Add(-time.Minute).Format(time.RFC3339)}
	session.WriteMeta(m)
	return m, session.UUID(m.Dir, m.Name), ocStore(t)
}

func TestOpencodeLostPromptDoesNotStayWorking(t *testing.T) {
	m, sid, db := ocSession(t, "oc_lost")
	startTurn(m)
	if _, ok := status.TurnMarkOf(sid); !ok {
		t.Fatal("control: the working write recorded no mark")
	}
	if got := wireSession(m, true); got.InputNotDelivered || got.State != "working" {
		t.Fatalf("inside the window: state=%q notDelivered=%v", got.State, got.InputNotDelivered)
	}
	pastWindow(t)
	got := wireSession(m, true)
	if got.State != "idle" || !got.InputNotDelivered || got.LastTurnEndAt != "" {
		t.Fatalf("state=%q notDelivered=%v lastTurnEndAt=%q; want idle, flagged, no turn end", got.State, got.InputNotDelivered, got.LastTurnEndAt)
	}
	if st := DriveState(m, true, false); st != "idle" {
		t.Fatalf("DriveState = %q", st)
	}
	// A late row does not write "working" again: the plugin reports a turn that does start, and
	// nothing else would ever end it.
	ocAccept(t, db, m.CWD())
	if got := wireSession(m, true); got.State != "idle" || !got.InputNotDelivered {
		t.Fatalf("late row: state=%q notDelivered=%v", got.State, got.InputNotDelivered)
	}
}

func TestOpencodeAcceptedPromptStaysWorking(t *testing.T) {
	m, sid, db := ocSession(t, "oc_accepted")
	startTurn(m)
	ocAccept(t, db, m.CWD())
	pastWindow(t)
	if got := wireSession(m, true); got.InputNotDelivered || got.State != "working" {
		t.Fatalf("state=%q notDelivered=%v, want working", got.State, got.InputNotDelivered)
	}
	if st := DriveState(m, true, false); st != "working" {
		t.Fatalf("DriveState = %q, want working", st)
	}
	if st, _ := status.Read(sid); st.State != "working" {
		t.Fatalf("record = %+v", st)
	}
}

func TestConfirmSourceSubmit(t *testing.T) {
	prev := sourceConfirmWindow
	sourceConfirmWindow = 50 * time.Millisecond
	t.Cleanup(func() { sourceConfirmWindow = prev })

	t.Run("lost", func(t *testing.T) {
		m, sid, _ := ocSession(t, "oc_confirm_lost")
		rev := startTurn(m)
		if err := confirmSourceSubmit(context.Background(), m, rev); err == nil {
			t.Fatal("want an unconfirmed delivery")
		}
		if st, _ := status.Read(sid); st.State != "idle" || !st.InputNotDelivered {
			t.Fatalf("record = %+v", st)
		}
	})
	t.Run("accepted", func(t *testing.T) {
		m, sid, db := ocSession(t, "oc_confirm_ok")
		rev := startTurn(m)
		ocAccept(t, db, m.CWD())
		if err := confirmSourceSubmit(context.Background(), m, rev); err != nil {
			t.Fatal(err)
		}
		if st, _ := status.Read(sid); st.State != "working" {
			t.Fatalf("record = %+v", st)
		}
	})
	t.Run("the hook reported the turn", func(t *testing.T) {
		m, sid, _ := ocSession(t, "oc_confirm_hook")
		rev := startTurn(m)
		status.Persist(sid, "idle")
		if err := confirmSourceSubmit(context.Background(), m, rev); err != nil {
			t.Fatal(err)
		}
		if st, _ := status.Read(sid); st.InputNotDelivered {
			t.Fatalf("record = %+v", st)
		}
	})
	t.Run("caller gave up", func(t *testing.T) {
		m, sid, _ := ocSession(t, "oc_confirm_cancel")
		rev := startTurn(m)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := confirmSourceSubmit(ctx, m, rev); err != nil {
			t.Fatal(err)
		}
		if st, _ := status.Read(sid); st.State != "working" {
			t.Fatalf("record = %+v", st)
		}
	})
}

// Both send routes answer delivery_unconfirmed for a prompt opencode never took.
func TestConfirmedSendToOpencodePane(t *testing.T) {
	for _, c := range []struct {
		name, path, body string
		handle           http.HandlerFunc
		accept           bool
		want             int
	}{
		{"input lost", "input", `{"prompt":"reply OK","confirm":true}`, HandleSessionInput, false, http.StatusBadGateway},
		{"input accepted", "input", `{"prompt":"reply OK","confirm":true}`, HandleSessionInput, true, http.StatusOK},
		{"turn lost", "turn", `{"op":"start","prompt":"reply OK","confirm_submit":true}`, HandleSessionTurn, false, http.StatusBadGateway},
		{"turn accepted", "turn", `{"op":"start","prompt":"reply OK","confirm_submit":true}`, HandleSessionTurn, true, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newBootPane(t, "oc_send_"+strings.ReplaceAll(c.name, " ", "_"), "ready")
			p.finishBoot()
			prev := sourceConfirmWindow
			t.Cleanup(func() { sourceConfirmWindow = prev })
			sourceConfirmWindow = 2 * time.Second
			db := ocStore(t)
			m, _ := session.ReadMeta(p.name)
			done := make(chan struct{})
			go func() {
				defer close(done)
				if !c.accept {
					return
				}
				// opencode takes the prompt once the pane has read the line.
				for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
					if b, _ := os.ReadFile(p.got); strings.Contains(string(b), "reply OK") {
						ocAccept(t, db, m.CWD())
						return
					}
				}
			}()
			req := httptest.NewRequest("POST", "/sessions/"+p.name+"/"+c.path, strings.NewReader(c.body))
			req.SetPathValue("name", p.name)
			w := httptest.NewRecorder()
			c.handle(w, req)
			<-done
			if w.Code != c.want {
				t.Fatalf("status %d %s, want %d", w.Code, w.Body, c.want)
			}
			if c.want != http.StatusOK && !strings.Contains(w.Body.String(), "delivery_unconfirmed") {
				t.Fatalf("body %s", w.Body)
			}
			if got := status.InputNotDelivered(session.UUID(m.Dir, m.Name)); got != !c.accept {
				t.Fatalf("inputNotDelivered = %v", got)
			}
			WaitInputMirrors()
		})
	}
}
