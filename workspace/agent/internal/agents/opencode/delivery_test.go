package opencode

import (
	"context"
	"database/sql"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

const idlePane = "  ┃  Build auto · Claude\n  ╹▀▀▀▀\n   /work          ctrl+p commands\n"

// deliveryFixture is a Terminal slot whose store holds one old conversation (ses_own) with an old
// message, the pane idle.
func deliveryFixture(t *testing.T) (session.Meta, *sql.DB) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("OPENCODE_DB", "")
	db := openTestStore(t)
	if _, err := db.Exec(`CREATE TABLE session_inbox (id TEXT PRIMARY KEY, session_id TEXT NOT NULL,
		type TEXT NOT NULL, payload TEXT NOT NULL, time_created INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "ocdelivery", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI,
		CreatedAt: time.UnixMilli(1000).Format(time.RFC3339)}
	addStoreSession(t, db, "ses_own", "", 1500, 1500)
	storedMsg(t, db, "ses_own", "msg_old", 2000)
	sids.Write(session.UUID(m.Dir, m.Name), "ses_own")
	t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
	pane := idlePane
	setPane(t, &pane)
	setPaneEnviron(t, []string{"HOME=" + paths.HomeDir()})
	return m, db
}

// setPaneEnviron is the launch environment the fixture's pane answers with; nil is unreadable.
func setPaneEnviron(t *testing.T, environ []string) {
	t.Helper()
	prev := paneEnviron
	paneEnviron = func(string) ([]string, bool) { return environ, environ != nil }
	t.Cleanup(func() { paneEnviron = prev })
}

func setPane(t *testing.T, pane *string) {
	t.Helper()
	prev := capturePane
	capturePane = func(context.Context, string) string { return *pane }
	t.Cleanup(func() { capturePane = prev })
}

func storedMsg(t *testing.T, db *sql.DB, ses, id string, created int64) {
	t.Helper()
	storedPrompt(t, db, ses, id, created, "hi")
}

func storedPrompt(t *testing.T, db *sql.DB, ses, id string, created int64, text string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"text": text})
	if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, 'user', 1, ?, ?, ?)`, id, ses, created, created, string(data)); err != nil {
		t.Fatal(err)
	}
}

const runningPane = "  ┃  Build auto · Claude\n  ╹▀▀▀▀\n   ■■■⬝⬝ esc interrupt          ctrl+p commands\n"

// otherSlot records ses as the conversation of a second opencode slot in the same directory.
func otherSlot(t *testing.T, ses string) {
	t.Helper()
	o := session.Meta{Name: "ocother", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI}
	session.WriteMeta(o)
	sids.Write(session.UUID(o.Dir, o.Name), ses)
	t.Cleanup(func() { sids.Remove(session.UUID(o.Dir, o.Name)) })
}

func execStore(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func TestInputSeen(t *testing.T) {
	const mark = "5000"
	const (
		seen    = iota // the prompt arrived
		missing        // a definite "nothing arrived"
		unknown        // a negative could be wrong
	)
	cases := []struct {
		name string
		add  func(t *testing.T, db *sql.DB)
		want int
	}{
		{"nothing since the mark", func(*testing.T, *sql.DB) {}, missing},
		{"a message before the mark", func(t *testing.T, db *sql.DB) { storedMsg(t, db, "ses_own", "m", 4999) }, missing},
		{"a message at the mark", func(t *testing.T, db *sql.DB) { storedMsg(t, db, "ses_own", "m", 5000) }, seen},
		{"a model switch and the previous turn's tail", func(t *testing.T, db *sql.DB) {
			for _, typ := range []string{"model-switched", "assistant", "idle"} {
				execStore(t, db, `INSERT INTO session_message VALUES ('`+typ+`', 'ses_own', '`+typ+`', 2, 6000, 6000, '{}')`)
			}
		}, missing},
		{"input queued behind a turn", func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_inbox VALUES ('i', 'ses_own', 'user', '{}', 6000)`)
		}, seen},
		{"a queued compaction", func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_inbox VALUES ('i', 'ses_own', 'compaction', '{}', 6000)`)
		}, missing},
		{"the first message of a conversation opened since", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_new", "", 5500, 5500)
			storedMsg(t, db, "ses_new", "m", 5600)
		}, seen},
		{"an opened conversation with no message", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_empty", "", 5500, 5500)
		}, missing},
		{"a conversation another slot opened since", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_b", "", 5500, 5500)
			storedMsg(t, db, "ses_b", "m", 5600)
			otherSlot(t, "ses_b")
		}, unknown},
		{"another slot's older conversation, which the pane may show", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_b", "", 1600, 6000)
			storedMsg(t, db, "ses_b", "m", 6000)
			otherSlot(t, "ses_b")
		}, unknown},
		{"the recorded conversation an old slot holds too", func(t *testing.T, db *sql.DB) {
			otherSlot(t, "ses_own")
			storedMsg(t, db, "ses_own", "m", 6000)
		}, seen},
		{"an older conversation nobody holds", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_old", "", 1400, 6000)
			storedMsg(t, db, "ses_old", "m", 6000)
		}, unknown},
		{"a conversation of another directory, picked in the pane", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_far", "", 1400, 6000)
			execStore(t, db, `UPDATE session_v2 SET directory = '/elsewhere' WHERE id = 'ses_far'`)
			storedMsg(t, db, "ses_far", "m", 6000)
		}, unknown},
		{"a conversation opened since in another directory", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_far", "", 5500, 5500)
			execStore(t, db, `UPDATE session_v2 SET directory = '/elsewhere' WHERE id = 'ses_far'`)
			storedMsg(t, db, "ses_far", "m", 5600)
		}, unknown},
		{"a conversation this slot has not recorded, opened before the mark", func(t *testing.T, db *sql.DB) {
			sids.Remove(session.UUID("/work", "ocdelivery"))
			storedMsg(t, db, "ses_own", "m", 6000)
		}, unknown},
		{"a subagent's conversation", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_kid", "ses_own", 5500, 5500)
			storedMsg(t, db, "ses_kid", "m", 5600)
		}, missing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, db := deliveryFixture(t)
			c.add(t, db)
			gotSeen, known := InputSeen(m, mark)
			got := unknown
			switch {
			case gotSeen && known:
				got = seen
			case known:
				got = missing
			}
			if got != c.want {
				t.Fatalf("seen=%v known=%v, want case %d", gotSeen, known, c.want)
			}
		})
	}
}

// A fresh slot has no recorded conversation: the first prompt's opens one.
func TestInputSeenFirstPromptOfAFreshSlot(t *testing.T) {
	m, db := deliveryFixture(t)
	m.Dir = "/fresh"
	if seen, known := InputSeen(m, "5000"); seen || !known {
		t.Fatalf("before: seen=%v known=%v", seen, known)
	}
	if _, err := db.Exec(`INSERT INTO session_v2 VALUES ('ses_first', NULL, 'build', '{}', '/fresh', 5500, 5500)`); err != nil {
		t.Fatal(err)
	}
	storedMsg(t, db, "ses_first", "m", 5600)
	if seen, known := InputSeen(m, "5000"); !seen || !known {
		t.Fatalf("after: seen=%v known=%v", seen, known)
	}
}

// Unknown, never "not seen", when the question cannot be answered.
func TestInputSeenUnknown(t *testing.T) {
	m, db := deliveryFixture(t)
	pane := runningPane
	setPane(t, &pane)
	if _, known := InputSeen(m, "5000"); known {
		t.Error("a running turn with nothing new must be unknown")
	}
	pane = ""
	if _, known := InputSeen(m, "5000"); known {
		t.Error("a pane that cannot be read must be unknown")
	}
	storedMsg(t, db, "ses_own", "m", 6000)
	if seen, known := InputSeen(m, "5000"); !seen || !known {
		t.Error("a new message is seen whatever the pane says")
	}
	pane = idlePane
	if _, known := InputSeen(m, "not a mark"); known {
		t.Error("bad mark")
	}
	managed := m
	managed.Driver = session.DriverManaged
	if _, known := InputSeen(managed, "5000"); known {
		t.Error("managed reports its own turns")
	}
	t.Setenv("HOME", t.TempDir())
	if _, known := InputSeen(m, "5000"); known {
		t.Error("no store")
	}
}

// With opencode's data moved, the store at the default place says nothing either way.
func TestInputSeenWithTheDataMoved(t *testing.T) {
	m, _ := deliveryFixture(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if _, known := InputSeen(m, "5000"); known {
		t.Error("want unknown")
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(paths.HomeDir(), ".local", "share")+"/")
	if _, known := InputSeen(m, "5000"); !known {
		t.Error("the default place spelled out is the same store")
	}
}

func TestPromptSeen(t *testing.T) {
	const prompt = "please run the release checks"
	const (
		seen = iota
		missing
		unknown
	)
	since := time.UnixMilli(5000)
	own := func(text string) func(*testing.T, *sql.DB) {
		return func(t *testing.T, db *sql.DB) { storedPrompt(t, db, "ses_own", "m", 6000, text) }
	}
	other := func(t *testing.T, db *sql.DB, ses, dir, text string) {
		addStoreSession(t, db, ses, "", 1400, 6000)
		execStore(t, db, `UPDATE session_v2 SET directory = '`+dir+`' WHERE id = '`+ses+`'`)
		storedPrompt(t, db, ses, "m_"+ses, 6000, text)
	}
	cases := []struct {
		name   string
		prompt string
		add    func(t *testing.T, db *sql.DB)
		want   int
	}{
		{"nothing arrived", prompt, func(*testing.T, *sql.DB) {}, missing},
		{"the prompt", prompt, own(prompt), seen},
		{"the prompt before the send", prompt, func(t *testing.T, db *sql.DB) { storedPrompt(t, db, "ses_own", "m", 4999, prompt) }, missing},
		{"another prompt", prompt, own("something typed by hand"), missing},
		{"queued behind a turn", prompt, func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_inbox VALUES ('i', 'ses_own', 'user', '{"text":"`+prompt+`"}', 6000)`)
		}, seen},
		{"a shell command typed by hand", prompt, func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_message VALUES ('s', 'ses_own', 'shell', 2, 6000, 6000, '{}')`)
		}, missing},
		{"after a draft left in the composer", prompt, own("half a sentence " + prompt), seen},
		{"a short prompt inside another one", "ok", own("looks ok to me"), missing},
		{"a short prompt alone", "ok", own("ok"), seen},
		// What a paste does to the text on the way in (2.5.1).
		{"CR LF, ANSI and a folded paste's trailing space", "  one line\r\n\x1b[31mtwo\x1b[0m\x7f lines  \n", own("one line\n\ntwo lines "), seen},
		{"a pasted image path", "/tmp/shot.PNG", own("[Image 1] "), unknown},
		{"a lost image path", "/tmp/shot.png", func(*testing.T, *sql.DB) {}, missing},
		{"an image path kept as text", "look at /tmp/shot.png", own("look at /tmp/shot.png"), seen},
		{"another slot's conversation took another prompt", prompt, func(t *testing.T, db *sql.DB) {
			other(t, db, "ses_b", "/work", "their own work")
			otherSlot(t, "ses_b")
		}, missing},
		{"another slot's conversation took this text", prompt, func(t *testing.T, db *sql.DB) {
			other(t, db, "ses_b", "/work", prompt)
			otherSlot(t, "ses_b")
		}, unknown},
		{"an older conversation nobody holds", prompt, func(t *testing.T, db *sql.DB) { other(t, db, "ses_old", "/work", prompt) }, seen},
		{"a conversation of another directory", prompt, func(t *testing.T, db *sql.DB) { other(t, db, "ses_far", "/elsewhere", prompt) }, unknown},
		{"a subagent's conversation", prompt, func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_kid", "ses_own", 5500, 5500)
			storedPrompt(t, db, "ses_kid", "m", 5600, prompt)
		}, missing},
		{"a row that is not JSON", prompt, func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_message VALUES ('x', 'ses_own', 'user', 2, 6000, 6000, 'not json')`)
		}, unknown},
		{"a row with its text somewhere else", prompt, func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_inbox VALUES ('i', 'ses_own', 'user', '{"prompt":"x"}', 6000)`)
		}, unknown},
		{"no inbox table", prompt, func(t *testing.T, db *sql.DB) { execStore(t, db, `DROP TABLE session_inbox`) }, unknown},
		{"a blank prompt", " \n", own(prompt), unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, db := deliveryFixture(t)
			c.add(t, db)
			gotSeen, known := PromptSeen(m, since, c.prompt)
			got := unknown
			switch {
			case gotSeen && known:
				got = seen
			case known:
				got = missing
			}
			if got != c.want {
				t.Fatalf("seen=%v known=%v, want case %d", gotSeen, known, c.want)
			}
		})
	}
}

// A running turn hides a lost prompt only while the conversation took nothing else.
func TestPromptSeenWhileATurnRuns(t *testing.T) {
	m, db := deliveryFixture(t)
	pane := runningPane
	setPane(t, &pane)
	if _, known := PromptSeen(m, time.UnixMilli(5000), "reply OK"); known {
		t.Error("nothing arrived under a running turn: want unknown")
	}
	storedPrompt(t, db, "ses_own", "m", 6000, "typed by hand")
	if seen, known := PromptSeen(m, time.UnixMilli(5000), "reply OK"); seen || !known {
		t.Errorf("seen=%v known=%v: an accepted prompt would be in the store by now", seen, known)
	}
}

// A positive row stands whatever opencode's environment says; a negative needs the Agent and the
// pane to agree with the store that is read.
func TestDeliveryWithAnotherDataRoot(t *testing.T) {
	home := func(extra ...string) func() []string {
		return func() []string { return append([]string{"HOME=" + paths.HomeDir()}, extra...) }
	}
	cases := []struct {
		name  string
		pane  func() []string
		known bool
	}{
		{"default", home(), true},
		{"the default spelled out", func() []string {
			return home("XDG_DATA_HOME=" + filepath.Join(paths.HomeDir(), ".local", "share") + "/")()
		}, true},
		{"XDG_DATA_HOME in the pane only", home("XDG_DATA_HOME=/srv/data"), false},
		{"OPENCODE_DB in the pane", home("OPENCODE_DB=/srv/other.db"), false},
		{"another HOME", func() []string { return []string{"HOME=/srv/home"} }, false},
		{"unreadable", func() []string { return nil }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, db := deliveryFixture(t)
			setPaneEnviron(t, c.pane())
			if _, known := InputSeen(m, "5000"); known != c.known {
				t.Errorf("InputSeen known = %v, want %v", known, c.known)
			}
			if _, known := PromptSeen(m, time.UnixMilli(5000), "reply OK"); known != c.known {
				t.Errorf("PromptSeen known = %v, want %v", known, c.known)
			}
			storedPrompt(t, db, "ses_own", "m", 6000, "reply OK")
			if seen, known := InputSeen(m, "5000"); !seen || !known {
				t.Errorf("InputSeen with a row: seen=%v known=%v", seen, known)
			}
			if seen, known := PromptSeen(m, time.UnixMilli(5000), "reply OK"); !seen || !known {
				t.Errorf("PromptSeen with a row: seen=%v known=%v", seen, known)
			}
		})
	}
}

// A store without the inbox cannot say: an input queued there would read as lost.
func TestInputSeenWithoutInboxIsUnknown(t *testing.T) {
	m, db := deliveryFixture(t)
	if _, err := db.Exec(`DROP TABLE session_inbox`); err != nil {
		t.Fatal(err)
	}
	if _, known := InputSeen(m, "5000"); known {
		t.Error("want unknown")
	}
}

func TestTurnMark(t *testing.T) {
	m, _ := deliveryFixture(t)
	before := time.Now().UnixMilli()
	mark, ok := TurnMark(m)
	got, err := strconv.ParseInt(mark, 10, 64)
	if !ok || err != nil || got < before || got > time.Now().UnixMilli() {
		t.Fatalf("mark = %q %v", mark, ok)
	}
	pane := runningPane
	setPane(t, &pane)
	if _, ok := TurnMark(m); ok {
		t.Error("a running turn gives no mark: the prompt queues behind it")
	}
	pane = ""
	if _, ok := TurnMark(m); ok {
		t.Error("a pane that cannot be read gives no mark")
	}
	pane = idlePane
	m.Driver = session.DriverManaged
	if _, ok := TurnMark(m); ok {
		t.Error("managed gives no mark")
	}
}

func TestPaneRunning(t *testing.T) {
	for pane, want := range map[string]bool{
		runningPane: true,
		"  ┃\n   ■■ esc again to interrupt    ctrl+p commands\n":                  true,
		"  press esc interrupt to stop\n\n\n  ┃ x\n  ╹▀\n  /w  ctrl+p commands\n": false,
		"": false,
	} {
		if got := paneRunning(pane); got != want {
			t.Errorf("paneRunning(%q) = %v", pane, got)
		}
	}
}

// The prompt may be taken while the pane is being read, by a turn that is over by then.
func TestInputSeenReadsTheStoreAfterThePane(t *testing.T) {
	m, db := deliveryFixture(t)
	prev := capturePane
	t.Cleanup(func() { capturePane = prev })
	capturePane = func(context.Context, string) string {
		storedMsg(t, db, "ses_own", "late", 6000)
		return idlePane
	}
	if seen, known := InputSeen(m, "5000"); !seen || !known {
		t.Fatalf("seen=%v known=%v", seen, known)
	}
}

// A tmux that stops answering costs a send probeTimeout, and is not read as an idle pane.
func TestTurnMarkWithAHungPane(t *testing.T) {
	m, _ := deliveryFixture(t)
	prev, prevTimeout := capturePane, probeTimeout
	release := make(chan struct{})
	t.Cleanup(func() { close(release); capturePane, probeTimeout = prev, prevTimeout })
	probeTimeout = 20 * time.Millisecond
	capturePane = func(context.Context, string) string { <-release; return idlePane }
	start := time.Now()
	if _, ok := TurnMark(m); ok {
		t.Error("want no mark")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %s", d)
	}
}

// A pane that cannot be resolved must not read as whatever pane tmux has current.
func TestCapturePaneOfAMissingSession(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	if out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", "claude_ocother", "echo OTHERPANE; sleep 60"); err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Run("kill-session", "-t", session.ExactTarget("claude_ocother")) })
	ctx := context.Background()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(capturePane(ctx, "claude_ocother"), "OTHERPANE"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("control: the live pane was never read")
		}
	}
	if got := capturePane(ctx, "claude_ocgone"); got != "" {
		t.Fatalf("read another session's pane: %q", got)
	}
}

// A create's first prompt counts in the slot's recorded conversation only; with none recorded (a
// --standalone pane), in one no other slot holds that was opened no earlier than the slot.
func TestInitialPromptSeen(t *testing.T) {
	const since, prompt = 5000, "reply OK"
	cases := []struct {
		name     string
		recorded bool
		add      func(t *testing.T, db *sql.DB)
		want     bool
	}{
		{"the recorded conversation", true, func(t *testing.T, db *sql.DB) { storedPrompt(t, db, "ses_own", "m", 6000, prompt) }, true},
		{"recorded, another conversation opened since", true, func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_new", "", 5500, 5500)
			storedPrompt(t, db, "ses_new", "m", 6000, prompt)
		}, false},
		{"recorded, an older conversation of the directory", true, func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_old", "", 1600, 6000)
			storedPrompt(t, db, "ses_old", "m", 6000, prompt)
		}, false},
		{"the prompt from before the keys", true, func(t *testing.T, db *sql.DB) { storedPrompt(t, db, "ses_own", "m", 4000, prompt) }, false},
		{"another input", true, func(t *testing.T, db *sql.DB) { storedPrompt(t, db, "ses_own", "m", 6000, "what is the time") }, false},
		{"queued behind a turn", true, func(t *testing.T, db *sql.DB) {
			execStore(t, db, `INSERT INTO session_inbox VALUES ('i', 'ses_own', 'user', '{"text":"reply OK"}', 6000)`)
		}, true},
		{"none recorded, a conversation opened for this slot", false, func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_new", "", 1600, 6000)
			storedPrompt(t, db, "ses_new", "m", 6000, prompt)
		}, true},
		{"none recorded, a conversation older than the slot", false, func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_before", "", 500, 6000)
			storedPrompt(t, db, "ses_before", "m", 6000, prompt)
		}, false},
		{"none recorded, another slot's conversation", false, func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_b", "", 1600, 6000)
			storedPrompt(t, db, "ses_b", "m", 6000, prompt)
			otherSlot(t, "ses_b")
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, db := deliveryFixture(t)
			if !c.recorded {
				sids.Remove(session.UUID(m.Dir, m.Name))
			}
			c.add(t, db)
			seen, _ := InitialPromptSeen(m, time.UnixMilli(since), "", prompt)
			if seen != c.want {
				t.Fatalf("seen = %v, want %v", seen, c.want)
			}
		})
	}
}
