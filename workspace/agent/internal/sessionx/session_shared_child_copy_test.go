package sessionx

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// noticeSend is one captured shared-copy notice.
type noticeSend struct{ parent, sibling, text string }

// childCopyEnv is sharedCopyEnv plus the parent's implementer child "impl" in a worktree of its
// own (canonical, existing). alive decides liveness by name; the notice loop is stepped by hand and
// its sends are captured, answering ok.
func childCopyEnv(t *testing.T) (env *spawnEnv, wt string, alive map[string]bool, prompts chan string, sends *[]noticeSend) {
	t.Helper()
	env, _, _, prompts = sharedCopyEnv(t)
	wt = filepath.Join(env.home, "repos", "app@impl")
	if err := os.MkdirAll(filepath.Join(wt, "console"), 0o755); err != nil {
		t.Fatal(err)
	}
	wt, _ = filepath.EvalSymlinks(wt)
	env.fixture(session.Meta{Name: "impl", Kind: session.KindClaude, Dir: wt,
		Origin: session.OriginSession, OriginSession: "parent1"})
	alive = map[string]bool{"parent1": true, "stranger": true, "impl": true}
	sessionAliveFn = func(m session.Meta) bool { return alive[m.Name] }
	kick, send := sharedCopyNoticeKick, sharedCopyNoticeSend
	sharedCopyNoticeKick = func() {}
	sends = &[]noticeSend{}
	sharedCopyNoticeSend = func(parent, sibling, text string) bool {
		*sends = append(*sends, noticeSend{parent, sibling, text})
		return true
	}
	t.Cleanup(func() { sharedCopyNoticeKick, sharedCopyNoticeSend = kick, send })
	return env, wt, alive, prompts, sends
}

func createdMeta(t *testing.T, raw []byte) session.Meta {
	t.Helper()
	var created session.Session
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	m, ok := session.ReadMeta(created.Name)
	if !ok {
		t.Fatalf("no meta for %s", created.Name)
	}
	return m
}

// The reviewer starts in the implementer's worktree while the implementer is live: canonical Dir,
// the sibling warning naming it as working, and the implementer is told once, from the parent.
func TestSharedChildCopyLiveSibling(t *testing.T) {
	env, wt, _, prompts, sends := childCopyEnv(t)
	before := countChildren("parent1")
	code, raw := env.create(sharedBody(wt, map[string]any{"initial_prompt": "review it", "subdir": "console",
		"idempotency_key": "live"}))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", code, raw)
	}
	m := createdMeta(t, raw)
	if m.Dir != wt {
		t.Fatalf("reviewer Dir = %q, want %q", m.Dir, wt)
	}
	if got := countChildren("parent1"); got != before+1 {
		t.Fatalf("children = %d, want %d: the reviewer takes one of the parent's slots", got, before+1)
	}
	p := <-prompts
	if !strings.HasPrefix(p, "[agent-fleet:spawn from=parent1] review it") ||
		!strings.Contains(p, "[agent-fleet:shared-working-copy] You share this working copy, its index and its branch with impl (working in it right now)") ||
		strings.Contains(p, "with your parent session") || !strings.Contains(p, "explicitly by path") {
		t.Fatalf("first prompt lacks the sibling warning: %q", p)
	}
	if _, ok := sharedCopyNotices.Read(m.Name); !ok {
		t.Fatal("no notice recorded for the sibling")
	}
	if left := sharedCopyNoticeStep(); left != 0 {
		t.Fatalf("records left = %d, want 0 after a live sibling was told", left)
	}
	if len(*sends) != 1 || (*sends)[0].parent != "parent1" || (*sends)[0].sibling != "impl" ||
		!strings.Contains((*sends)[0].text, m.Name) || !strings.Contains((*sends)[0].text, wt) ||
		!strings.HasPrefix((*sends)[0].text, "[agent-fleet:shared-working-copy]") {
		t.Fatalf("sends = %+v, want one notice to impl from parent1 naming %s", *sends, m.Name)
	}
	if sharedCopyNoticeStep(); len(*sends) != 1 {
		t.Fatal("the sibling was told twice")
	}
}

// A stopped implementer: the reviewer still starts, the warning says the sibling may come back,
// and the notice waits — never starting the sibling — until it runs again.
func TestSharedChildCopyStoppedSibling(t *testing.T) {
	env, wt, alive, prompts, sends := childCopyEnv(t)
	alive["impl"] = false
	code, raw := env.create(sharedBody(wt, map[string]any{"initial_prompt": "review it", "idempotency_key": "stopped"}))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", code, raw)
	}
	m := createdMeta(t, raw)
	if p := <-prompts; !strings.Contains(p, "impl (stopped now; it may be resumed into this same copy at any time)") {
		t.Fatalf("first prompt lacks the stopped-sibling warning: %q", p)
	}
	for i := 0; i < 2; i++ {
		if left := sharedCopyNoticeStep(); left != 1 || len(*sends) != 0 {
			t.Fatalf("stopped sibling: left=%d sends=%+v, want the record kept and nothing sent", left, *sends)
		}
	}
	// Resumed into the same copy: nothing about it moved, and now it hears.
	if im, _ := session.ReadMeta("impl"); im.Dir != wt {
		t.Fatalf("impl Dir = %q, want %q", im.Dir, wt)
	}
	alive["impl"] = true
	alive[m.Name] = true
	if left := sharedCopyNoticeStep(); left != 0 || len(*sends) != 1 || (*sends)[0].sibling != "impl" {
		t.Fatalf("after resume: left=%d sends=%+v, want impl told once", left, *sends)
	}
}

// A send that may clear keeps the sibling for the next look; the others are told meanwhile.
func TestSharedCopyNoticeKeepsWhatCouldNotBeSent(t *testing.T) {
	_, wt, alive, _, sends := childCopyEnv(t)
	for _, n := range []string{"rev", "impl2"} {
		session.WriteMeta(session.Meta{Name: n, Kind: session.KindClaude, Dir: wt,
			Origin: session.OriginSession, OriginSession: "parent1"})
		alive[n] = true
	}
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "impl2"})
	refuse := true
	sharedCopyNoticeSend = func(parent, sibling, text string) bool {
		*sends = append(*sends, noticeSend{parent, sibling, text})
		return sibling != "impl2" || !refuse
	}
	if left := sharedCopyNoticeStep(); left != 1 {
		t.Fatalf("left = %d, want the record kept for impl2", left)
	}
	if rec, _ := sharedCopyNotices.Read("rev"); len(rec.Siblings) != 1 || rec.Siblings[0] != "impl2" {
		t.Fatalf("record = %+v, want only impl2 left", rec)
	}
	refuse = false
	if left := sharedCopyNoticeStep(); left != 0 || len(*sends) != 3 || (*sends)[2].sibling != "impl2" {
		t.Fatalf("left=%d sends=%+v, want impl2 told on the second look and impl not again", left, *sends)
	}
}

// Records nobody can use are dropped: the sharing child or a sibling archived or gone, or expired.
func TestSharedCopyNoticeDrops(t *testing.T) {
	_, wt, alive, _, sends := childCopyEnv(t)
	session.WriteMeta(session.Meta{Name: "rev", Kind: session.KindClaude, Dir: wt,
		Origin: session.OriginSession, OriginSession: "parent1"})
	alive["impl"] = false

	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "ghost"})
	rm, _ := session.ReadMeta("rev")
	rm.Archived = true
	session.WriteMeta(rm)
	if left := sharedCopyNoticeStep(); left != 0 {
		t.Fatalf("archived sharer: left = %d, want the record dropped", left)
	}
	rm.Archived = false
	session.WriteMeta(rm)

	im, _ := session.ReadMeta("impl")
	im.Archived = true
	session.WriteMeta(im)
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "ghost"})
	if left := sharedCopyNoticeStep(); left != 0 {
		t.Fatalf("archived and missing siblings: left = %d, want the record dropped", left)
	}
	im.Archived = false
	session.WriteMeta(im)

	now := sharedCopyNoticeNow
	t.Cleanup(func() { sharedCopyNoticeNow = now })
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	sharedCopyNoticeNow = func() time.Time { return time.Now().Add(sharedCopyNoticeTTL + time.Hour) }
	if left := sharedCopyNoticeStep(); left != 0 {
		t.Fatalf("expired: left = %d, want the record dropped", left)
	}
	if len(*sends) != 0 {
		t.Fatalf("sends = %+v, want none", *sends)
	}
}

// Every case the waiver must not cover still answers 409 with the flag, and nothing is queued.
func TestSharedChildCopyRefusals(t *testing.T) {
	busy := func(code int, raw []byte) bool {
		return code == http.StatusConflict && strings.Contains(string(raw), "spawn_working_copy_busy")
	}
	t.Run("without the flag", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		if code, raw := env.create(spawnBody(map[string]any{"dir": wt, "worktree": false, "idempotency_key": "noflag"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	t.Run("archived child", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		im, _ := session.ReadMeta("impl")
		im.Archived = true
		session.WriteMeta(im)
		// A live stranger makes the copy busy; an archived child is not a sibling to share with.
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: wt, Origin: session.OriginUser})
		alive := sessionAliveFn
		sessionAliveFn = func(m session.Meta) bool { return m.Name == "other1" || alive(m) }
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "archived"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	t.Run("archived child alone", func(t *testing.T) {
		env, wt, _, prompts, _ := childCopyEnv(t)
		im, _ := session.ReadMeta("impl")
		im.Archived = true
		session.WriteMeta(im)
		// Nobody is in the copy: a plain launch, but no share was granted, so no warning and no notice.
		code, raw := env.create(sharedBody(wt, map[string]any{"initial_prompt": "go", "idempotency_key": "archived-alone"}))
		if code != http.StatusCreated {
			t.Fatalf("= %d %s, want 201 into a free directory", code, raw)
		}
		if p := <-prompts; strings.Contains(p, "shared-working-copy") {
			t.Fatalf("archived child named as a sibling: %q", p)
		}
		if keys := sharedCopyNoticeKeys(); len(keys) != 0 {
			t.Fatalf("notice queued for an archived child: %v", keys)
		}
	})
	t.Run("worktree deleted", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		if err := os.RemoveAll(wt); err != nil {
			t.Fatal(err)
		}
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "deleted"})); code < 400 {
			t.Fatalf("= %d %s, want a refusal", code, raw)
		}
		if spawnChildWorkingCopy("parent1", wt) != nil {
			t.Fatal("a deleted worktree qualified as a child's copy")
		}
	})
	t.Run("stranger live in the stopped child's copy", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		alive["impl"] = false
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: wt, Origin: session.OriginUser})
		alive["other1"] = true
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "stranger"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	for _, tc := range []struct {
		name string
		m    session.Meta
	}{
		{"another session's child", session.Meta{Origin: session.OriginSession, OriginSession: "stranger"}},
		{"a fork of the child", session.Meta{Origin: session.OriginHandoff, OriginSession: "parent1"}},
		{"a Console session", session.Meta{Origin: session.OriginUser}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, alive, _, _ := childCopyEnv(t)
			other := filepath.Join(env.home, "repos", "app@other")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatal(err)
			}
			other, _ = filepath.EvalSymlinks(other)
			m := tc.m
			m.Name, m.Kind, m.Dir = "foreign", session.KindClaude, other
			env.fixture(m)
			alive["foreign"] = true
			if code, raw := env.create(sharedBody(other, map[string]any{"idempotency_key": "foreign"})); !busy(code, raw) {
				t.Fatalf("= %d %s, want 409 busy", code, raw)
			}
		})
	}
	t.Run("a fork of the child live in its copy", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		env.fixture(session.Meta{Name: "fork1", Kind: session.KindClaude, Dir: wt,
			Origin: session.OriginHandoff, OriginSession: "parent1"})
		alive["fork1"] = true
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "fork-in"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	t.Run("child with a non-canonical Dir", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		link := filepath.Join(env.home, "repos", "impl-link")
		if err := os.Symlink(wt, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		im, _ := session.ReadMeta("impl")
		im.Dir = link
		session.WriteMeta(im)
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "alias"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	t.Run("the child itself cannot spawn", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		if code, raw := env.create(sharedBody(wt, map[string]any{"origin_session": "impl", "idempotency_key": "depth"})); code < 400 ||
			!strings.Contains(string(raw), "spawn_depth") {
			t.Fatalf("= %d %s, want spawn_depth", code, raw)
		}
	})
}

// Two of the parent's children already in the copy (the implementer and an earlier reviewer)
// are both named and both told; another live child of the parent there is not a stranger.
func TestSharedChildCopyNamesEverySibling(t *testing.T) {
	env, wt, alive, prompts, sends := childCopyEnv(t)
	env.fixture(session.Meta{Name: "rev1", Kind: session.KindClaude, Dir: wt,
		Origin: session.OriginSession, OriginSession: "parent1"})
	alive["rev1"] = false
	code, raw := env.create(sharedBody(wt, map[string]any{"initial_prompt": "second look", "idempotency_key": "two"}))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	p := <-prompts
	if !strings.Contains(p, "with impl (working in it right now), rev1 (stopped now;") || !strings.Contains(p, "other sessions your parent session started") {
		t.Fatalf("warning = %q, want both siblings named in order", p)
	}
	alive["rev1"] = true
	sharedCopyNoticeStep()
	if len(*sends) != 2 || (*sends)[0].sibling != "impl" || (*sends)[1].sibling != "rev1" {
		t.Fatalf("sends = %+v, want impl and rev1", *sends)
	}
}

// The parent's own copy keeps its own warning and tells nobody.
func TestSharedOwnCopyQueuesNoNotice(t *testing.T) {
	env, _, _, prompts, _ := childCopyEnv(t)
	repo := filepath.Join(env.home, "repos", "app")
	code, raw := env.create(sharedBody(repo, map[string]any{"initial_prompt": "x", "idempotency_key": "own"}))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	if p := <-prompts; !strings.Contains(p, "with your parent session, which is working in it right now") {
		t.Fatalf("own-copy warning changed: %q", p)
	}
	if keys := sharedCopyNoticeKeys(); len(keys) != 0 {
		t.Fatalf("notice queued for the parent's own copy: %v", keys)
	}
}
