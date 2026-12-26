package sessionx

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"errors"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// noticeSend is one captured shared-copy notice.
type noticeSend struct{ sibling, text string }

// childCopyEnv is sharedCopyEnv plus the parent's implementer child "impl" in a worktree of its
// own (canonical, existing). alive decides liveness and readiness by name; the notice loop is
// stepped by hand and its sends are captured, answering sent.
func childCopyEnv(t *testing.T) (env *spawnEnv, wt string, alive map[string]bool, prompts chan string, sends *[]noticeSend) {
	t.Helper()
	env, _, _, prompts = sharedCopyEnv(t)
	wt = filepath.Join(env.home, "repos", "app@impl")
	if err := os.MkdirAll(filepath.Join(wt, "console"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitInit(t, wt)
	wt, _ = filepath.EvalSymlinks(wt)
	env.fixture(session.Meta{Name: "impl", Kind: session.KindClaude, Dir: wt,
		Origin: session.OriginSession, OriginSession: "parent1"})
	alive = map[string]bool{"parent1": true, "stranger": true, "impl": true}
	sessionAliveFn = func(m session.Meta) bool { return alive[m.Name] }
	kick, send, ready := sharedCopyNoticeKick, sharedCopyNoticeSend, sharedCopyNoticeReady
	sharedCopyNoticeKick = func() {}
	sends = &[]noticeSend{}
	sharedCopyNoticeSend = func(sibling, _, text string) noticeOutcome {
		*sends = append(*sends, noticeSend{sibling, text})
		return noticeSent
	}
	sharedCopyNoticeReady = func(m session.Meta) bool { return alive[m.Name] }
	tmuxNames := liveTmuxNamesFn
	// Terminal liveness is read from the tmux listing: stage it from the same map.
	liveTmuxNamesFn = func() (map[string]bool, error) {
		out := map[string]bool{}
		for n, a := range alive {
			out[n] = a
		}
		return out, nil
	}
	t.Cleanup(func() {
		sharedCopyNoticeKick, sharedCopyNoticeSend, sharedCopyNoticeReady = kick, send, ready
		liveTmuxNamesFn = tmuxNames
		resetNoticeMemory()
	})
	return env, wt, alive, prompts, sends
}

// wantRefusalText fails unless the refusal body contains every fragment.
func wantRefusalText(t *testing.T, raw []byte, frags ...string) {
	t.Helper()
	for _, f := range frags {
		if !strings.Contains(string(raw), f) {
			t.Errorf("refusal %s: missing %q", raw, f)
		}
	}
}

// wantNotRefusalText fails when the refusal body contains any fragment.
func wantNotRefusalText(t *testing.T, raw []byte, frags ...string) {
	t.Helper()
	for _, f := range frags {
		if strings.Contains(string(raw), f) {
			t.Errorf("refusal %s: must not contain %q", raw, f)
		}
	}
}

func resetNoticeMemory() {
	sharedCopyNoticeMu.Lock()
	noticeTold, noticeReadyOnce, noticeBadReads = map[string]bool{}, map[string]bool{}, map[string]int{}
	noticeUnwritten = map[string]sharedCopyNoticeRec{}
	noticeQueuedHere, noticeReceiptMiss = map[string]bool{}, map[string]int{}
	sharedCopyNoticeMu.Unlock()
}

// steps runs the notice loop's pass n times (a sibling is told on its second ready look) and
// returns the last pass's count of records left.
func steps(n int) int {
	left := 0
	for i := 0; i < n; i++ {
		left = sharedCopyNoticeStep()
	}
	return left
}

func noticeKeys(t *testing.T) []string {
	t.Helper()
	keys, err := sharedCopyNoticeKeys()
	if err != nil {
		t.Fatal(err)
	}
	return keys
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

func childFixture(env *spawnEnv, name, dir string) {
	env.fixture(session.Meta{Name: name, Kind: session.KindClaude, Dir: dir,
		Origin: session.OriginSession, OriginSession: "parent1"})
}

// The reviewer starts in the implementer's worktree while the implementer is live: canonical Dir,
// the sibling warning naming it as working, and the implementer is told once, naming the parent.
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
	if keys := noticeKeys(t); len(keys) != 1 || keys[0] != m.Name {
		t.Fatalf("records = %v, want one for %s", keys, m.Name)
	}
	if left := steps(1); left != 1 || len(*sends) != 0 {
		t.Fatalf("first look: left=%d sends=%+v, want nothing sent before a second ready look", left, *sends)
	}
	if left := steps(1); left != 0 {
		t.Fatalf("records left = %d, want 0 after a live sibling was told", left)
	}
	if len(*sends) != 1 || (*sends)[0].sibling != "impl" ||
		!strings.Contains((*sends)[0].text, "parent1 started "+m.Name) || !strings.Contains((*sends)[0].text, wt) ||
		!strings.HasPrefix((*sends)[0].text, "[agent-fleet:shared-working-copy id=") {
		t.Fatalf("sends = %+v, want one notice to impl naming parent1 and %s", *sends, m.Name)
	}
	if steps(3); len(*sends) != 1 {
		t.Fatal("the sibling was told twice")
	}
}

// A stopped implementer: the reviewer still starts, the warning says the sibling may come back,
// and the notice waits — never starting the sibling — until it runs again, even with the parent
// archived meanwhile.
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
	if left := steps(3); left != 1 || len(*sends) != 0 {
		t.Fatalf("stopped sibling: left=%d sends=%+v, want the record kept and nothing sent", left, *sends)
	}
	pm, _ := session.ReadMeta("parent1")
	pm.Archived = true
	session.WriteMeta(pm)
	// Resumed into the same copy: nothing about it moved, and now it hears.
	if im, _ := session.ReadMeta("impl"); im.Dir != wt {
		t.Fatalf("impl Dir = %q, want %q", im.Dir, wt)
	}
	alive["impl"] = true
	alive[m.Name] = true
	if left := steps(2); left != 0 || len(*sends) != 1 || (*sends)[0].sibling != "impl" {
		t.Fatalf("after resume: left=%d sends=%+v, want impl told once with the parent archived", left, *sends)
	}
}

// A stop-after-turn armed on the sibling holds the notice: typing it would cancel the stop.
func TestSharedCopyNoticeKeepsAnArmedStop(t *testing.T) {
	env, wt, _, _, sends := childCopyEnv(t)
	childFixture(env, "rev", wt)
	im, _ := session.ReadMeta("impl")
	im.StopAfterTurnAt = time.Now().Format(time.RFC3339)
	session.WriteMeta(im)
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	if left := steps(3); left != 1 || len(*sends) != 0 {
		t.Fatalf("armed stop: left=%d sends=%+v, want the notice held", left, *sends)
	}
	// An arm past its age is no arm, for this reader as for every other.
	im.StopAfterTurnAt = time.Now().Add(-session.StopArmMaxAge - time.Hour).Format(time.RFC3339)
	session.WriteMeta(im)
	if left := steps(2); left != 0 || len(*sends) != 1 {
		t.Fatalf("after the arm expired: left=%d sends=%+v, want impl told", left, *sends)
	}
}

// A send that may clear keeps the sibling for the next look; the others are told meanwhile, and a
// sibling already told is not told again even when the record's write-back failed.
func TestSharedCopyNoticeRetryAndFailedWriteBack(t *testing.T) {
	env, wt, alive, _, sends := childCopyEnv(t)
	for _, n := range []string{"rev", "impl2"} {
		childFixture(env, n, wt)
		alive[n] = true
	}
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "impl2"})
	refuse := true
	sharedCopyNoticeSend = func(sibling, _, text string) noticeOutcome {
		*sends = append(*sends, noticeSend{sibling, text})
		if sibling == "impl2" && refuse {
			return noticeRetry
		}
		return noticeSent
	}
	dir := sharedCopyNotices.Dir()
	steps(1)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if left := steps(1); left != 1 {
		t.Fatalf("left = %d, want the record kept for impl2", left)
	}
	if rec, _ := sharedCopyNotices.Read("rev"); len(rec.Siblings) != 2 {
		t.Fatalf("record = %+v, want the write-back to have failed (both still listed)", rec)
	}
	_ = os.Chmod(dir, 0o700)
	refuse = false
	if left := steps(2); left != 0 {
		t.Fatalf("left = %d, want the record gone once impl2 was told", left)
	}
	told := map[string]int{}
	for _, s := range *sends {
		told[s.sibling]++
	}
	if told["impl"] != 1 || told["impl2"] != 2 {
		t.Fatalf("sends per sibling = %v, want impl once and impl2 refused then told", told)
	}
}

// Records nobody can use are dropped: the sharing child or a sibling archived or gone, or expired;
// an unreadable meta is not "gone".
func TestSharedCopyNoticeDrops(t *testing.T) {
	env, wt, alive, _, sends := childCopyEnv(t)
	childFixture(env, "rev", wt)
	alive["impl"] = false

	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "ghost"})
	rm, _ := session.ReadMeta("rev")
	rm.Archived = true
	session.WriteMeta(rm)
	if left := steps(1); left != 0 {
		t.Fatalf("archived sharer: left = %d, want the record dropped", left)
	}
	rm.Archived = false
	session.WriteMeta(rm)

	im, _ := session.ReadMeta("impl")
	im.Archived = true
	session.WriteMeta(im)
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "ghost"})
	if left := steps(1); left != 0 {
		t.Fatalf("archived and missing siblings: left = %d, want the record dropped", left)
	}
	im.Archived = false
	session.WriteMeta(im)

	// A sibling whose meta does not read is kept, not dropped.
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	good, _ := os.ReadFile(session.MetaPath("impl"))
	if err := os.WriteFile(session.MetaPath("impl"), []byte("{cut"), 0o600); err != nil {
		t.Fatal(err)
	}
	if left := steps(2); left != 1 {
		t.Fatalf("unreadable sibling meta: left = %d, want the record kept", left)
	}
	if err := os.WriteFile(session.MetaPath("impl"), good, 0o600); err != nil {
		t.Fatal(err)
	}

	now := sharedCopyNoticeNow
	t.Cleanup(func() { sharedCopyNoticeNow = now })
	sharedCopyNoticeNow = func() time.Time { return time.Now().Add(sharedCopyNoticeTTL + time.Hour) }
	if left := steps(1); left != 0 {
		t.Fatalf("expired: left = %d, want the record dropped", left)
	}
	if len(*sends) != 0 {
		t.Fatalf("sends = %+v, want none", *sends)
	}
}

// The store failing for a while loses nothing: a record the create could not write waits in
// memory, a record that cannot be read is kept for as long as that lasts, and a removal that
// fails after the last sibling was told does not tell it again.
func TestSharedCopyNoticeSurvivesStoreFaults(t *testing.T) {
	env, wt, _, _, sends := childCopyEnv(t)
	childFixture(env, "rev", wt)
	dir := sharedCopyNotices.Dir()
	if err := os.MkdirAll(filepath.Join(dir, ".staging"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	// Unwritable at create time, for several passes.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	if left := steps(3); left == 0 || len(*sends) != 0 {
		t.Fatalf("unwritable store: left=%d sends=%+v, want the record kept in memory", left, *sends)
	}
	_ = os.Chmod(dir, 0o700)
	if left := steps(1); left != 1 || len(noticeKeys(t)) != 1 {
		t.Fatalf("store back: left=%d records=%v, want the record written", left, noticeKeys(t))
	}

	// The removal after the last send fails (the pass above was the first ready look, the next
	// one sends): impl is told once, not again.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if left := steps(1); left != 1 || len(*sends) != 1 {
		t.Fatalf("failed removal: left=%d sends=%+v, want impl told and the record still there", left, *sends)
	}
	steps(3)
	if len(*sends) != 1 {
		t.Fatalf("sends = %+v, want impl told once despite the failed removal", *sends)
	}
	_ = os.Chmod(dir, 0o700)
	if left := steps(1); left != 0 || len(noticeKeys(t)) != 0 {
		t.Fatalf("store back: left=%d records=%v, want the record removed", left, noticeKeys(t))
	}

	// A record that does not read (an I/O error) is kept however long it lasts; one that does not
	// decode is dropped after its passes.
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	path := sharedCopyNotices.Path("rev")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	if left := steps(sharedCopyNoticeBadReads + 5); left != 1 {
		t.Fatalf("unreadable record: left = %d, want it kept", left)
	}
	_ = os.Chmod(path, 0o600)
	if err := os.WriteFile(path, []byte("{cut"), 0o600); err != nil {
		t.Fatal(err)
	}
	if left := steps(sharedCopyNoticeBadReads); left != 0 {
		t.Fatalf("undecodable record: left = %d, want it dropped after its passes", left)
	}
}

// A failed send is sorted by what can have happened.
func TestClassifyNoticeErr(t *testing.T) {
	tui := session.Meta{Name: "s", Kind: session.KindClaude}
	shell := session.Meta{Name: "s", Kind: session.KindShell}
	for _, tc := range []struct {
		name string
		err  error
		m    session.Meta
		st   session.MetaState
		want noticeOutcome
	}{
		{"armed to stop after its turn", errInjectStopArmed, tui, session.MetaOK, noticeRetry},
		{"stopped prompt in the box", errInjectPromptInBox, tui, session.MetaOK, noticeRetry},
		{"paste buffer never loaded", errors.Join(errPromptNotTyped, errors.New("load-buffer")), tui, session.MetaOK, noticeRetry},
		{"not running", errInjectNotRunning, tui, session.MetaOK, noticeRetry},
		{"question pending", errInjectQuestionPending, tui, session.MetaOK, noticeRetry},
		{"move running", &lifegate.MovedError{Session: "s", Target: "t"}, tui, session.MetaOK, noticeRetry},
		{"move done", &lifegate.MovedError{Session: "s", Target: "t", Done: true}, tui, session.MetaOK, noticeDrop},
		{"forbidden kind", errInjectTargetForbidden, shell, session.MetaOK, noticeDrop},
		{"forbidden on an unreadable meta", errInjectTargetForbidden, session.Meta{}, session.MetaUnreadable, noticeRetry},
		{"anything else", errors.New("runtime down"), tui, session.MetaOK, noticeRetry},
	} {
		if got := classifyNoticeErr(tc.err, tc.m, tc.st); got != tc.want {
			t.Errorf("%s: = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// haltableDriver is a fake Managed driver with a live handle only while running is set. Its Resume
// always works, so a send that starts the session shows up as a delivery.
type haltableDriver struct {
	*spawnFakeDriver
	running *bool
}

func (d haltableDriver) LiveHandle(m session.Meta) (agents.ThreadHandle, bool) {
	if !*d.running {
		return nil, false
	}
	h, err := d.Resume(m)
	return h, err == nil
}

// useHaltableDriver installs it for codex, with the runtime running until the test clears running.
func useHaltableDriver(t *testing.T) (deliveries chan spawnDelivery, running *bool) {
	t.Helper()
	deliveries, running = useFakeManagedDriver(t, session.KindCodex), new(bool)
	*running = true
	managedDrivers[session.KindCodex] = haltableDriver{&spawnFakeDriver{sends: deliveries}, running}
	prev := managedAlive
	managedAlive = func(session.Meta) bool { return *running }
	t.Cleanup(func() { managedAlive = prev })
	return deliveries, running
}

// Every Managed driver can answer for its live handle: a notice sent to a live runtime only would
// never reach a kind that cannot.
func TestEveryManagedDriverHasLiveHandles(t *testing.T) {
	for kind, d := range managedDrivers {
		if _, ok := d.(agents.LiveHandles); !ok {
			t.Errorf("%s: %T does not implement agents.LiveHandles", kind, d)
		}
	}
}

// A sibling halted between the look that found it ready and the send stays halted: the notice
// waits in its record and is told once the sibling runs again.
func TestSharedCopyNoticeDoesNotResumeAHaltedSibling(t *testing.T) {
	env, wt, _, _, _ := childCopyEnv(t)
	deliveries, running := useHaltableDriver(t)
	env.fixture(session.Meta{Name: "implm", Kind: session.KindCodex, Driver: session.DriverManaged, Dir: wt,
		Origin: session.OriginSession, OriginSession: "parent1"})
	childFixture(env, "rev", wt)
	sharedCopyNoticeSend = sendSharedCopyNotice
	sharedCopyNoticeReady = func(session.Meta) bool { return true } // what the look before the halt saw
	*running = false
	queueSharedCopyNotice("parent1", "rev", wt, []string{"implm"})
	if left := steps(2); left != 1 {
		t.Fatalf("left = %d, want the notice still waiting", left)
	}
	if len(deliveries) != 0 {
		t.Fatalf("the halted sibling was started and sent %q", (<-deliveries).prompt)
	}
	*running = true
	if left := steps(2); left != 0 || len(deliveries) != 1 {
		t.Fatalf("left = %d, deliveries = %d; want the notice told once the sibling runs", left, len(deliveries))
	}
}

// The stalled-tree notice has the same window: a Managed root halted after the last look is not
// started, and the notice is tried again later.
func TestStalledTreeNoticeDoesNotResumeAHaltedRoot(t *testing.T) {
	inject := stalledTreeInject // the real one: the fixture replaces it
	f := newStalledFixture(t)
	stalledTreeInject = inject
	deliveries, running := useHaltableDriver(t)
	f.tree()
	m, _ := session.ReadMeta("parent")
	m.Kind, m.Driver = session.KindCodex, session.DriverManaged
	session.WriteMeta(m)
	*running = false
	f.tickAt(0)
	f.tickAt(mins(stalledTreeDefaultMinutes))
	if len(deliveries) != 0 {
		t.Fatalf("the halted root was started and sent %q", (<-deliveries).prompt)
	}
	*running = true
	f.tickAt(mins(stalledTreeDefaultMinutes) + stalledTreeRetry)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want the retry to reach the running root", len(deliveries))
	}
}

// The real send: the notice goes through injectLiveSessionPrompt to a Managed sibling as an Agent
// notice — not a peer message, so nothing lands in a peer spool or the held queue.
func TestSharedCopyNoticeRealSendReachesTheRuntime(t *testing.T) {
	env, wt, alive, _, _ := childCopyEnv(t)
	deliveries, _ := useHaltableDriver(t)
	env.fixture(session.Meta{Name: "implm", Kind: session.KindCodex, Driver: session.DriverManaged, Dir: wt,
		Origin: session.OriginSession, OriginSession: "parent1"})
	childFixture(env, "rev", wt)
	alive["implm"] = true
	sharedCopyNoticeSend = sendSharedCopyNotice
	queueSharedCopyNotice("parent1", "rev", wt, []string{"implm"})
	if left := steps(2); left != 0 {
		t.Fatalf("left = %d, want the record gone after the real send", left)
	}
	select {
	case d := <-deliveries:
		if !strings.HasPrefix(d.prompt, "[agent-fleet:shared-working-copy id=rev] Your parent session parent1 started rev") {
			t.Fatalf("runtime got %q", d.prompt)
		}
		if d.origin.Kind != agents.OriginNotice {
			t.Fatalf("origin = %+v, want an Agent notice", d.origin)
		}
	default:
		t.Fatal("nothing reached the runtime")
	}
	if n, _ := agents.QueuedPeersTo("implm"); n != 0 {
		t.Fatalf("queued peer messages to the sibling = %d, want 0", n)
	}
}

// The real loop: started at boot over a record left by an earlier Agent, it tells the sibling and
// ends; a record queued while it runs is still delivered by it.
func TestSharedCopyNoticeLoopResumesAtBoot(t *testing.T) {
	env, wt, _, _, sends := childCopyEnv(t)
	childFixture(env, "rev", wt)
	childFixture(env, "rev2", wt)
	if err := sharedCopyNotices.Write("rev", sharedCopyNoticeRec{Parent: "parent1", Dir: wt,
		Siblings: []string{"impl"}, QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	poll := sharedCopyNoticePoll
	sharedCopyNoticePoll = 5 * time.Millisecond
	t.Cleanup(func() { sharedCopyNoticePoll = poll })
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	sharedCopyNoticeSend = func(sibling, _, text string) noticeOutcome {
		<-mu
		*sends = append(*sends, noticeSend{sibling, text})
		mu <- struct{}{}
		return noticeSent
	}
	sharedCopyNoticeKick = kickSharedCopyNotices
	ResumeSharedCopyNotices()
	queueSharedCopyNotice("parent1", "rev2", wt, []string{"impl"})
	done := make(chan struct{})
	go func() { sharedCopyNoticeLoops.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not end")
	}
	<-mu
	got := len(*sends)
	mu <- struct{}{}
	if got != 2 || len(noticeKeys(t)) != 0 {
		t.Fatalf("sends = %d, records = %v; want both reviewers' notices delivered and none left", got, noticeKeys(t))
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
	t.Run("archived child with a live stranger", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		im, _ := session.ReadMeta("impl")
		im.Archived = true
		session.WriteMeta(im)
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: wt, Origin: session.OriginUser})
		alive["other1"] = true
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "archived"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	t.Run("archived child alone", func(t *testing.T) {
		env, wt, _, prompts, _ := childCopyEnv(t)
		im, _ := session.ReadMeta("impl")
		im.Archived = true
		session.WriteMeta(im)
		// Nobody is in the copy: a plain launch, as without the flag; no share, no warning, no notice.
		code, raw := env.create(sharedBody(wt, map[string]any{"initial_prompt": "go", "idempotency_key": "archived-alone"}))
		if code != http.StatusCreated {
			t.Fatalf("= %d %s, want 201 into a free directory", code, raw)
		}
		if p := <-prompts; strings.Contains(p, "shared-working-copy") {
			t.Fatalf("archived child named as a sibling: %q", p)
		}
		if keys := noticeKeys(t); len(keys) != 0 {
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
		if sibs, _, _ := spawnChildWorkingCopy("parent1", wt); sibs != nil {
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
	t.Run("stranger live in a subfolder of the child's copy", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: filepath.Join(wt, "console"), Origin: session.OriginUser})
		alive["other1"] = true
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "nested"})); !busy(code, raw) || !strings.Contains(string(raw), "other1") {
			t.Fatalf("= %d %s, want 409 busy naming other1", code, raw)
		}
	})
	t.Run("the parent's alias-launched child live in the copy", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		link := filepath.Join(env.home, "repos", "impl-link")
		if err := os.Symlink(wt, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		alive["impl"] = false
		childFixture(env, "aliaskid", link)
		alive["aliaskid"] = true
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "aliaskid"})); !busy(code, raw) || !strings.Contains(string(raw), "aliaskid") {
			t.Fatalf("= %d %s, want 409 busy naming aliaskid", code, raw)
		}
	})
	t.Run("tmux listing fails", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		liveTmuxNamesFn = func() (map[string]bool, error) { return nil, errors.New("tmux timed out") }
		code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "tmuxfail"}))
		if !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
		// A child's stored Dir matched, so the copy is known to be a child's: the old wording stays.
		wantRefusalText(t, raw, "自分が起動した子の作業ディレクトリですが", "tmux のセッション一覧を読めず", "同じ呼び出しを繰り返さないでください")
	})
	t.Run("a stranger live only by the tmux listing", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: wt, Origin: session.OriginUser})
		// Keyed as the real listing keys it: the session name, the tmux prefix taken off.
		liveTmuxNamesFn = func() (map[string]bool, error) { return map[string]bool{"other1": true}, nil }
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "tmuxlive"})); !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
	})
	t.Run("session list fails", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		// Not listable, still readable by name: the parent's meta reads, the list does not.
		if err := os.Chmod(session.MetaDir(), 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(session.MetaDir(), 0o700) })
		code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "listfail"}))
		_ = os.Chmod(session.MetaDir(), 0o700)
		if !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
		// Whose copy this is was never established: no ownership claim, the reason, and no retry.
		wantRefusalText(t, raw, "セッションの一覧を読めない", "確かめられません", "同じ呼び出しを繰り返さないでください")
		wantNotRefusalText(t, raw, "自分が起動した子の作業ディレクトリですが")
	})
	t.Run("a child running in a subfolder is no basis", func(t *testing.T) {
		env, wt, alive, prompts, _ := childCopyEnv(t)
		im, _ := session.ReadMeta("impl")
		im.Dir = filepath.Join(wt, "console")
		session.WriteMeta(im)
		alive["impl"] = false
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: wt, Origin: session.OriginUser})
		alive["other1"] = true
		// No share is granted (no warning, no notice); what happens then is the no-flag answer.
		code, raw := env.create(sharedBody(filepath.Join(wt, "console"), map[string]any{"initial_prompt": "go", "idempotency_key": "subdir"}))
		if code == http.StatusCreated {
			if p := <-prompts; strings.Contains(p, "shared-working-copy") {
				t.Fatalf("a subfolder child granted a share: %q", p)
			}
		}
		if keys := noticeKeys(t); len(keys) != 0 {
			t.Fatalf("notice queued: %v (%d %s)", keys, code, raw)
		}
	})
	t.Run("git cannot say whether the copy is a checkout root", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		alive["impl"] = false
		root := workingCopyRootFn
		workingCopyRootFn = func(string) (bool, error) { return false, errors.New("git timed out") }
		t.Cleanup(func() { workingCopyRootFn = root })
		code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "gitfail"}))
		if !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy (unknown is not no)", code, raw)
		}
		// A child's stored Dir matched, so the copy is known to be a child's; only the root is unknown.
		wantRefusalText(t, raw, "自分が起動した子の作業ディレクトリですが", "Git ワークツリーのルートかどうかを確かめられない", "同じ呼び出しを繰り返さないでください")
	})
	t.Run("the child's own meta does not read", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		good, _ := os.ReadFile(session.MetaPath("impl"))
		if err := os.WriteFile(session.MetaPath("impl"), []byte("{cut"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.WriteFile(session.MetaPath("impl"), good, 0o600) })
		code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "ownmeta"}))
		if !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
		// The child's meta is the unreadable one, so whose copy this is is not established.
		wantRefusalText(t, raw, "読めないセッション情報がある", "同じ呼び出しを繰り返さないでください")
		wantNotRefusalText(t, raw, "自分が起動した子の作業ディレクトリですが")
	})
	t.Run("an archived stranger still running", func(t *testing.T) {
		env, wt, alive, _, _ := childCopyEnv(t)
		env.fixture(session.Meta{Name: "other1", Kind: session.KindClaude, Dir: wt, Origin: session.OriginUser, Archived: true})
		alive["other1"] = true
		if code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "archivedlive"})); !busy(code, raw) || !strings.Contains(string(raw), "other1") {
			t.Fatalf("= %d %s, want 409 busy naming other1", code, raw)
		}
	})
	t.Run("unreadable meta", func(t *testing.T) {
		env, wt, _, _, _ := childCopyEnv(t)
		if err := os.WriteFile(session.MetaPath("broken"), []byte("{cut"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(session.MetaPath("broken")) })
		code, raw := env.create(sharedBody(wt, map[string]any{"idempotency_key": "unreadable"}))
		if !busy(code, raw) {
			t.Fatalf("= %d %s, want 409 busy", code, raw)
		}
		// Whose copy this is was never established: the refusal must not say it is a child's.
		wantRefusalText(t, raw, "読めないセッション情報がある", "確かめられません", "同じ呼び出しを繰り返さないでください")
		wantNotRefusalText(t, raw, "自分が起動した子の作業ディレクトリですが")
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

// A stored Dir of "<link>/.." names the parent of the link's TARGET; a lexical clean would take it
// for the link's own parent. Such a child is no basis for sharing that lexical directory.
func TestSharedChildCopyStoredDirWithSymlinkThenDotDot(t *testing.T) {
	env, _, alive, _, _ := childCopyEnv(t)
	base := filepath.Join(env.home, "repos")
	real := filepath.Join(base, "deep", "inner")
	lexical := filepath.Join(base, "lex")
	for _, d := range []string{real, lexical} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitInit(t, lexical)
	lexical, _ = filepath.EvalSymlinks(lexical)
	link := filepath.Join(lexical, "hop")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Runs in <base>/deep (the target's parent); Clean would say <base>/lex.
	childFixture(env, "dotkid", link+"/..")
	alive["dotkid"] = true
	if sibs, _, _ := spawnChildWorkingCopy("parent1", lexical); sibs != nil {
		t.Fatalf("siblings = %+v, want none: the stored Dir does not prove the child runs in %s", sibs, lexical)
	}
}

// The basis is a git checkout's top level wherever it lives, not a folder's place under ~/repos:
// a worktree elsewhere qualifies, a folder inside a checkout does not, and a directory that does
// not resolve now is refused rather than resolved lexically.
func TestSharedChildCopyBasisIsACheckoutRoot(t *testing.T) {
	env, _, alive, prompts, _ := childCopyEnv(t)
	elsewhere := filepath.Join(env.home, "projects", "impl2")
	gitInit(t, elsewhere)
	elsewhere, _ = filepath.EvalSymlinks(elsewhere)
	childFixture(env, "impl2", elsewhere)
	alive["impl2"] = true
	code, raw := env.create(sharedBody(elsewhere, map[string]any{"initial_prompt": "look", "idempotency_key": "elsewhere"}))
	if code != http.StatusCreated {
		t.Fatalf("worktree outside ~/repos = %d %s, want 201", code, raw)
	}
	if p := <-prompts; !strings.Contains(p, "with impl2 (working in it right now)") {
		t.Fatalf("warning = %q", p)
	}

	upper := filepath.Join(env.home, "repos", "upper")
	gitInit(t, upper)
	upper, _ = filepath.EvalSymlinks(upper)
	inner := filepath.Join(upper, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	childFixture(env, "innerkid", inner)
	if sibs, _, _ := spawnChildWorkingCopy("parent1", inner); sibs != nil {
		t.Fatalf("a folder inside a checkout qualified: %+v", sibs)
	}

	ref, grant := spawnWorkingCopyCheck(filepath.Join(env.home, "repos", "gone")+"/..", "parent1", true)
	if ref == nil || ref.Code != "spawn_working_copy_busy" || grant != nil {
		t.Fatalf("unresolvable dir = %+v %+v, want 409 and no grant", ref, grant)
	}
}

// The flow #5453 is for: the implementer in a linked git worktree (a .git file), the reviewer
// started into it.
func TestSharedChildCopyLinkedWorktree(t *testing.T) {
	env, _, alive, prompts, _ := childCopyEnv(t)
	main := filepath.Join(env.home, "repos", "proj")
	gitInit(t, main)
	linked := filepath.Join(env.home, "repos", "proj@impl")
	cmd := exec.Command("git", "-C", main, "worktree", "add", "-b", "impl-branch", linked)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	if fi, err := os.Stat(filepath.Join(linked, ".git")); err != nil || fi.IsDir() {
		t.Fatalf("%s/.git is not a file: %v", linked, err)
	}
	linked, _ = filepath.EvalSymlinks(linked)
	childFixture(env, "wtimpl", linked)
	alive["wtimpl"] = true
	code, raw := env.create(sharedBody(linked, map[string]any{"initial_prompt": "review", "idempotency_key": "linked"}))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", code, raw)
	}
	m := createdMeta(t, raw)
	if m.Dir != linked {
		t.Fatalf("Dir = %q, want %q", m.Dir, linked)
	}
	if p := <-prompts; !strings.Contains(p, "with wtimpl (working in it right now)") {
		t.Fatalf("warning = %q", p)
	}
	if keys := noticeKeys(t); len(keys) != 1 || keys[0] != m.Name {
		t.Fatalf("records = %v, want one for %s", keys, m.Name)
	}
}

// A linked worktree whose admin directory git cannot use right now is "unknown", not "not a
// checkout": the share is refused, never turned into a plain launch past a stopped implementer.
func TestSharedChildCopyLinkedWorktreeWithUnusableAdminDir(t *testing.T) {
	env, _, alive, _, _ := childCopyEnv(t)
	main := filepath.Join(env.home, "repos", "proj")
	gitInit(t, main)
	linked := filepath.Join(env.home, "repos", "proj@impl")
	if out, err := exec.Command("git", "-C", main, "worktree", "add", "-b", "impl-branch", linked).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	linked, _ = filepath.EvalSymlinks(linked)
	childFixture(env, "wtimpl", linked)
	alive["wtimpl"] = false
	admin := filepath.Join(main, ".git", "worktrees", "proj@impl")
	if err := os.Chmod(admin, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(admin, 0o755) })
	// Asked of git itself, not of the function under test, so the skip cannot hide a regression.
	if out, err := exec.Command("git", "-C", linked, "rev-parse", "--show-toplevel").CombinedOutput(); err == nil {
		t.Skipf("git still answers with the admin directory unreadable (running as root?): %s", out)
	}
	if root, err := workingCopyRootFn(linked); err == nil {
		t.Fatalf("unusable admin dir: root=%v, err=nil; want an error (unknown), not a definite answer", root)
	}
	code, raw := env.create(sharedBody(linked, map[string]any{"idempotency_key": "admin"}))
	if code != http.StatusConflict || !strings.Contains(string(raw), "spawn_working_copy_busy") {
		t.Fatalf("= %d %s, want 409 busy", code, raw)
	}
	_ = os.Chmod(admin, 0o755)
	if root, err := workingCopyRootFn(linked); err != nil || !root {
		t.Fatalf("restored admin dir: root=%v err=%v, want a checkout root", root, err)
	}
	// A plain folder with no repository anywhere above it is a definite "no".
	plain := t.TempDir()
	plain, _ = filepath.EvalSymlinks(plain)
	if root, err := workingCopyRootFn(plain); err != nil || root {
		t.Fatalf("plain folder: root=%v err=%v, want false, nil", root, err)
	}
}

// A child in a space (no git): named through the space argument, the space's root is the basis.
func TestSharedChildCopySpace(t *testing.T) {
	env, _, alive, prompts, _ := childCopyEnv(t)
	sp, err := spacex.Create("impl-space")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.EvalSymlinks(sp.Dir)
	childFixture(env, "spimpl", dir)
	alive["spimpl"] = false
	b := spawnBody(map[string]any{"space": map[string]any{"folder": sp.Folder}, "allow_shared_working_copy": true,
		"initial_prompt": "review", "idempotency_key": "space"})
	code, raw := env.create(b)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", code, raw)
	}
	m := createdMeta(t, raw)
	if m.Dir != dir {
		t.Fatalf("Dir = %q, want %q", m.Dir, dir)
	}
	if p := <-prompts; !strings.Contains(p, "with spimpl (stopped now;") {
		t.Fatalf("warning = %q", p)
	}
	if keys := noticeKeys(t); len(keys) != 1 || keys[0] != m.Name {
		t.Fatalf("records = %v, want one for %s", keys, m.Name)
	}
}

// "Two in a row" means two looks with nothing skipped between them: a pass that could not read
// the record breaks the run.
func TestSharedCopyNoticeReadyLooksDoNotStraddleAFailedPass(t *testing.T) {
	env, wt, _, _, sends := childCopyEnv(t)
	childFixture(env, "rev", wt)
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	steps(1) // ready
	path := sharedCopyNotices.Path("rev")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	steps(1) // the record does not read
	_ = os.Chmod(path, 0o600)
	if steps(1); len(*sends) != 0 {
		t.Fatalf("sent on a ready look that straddled a failed pass: %+v", *sends)
	}
	if steps(1); len(*sends) != 1 {
		t.Fatalf("sends = %+v, want impl told after two ready looks in a row", *sends)
	}
}

// A record that never got written is still dropped when it expires or its child goes, and the
// loop can end.
func TestSharedCopyNoticeUnwrittenRecordExpires(t *testing.T) {
	env, wt, _, _, _ := childCopyEnv(t)
	childFixture(env, "rev", wt)
	dir := sharedCopyNotices.Dir()
	if err := os.MkdirAll(filepath.Join(dir, ".staging"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	if left := steps(1); left == 0 {
		t.Fatal("the unwritten record was not kept")
	}
	now := sharedCopyNoticeNow
	t.Cleanup(func() { sharedCopyNoticeNow = now })
	sharedCopyNoticeNow = func() time.Time { return time.Now().Add(sharedCopyNoticeTTL + time.Hour) }
	if left := steps(1); left != 0 {
		t.Fatalf("expired unwritten record: left = %d, want 0", left)
	}
	sharedCopyNoticeNow = now
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl"})
	rm, _ := session.ReadMeta("rev")
	rm.Archived = true
	_ = os.Chmod(dir, 0o700)
	session.WriteMeta(rm)
	_ = os.Chmod(dir, 0o500)
	if left := steps(1); left != 0 {
		t.Fatalf("unwritten record of an archived child: left = %d, want 0", left)
	}
}

// With the store unwritable and every sibling the record would tell archived or gone, the record
// is dropped instead of retried until its TTL; a sibling still to be told keeps it, with only that
// sibling left in it.
func TestSharedCopyNoticeUnwrittenRecordPrunesSiblings(t *testing.T) {
	env, wt, alive, _, sends := childCopyEnv(t)
	childFixture(env, "rev", wt)
	dir := sharedCopyNotices.Dir()
	if err := os.MkdirAll(filepath.Join(dir, ".staging"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	im, _ := session.ReadMeta("impl")
	im.Archived = true
	session.WriteMeta(im)

	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "ghost"})
	if left := steps(1); left != 0 {
		t.Fatalf("every sibling archived or gone: left = %d, want the unwritten record dropped", left)
	}
	if n := len(noticeUnwritten); n != 0 {
		t.Fatalf("noticeUnwritten = %d records, want 0", n)
	}

	// One sibling is still there, stopped but not archived: the record stays, naming only that
	// sibling, and the notice is delivered once the store is writable and the sibling resumes.
	im.Archived = false
	session.WriteMeta(im)
	alive["impl"] = false
	queueSharedCopyNotice("parent1", "rev", wt, []string{"impl", "ghost"})
	if left := steps(1); left != 1 {
		t.Fatalf("a stopped sibling remains: left = %d, want the record kept", left)
	}
	if got := noticeUnwritten["rev"].Siblings; len(got) != 1 || got[0] != "impl" {
		t.Fatalf("siblings kept = %v, want [impl]", got)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	alive["impl"] = true
	if steps(3); len(*sends) != 1 || (*sends)[0].sibling != "impl" {
		t.Fatalf("sends = %+v, want impl told once after the write succeeded and it resumed", *sends)
	}
}

// Two of the parent's children already in the copy, both live (the implementer and an earlier
// reviewer), are both named and both told; neither counts as a stranger.
func TestSharedChildCopyNamesEverySibling(t *testing.T) {
	env, wt, alive, prompts, sends := childCopyEnv(t)
	childFixture(env, "rev1", wt)
	alive["rev1"] = true
	code, raw := env.create(sharedBody(wt, map[string]any{"initial_prompt": "second look", "idempotency_key": "two"}))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	p := <-prompts
	if !strings.Contains(p, "with impl (working in it right now), rev1 (working in it right now), other sessions your parent session started") {
		t.Fatalf("warning = %q, want both live siblings named in order", p)
	}
	steps(2)
	if len(*sends) != 2 || (*sends)[0].sibling != "impl" || (*sends)[1].sibling != "rev1" {
		t.Fatalf("sends = %+v, want impl and rev1", *sends)
	}
}

// A stopped sibling is named as one that may come back.
func TestSharedWorkingCopyWarningMixedSiblings(t *testing.T) {
	got := SharedWorkingCopyWarning("p", []sharedSibling{{Name: "a", Live: true}, {Name: "b"}}, "x")
	if !strings.Contains(got, "with a (working in it right now), b (stopped now; it may be resumed into this same copy at any time), other sessions") {
		t.Fatalf("warning = %q", got)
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
	if keys := noticeKeys(t); len(keys) != 0 {
		t.Fatalf("notice queued for the parent's own copy: %v", keys)
	}
}
