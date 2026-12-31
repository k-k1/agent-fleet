package sessionx

// A prompt an opencode Terminal session never received (#6398): the same verdict as for the
// hook-less kinds, read off opencode's store, plus the synchronous answer to a confirm send.

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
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

// ocAccept is opencode taking prompt now: the first one's conversation and user message.
func ocAccept(t *testing.T, db *sql.DB, dir, prompt string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"text": prompt})
	if err != nil {
		t.Error(err)
		return
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT OR IGNORE INTO session_v2 VALUES ('ses_1', NULL, 'build', '{}', ?, ?, ?)`, dir, now, now); err != nil {
		t.Error(err) // a goroutine calls this: no FailNow
		return
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_1', 'ses_1', 'user', 1, ?, ?, ?)`, now, now, string(data)); err != nil {
		t.Error(err)
	}
}

// ocProbeBudget keeps the pane reads behind the turn mark and the delivery verdict from running
// out of their 2 s on a loaded host, which reads as "no mark" or "unjudged".
func ocProbeBudget(t *testing.T) {
	t.Helper()
	t.Cleanup(opencode.SetProbeTimeoutForTest(time.Minute))
}

// ocSession is an opencode Terminal session on an idle pane, with an empty store.
func ocSession(t *testing.T, name string) (*bootPane, session.Meta, string, *sql.DB) {
	t.Helper()
	// Before the pane: its tmux server takes this environment, and the check reads the pane's.
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("OPENCODE_DB", "")
	p := newBootPane(t, name, "ready")
	p.finishBoot()
	ocProbeBudget(t)
	db := ocStore(t)
	m, ok := session.ReadMeta(name)
	if !ok {
		t.Fatal("no meta")
	}
	return p, m, session.UUID(m.Dir, m.Name), db
}

// sentNow is what submitPromptTUI leaves behind for "reply OK" typed now.
func sentNow(t *testing.T, m session.Meta) typedSend {
	t.Helper()
	pre := captureTurnMark(m.Name)
	if !pre.ok {
		t.Fatal("control: no turn mark")
	}
	at := time.Now()
	return typedSend{workingRev: markSessionWorkingFrom(m.Name, pre), turn: pre, prompt: "reply OK", at: at}
}

// wantConfirm runs confirmSourceSubmit and checks its verdict: "seen", "lost" or "unjudged".
func wantConfirm(t *testing.T, ctx context.Context, m session.Meta, sent typedSend, want string) {
	t.Helper()
	confirmed, err := confirmSourceSubmit(ctx, m, sent)
	got := "unjudged"
	switch {
	case err != nil:
		got = "lost"
	case confirmed:
		got = "seen"
	}
	if got != want || (confirmed && err != nil) {
		t.Fatalf("confirmed=%v err=%v, want %s", confirmed, err, want)
	}
}

func TestOpencodeLostPromptDoesNotStayWorking(t *testing.T) {
	_, m, sid, db := ocSession(t, "oc_lost")
	sentNow(t, m)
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
	ocAccept(t, db, m.CWD(), "reply OK")
	if got := wireSession(m, true); got.State != "idle" || !got.InputNotDelivered {
		t.Fatalf("late row: state=%q notDelivered=%v", got.State, got.InputNotDelivered)
	}
}

func TestOpencodeAcceptedPromptStaysWorking(t *testing.T) {
	_, m, sid, db := ocSession(t, "oc_accepted")
	sentNow(t, m)
	ocAccept(t, db, m.CWD(), "reply OK")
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

// A launch prompt that is a slash command starts no turn and leaves nothing to judge it by.
func TestOpencodeInitialSlashCommandIsNotJudged(t *testing.T) {
	for prompt, judged := range map[string]bool{"/new": false, "reply OK": true} {
		t.Run(strings.TrimPrefix(prompt, "/"), func(t *testing.T) {
			_, m, sid, _ := ocSession(t, "oc_initial_"+strings.Fields(strings.TrimPrefix(prompt, "/"))[0])
			typeInitialPrompt(m.Name, prompt)
			if _, ok := status.TurnMarkOf(sid); ok != judged {
				t.Fatalf("mark recorded = %v, want %v", ok, judged)
			}
			pastWindow(t)
			if got := wireSession(m, true); got.InputNotDelivered != judged {
				t.Fatalf("notDelivered = %v, want %v", got.InputNotDelivered, judged)
			}
		})
	}
}

func TestConfirmSourceSubmit(t *testing.T) {
	for _, c := range []struct {
		name       string
		prompt     string
		known      bool
		seen       bool
		atDeadline bool
		cancelAt   time.Duration
		want       string
		elapsed    time.Duration
	}{
		{name: "lost", prompt: "reply OK", known: true, atDeadline: true, want: "lost"},
		{name: "source cannot tell", prompt: "reply OK", atDeadline: true, want: "unjudged"},
		{name: "accepted at once", prompt: "reply OK", known: true, seen: true, want: "seen"},
		{name: "accepted on retry", prompt: "reply OK", known: true, seen: true, want: "seen", elapsed: deliveryPoll},
		{name: "nothing to judge by", want: "seen"},
		{name: "caller gave up", prompt: "reply OK", known: true, cancelAt: deliveryPoll / 2, want: "unjudged", elapsed: deliveryPoll / 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := session.Meta{Kind: session.KindOpencode, Name: "oc_confirm"}
				sent := typedSend{prompt: c.prompt, at: time.Now()}
				editLiveStateTraits(t, m.Kind, func(tr *agents.LiveStateTraits) {
					tr.PromptSeen = func(meta session.Meta, since time.Time, prompt string) (bool, bool) {
						if c.prompt == "" {
							t.Fatal("probed the source without a prompt")
						}
						if meta.Name != m.Name || meta.Kind != m.Kind || !since.Equal(sent.at) || prompt != sent.prompt {
							t.Fatalf("PromptSeen got (%q, %q, %v, %q), want (%q, %q, %v, %q)",
								meta.Name, meta.Kind, since, prompt, m.Name, m.Kind, sent.at, sent.prompt)
						}
						elapsed := time.Since(sent.at)
						known := c.known
						if c.atDeadline && elapsed < sourceConfirmWindow {
							// Earlier evidence disagrees so the verdict must use the last probe.
							known = !known
						}
						return c.seen && elapsed >= c.elapsed, known
					}
				})
				ctx := context.Background()
				if c.cancelAt > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, c.cancelAt)
					defer cancel()
				}
				wantConfirm(t, ctx, m, sent, c.want)
				elapsed := time.Since(sent.at)
				if c.atDeadline {
					// The first poll at or after the deadline makes the verdict.
					if elapsed < sourceConfirmWindow || elapsed >= sourceConfirmWindow+deliveryPoll {
						t.Fatalf("returned after %s, want a poll in [%s, %s)", elapsed, sourceConfirmWindow, sourceConfirmWindow+deliveryPoll)
					}
				} else if elapsed != c.elapsed {
					t.Fatalf("returned after %s, want %s", elapsed, c.elapsed)
				}
			})
		})
	}
}

// The pane inherits the tmux server's XDG_DATA_HOME, not the Agent's: opencode in it then writes a
// store the check does not read, and an empty default one says nothing.
func TestOpencodePaneWithItsOwnDataRootIsNotJudged(t *testing.T) {
	prev := sourceConfirmWindow
	sourceConfirmWindow = 50 * time.Millisecond
	t.Cleanup(func() { sourceConfirmWindow = prev })

	t.Setenv("XDG_DATA_HOME", t.TempDir())
	p := newBootPane(t, "oc_own_root", "ready")
	p.finishBoot()
	ocProbeBudget(t)
	t.Setenv("XDG_DATA_HOME", "")
	ocStore(t)
	m, ok := session.ReadMeta(p.name)
	if !ok {
		t.Fatal("no meta")
	}
	sent := sentNow(t, m)
	wantConfirm(t, context.Background(), m, sent, "unjudged")
	pastWindow(t)
	if got := wireSession(m, true); got.InputNotDelivered || got.State != "working" {
		t.Fatalf("state=%q notDelivered=%v, want it left alone", got.State, got.InputNotDelivered)
	}
}

// Both send routes answer delivery_unconfirmed for a prompt opencode never took, and /turn does
// not claim a confirmation it could not make.
func TestConfirmedSendToOpencodePane(t *testing.T) {
	for _, c := range []struct {
		name, path, body string
		handle           http.HandlerFunc
		takes            string // the prompt opencode records once the pane has read the line
		unreadable       bool
		want             int
		flagged          bool
		reply            string
	}{
		{name: "input lost", path: "input", body: `{"prompt":"reply OK","confirm":true}`, handle: HandleSessionInput,
			want: http.StatusBadGateway, flagged: true, reply: "delivery_unconfirmed"},
		{name: "input accepted", path: "input", body: `{"prompt":"reply OK","confirm":true}`, handle: HandleSessionInput,
			takes: "reply OK", want: http.StatusOK},
		{name: "input overtaken", path: "input", body: `{"prompt":"reply OK","confirm":true}`, handle: HandleSessionInput,
			takes: "something else", want: http.StatusBadGateway, reply: "delivery_unconfirmed"},
		{name: "turn lost", path: "turn", body: `{"op":"start","prompt":"reply OK","confirm_submit":true}`, handle: HandleSessionTurn,
			want: http.StatusBadGateway, flagged: true, reply: "delivery_unconfirmed"},
		{name: "turn accepted", path: "turn", body: `{"op":"start","prompt":"reply OK","confirm_submit":true}`, handle: HandleSessionTurn,
			takes: "reply OK", want: http.StatusOK, reply: `"submit_confirmed":true`},
		{name: "turn unjudged", path: "turn", body: `{"op":"start","prompt":"reply OK","confirm_submit":true}`, handle: HandleSessionTurn,
			unreadable: true, want: http.StatusOK, reply: `"submit_confirmed":false`},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, m, sid, db := ocSession(t, "oc_send_"+strings.ReplaceAll(c.name, " ", "_"))
			if c.unreadable {
				if _, err := db.Exec(`DROP TABLE session_inbox`); err != nil {
					t.Fatal(err)
				}
			}
			// The cases that see the row return at once; the others wait this out.
			prev := sourceConfirmWindow
			t.Cleanup(func() { sourceConfirmWindow = prev })
			sourceConfirmWindow = 2 * time.Second
			done := make(chan struct{})
			// No probe reads the store before the writer below is finished with it. Otherwise a
			// slow host ends the window first, and "input overtaken" passes without the other
			// prompt ever being judged, or reads a store mid-commit and answers "unjudged".
			editLiveStateTraits(t, m.Kind, func(tr *agents.LiveStateTraits) {
				seenBy := tr.PromptSeen
				tr.PromptSeen = func(meta session.Meta, since time.Time, prompt string) (bool, bool) {
					<-done
					return seenBy(meta, since, prompt)
				}
			})
			go func() {
				defer close(done)
				if c.takes == "" {
					return
				}
				// opencode takes a prompt once the pane has read the line.
				for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
					if b, _ := os.ReadFile(p.got); strings.Contains(string(b), "reply OK") {
						ocAccept(t, db, m.CWD(), c.takes)
						return
					}
				}
			}()
			req := httptest.NewRequest("POST", "/sessions/"+p.name+"/"+c.path, strings.NewReader(c.body))
			req.SetPathValue("name", p.name)
			w := httptest.NewRecorder()
			c.handle(w, req)
			<-done
			if w.Code != c.want || !strings.Contains(w.Body.String(), c.reply) {
				t.Fatalf("status %d %s, want %d with %q", w.Code, w.Body, c.want, c.reply)
			}
			if c.flagged {
				if st, _ := status.Read(sid); st.State != "working" || st.InputNotDelivered {
					t.Fatalf("after synchronous confirmation: state=%q notDelivered=%v, want working and unflagged", st.State, st.InputNotDelivered)
				}
			}
			pastWindow(t)
			if got := wireSession(m, true).InputNotDelivered; got != c.flagged {
				t.Fatalf("inputNotDelivered after the window = %v", got)
			}
			WaitInputMirrors()
		})
	}
}
