package sessionx

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// Session-spawned sessions (ADR 0073): the refusals that apply to a create whose origin is
// another SESSION rather than a person, an operator conversation or a schedule.
//
// They live here — in the Agent, next to the create — rather than in the MCP tool that calls
// it, for the same reason the peer envelope and its rate limit live in the Agent: the tool is a
// thin layer, and an invariant enforced only there is an invariant anyone can walk around by
// replacing that layer. The checks are all conditioned on origin=session, so no other creation
// route (Console, operator, schedule, fork, recreate) can reach them.

// spawnInflight counts session-spawned creates that have reserved a slot but have not yet
// written their meta. Without it two creates that differ in content (so the idempotency ledger
// does not serialize them — it keys on one intent) can both count the same "two existing" and
// land a fourth child.
var spawnInflight = struct {
	mu sync.Mutex
	n  map[string]int
	// starts counts the creates in flight by the root whose count they were added to (startsRoot).
	starts map[string]int
}{n: map[string]int{}, starts: map[string]int{}}

// countChildren returns how many sessions this parent CREATED and still hold a slot.
//
// Both halves of the predicate are meant. origin_session alone would also count a fork of a
// child (which keeps the lineage but is origin=handoff), and a fork is a person's action in the
// Console — charging it to the parent's budget would let the user's own fork be the reason the
// parent may not spawn. Nothing escapes through that gap: a fork of a child cannot spawn either
// (the depth rule reads the lineage, deliberately the wider predicate).
//
// ARCHIVED children are NOT counted (ADR 0073 decision 6, amended 2026-09-09). They were, on
// the reasoning that archiving is reversible and freeing its slot would allow "fold up, spawn a
// replacement, restore". What that missed is that nothing ever takes the slot back: the shelf is
// where automation stops (ADR 0097), so an archived child would hold a slot FOREVER and a parent
// that tidied three of them could never spawn again — the user who cleans up is punished
// hardest. Archiving is a Console-only action a session cannot perform (decision 13), which is
// the same basis on which forks and recreates are kept out of this count: a person's action must
// not spend a session's budget.
//
// This is also what keeps the budget self-healing without anyone deleting anything: a child left
// stopped is auto-archived once session.StoppedTTL expires, and stops counting there.
func countChildren(parent string) int {
	n := 0
	for _, m := range session.ListMetas() {
		if m.Archived {
			continue
		}
		if m.OriginSession == parent && session.OriginOf(m) == session.OriginSession {
			n++
		}
	}
	return n
}

// reserveSpawnSlot claims one of parent's child slots, or reports why it cannot.
//
// ⚠️ Release it the moment the child's META EXISTS, not when the create finishes. From the
// write onwards countChildren sees the child, so holding the reservation as well counts it
// twice: a parent with one child and one launch in flight reads as three, and the next
// legitimate create is refused against a fleet that does not exist yet. The launch is the slow
// part (tmux, a worktree), so that window is not small.
//
// The start is counted on the parent's meta here, before anything is launched, so that neither a
// failed write nor an Agent that dies after the child exists leaves it uncounted.
func reserveSpawnSlot(parent string) (*spawnSlot, error) {
	spawnInflight.mu.Lock()
	defer spawnInflight.mu.Unlock()
	// Read the limit here, not once at startup: it is a user setting now (Settings > Agents >
	// Session), and a refusal quoting yesterday's number is the invisible limit ADR 0073
	// decision 6 refuses to have.
	// Read under the same lock retire's wait takes, so a create either sees the mark and is
	// refused, or is counted before retire looks for creates in flight.
	// Judged again under the lock: the parent's record can have gone, or the parent been archived,
	// since the create was let in.
	cur, state := session.ReadMetaState(parent)
	if state == session.MetaUnreadable {
		return nil, fmt.Errorf("セッション %s の記録を読めないため、子セッションを作れません", parent)
	}
	// Only an archive a parent decided: one by the member is answered further on, by its own checks.
	if state == session.MetaOK && cur.Archived && cur.ArchivedBy != "" {
		return nil, errors.New("このセッションはアーカイブされているため、子セッションを作れません")
	}
	if state == session.MetaOK {
		if ref := spawnDepthRefusal(parent); ref != nil {
			return nil, errors.New(ref.Message)
		}
	}
	if m, ok := session.ReadMeta(parent); ok && isRetired(m) {
		return nil, errors.New("このセッションは retire 済みのため、子セッションを作れません（Console で再開すると解除されます）")
	}
	key := parent
	if m, ok := session.ReadMeta(parent); ok {
		key = startsKey(m)
		have, err := startsOf(key)
		if err != nil {
			return nil, fmt.Errorf("子セッションの起動回数を読めませんでした: %w", err)
		}
		if err := spawnStartsRefusal(have, key, parent); err != nil {
			return nil, err
		}
	}
	limit := session.SpawnChildLimit()
	if have := countChildren(parent) + spawnInflight.n[parent]; have >= limit {
		return nil, fmt.Errorf("このセッションは既に子セッションを %d 本持っています（上限 %d）。"+
			"list_child_sessions で状態を確かめ、終わった子は archive_child_session でアーカイブしてください。"+
			"それ以外の不要な子は利用者に Console での削除・アーカイブを頼んでください"+
			"（%s）",
			have, limit, stoppedChildSlotNote())
	}
	slot := &spawnSlot{parent: parent, starts: key}
	counted, err := addStarts(key, 1)
	if err != nil {
		return nil, fmt.Errorf("子セッションの起動回数を記録できませんでした: %w", err)
	}
	slot.counted = counted
	if counted {
		spawnInflight.starts[key]++
	}
	spawnInflight.n[parent]++
	return slot, nil
}

// stoppedChildSlotNote says when a stopped child drops out of the child count on its own, for the refusal
// above. The period is spelled out because ADR 0073 refuses to have invisible limits, and read
// from session.StoppedTTL rather than written as "7 days" because the user's setting and
// AF_SESSION_STOPPED_TTL both move it. With auto-archive off there is no such moment, and
// saying so is what stops the caller from waiting for a place under the cap that will not come back.
func stoppedChildSlotNote() string {
	d, ok := session.StoppedTTL()
	if !ok {
		return "利用者の設定で自動アーカイブが止まっているため、停止したままの子も上限の数に数えられ続けます。" +
			"この設定は Console の 設定 > セッション にあります"
	}
	return "停止したままの子は停止から " + stoppedTTLPhrase(d) + "で自動的にアーカイブされ、上限の数から外れます。" +
		"この期間は利用者が Console の 設定 > セッション で変えられます"
}

// stoppedTTLPhrase renders an archive period: whole days as "N 日", anything else (only the env
// var and the tests produce that) as a Go duration, so 36h is not quoted as "1 日".
func stoppedTTLPhrase(d time.Duration) string {
	const day = 24 * time.Hour
	if d >= day && d%day == 0 {
		return fmt.Sprintf("%d 日", d/day)
	}
	return d.String() + " "
}

// spawnSlot is one create's claim on a child slot. Zero parent = this create is not a spawn, and
// every method is a plain meta write with no bookkeeping, so the create path reads the same
// either way.
type spawnSlot struct {
	parent string
	// starts is the key of the count this create's start is on (startsKey).
	starts string
	done   bool
	// counted says that this create's start was added to that count.
	counted bool
}

// publish writes the child's meta and hands the slot back **in one critical section**.
//
// The two have to be atomic together. reserveSpawnSlot counts metas and in-flight creates under
// this same lock, so a concurrent create must never see an in-between state: meta written but
// slot still held counts one child twice (a parent under the limit is refused), and slot freed
// but meta not yet written counts it zero (the limit is exceeded). Writing then releasing as two
// steps only narrows that window — it does not close it.
func (s *spawnSlot) publish(m session.Meta) error {
	if s.parent == "" {
		return session.WriteMetaChecked(m)
	}
	spawnInflight.mu.Lock()
	defer spawnInflight.mu.Unlock()
	if err := session.WriteMetaChecked(m); err != nil {
		return err
	}
	s.releaseLocked()
	return nil
}

// release is the failure net: every path that ends without a meta. Idempotent, because the
// create defers it AND publish has usually already done it — releasing twice would free a slot
// the child now occupies, and the limit would drift upwards one create at a time.
func (s *spawnSlot) release() {
	if s.parent == "" {
		return
	}
	spawnInflight.mu.Lock()
	defer spawnInflight.mu.Unlock()
	if !s.done && s.counted { // no child came of it: give the start back
		if _, err := addStarts(s.starts, -1); err != nil {
			log.Printf("give back a start of %s: %v", s.starts, err)
		}
	}
	s.releaseLocked()
}

func (s *spawnSlot) releaseLocked() {
	if s.done {
		return
	}
	s.done = true
	if s.counted {
		if spawnInflight.starts[s.starts]--; spawnInflight.starts[s.starts] <= 0 {
			delete(spawnInflight.starts, s.starts)
		}
	}
	if spawnInflight.n[s.parent] <= 1 {
		delete(spawnInflight.n, s.parent)
		return
	}
	spawnInflight.n[s.parent]--
}

// handOverSpawnLineage moves a spawned child's lineage from the archived predecessor of a
// recreate onto the successor that replaced it.
//
// Recreate keeps the old meta (archived, restorable) and mints a new one, and both inherit the
// parent — so without this ONE child costs the parent TWO slots, and a user recreating their
// own child is the reason the parent may not spawn again. That is the same objection that keeps
// forks out of the count (countChildren): a person's action must not spend a session's budget.
//
// Called only after the successor has actually launched. The failure paths un-archive the old
// session, and clearing the lineage before knowing which of the two survives would leave a
// restored child that its parent can no longer steer — and that could spawn, because the
// recursion limit reads this same field.
//
// Origin stays `session`: the accounting axis (unattended or human-opened) is unchanged, and it
// is what usage rows bake in. What is dropped is the answer to "whose child was it" for the
// superseded identity.
//
// ⚠️ That identity is archived, not gone — the user can restore it, and it comes back with
// origin=session and NO lineage, which means it may spawn (the recursion limit reads this same
// field). Reaching that takes two deliberate Console actions, recreate and restore, neither of
// which is an MCP tool, so ADR 0073 decision 5 ("one generation between human launches") still
// holds. It is recorded in decision 6 rather than defended against here: defending would mean
// keeping the slot charged to a session the user replaced on purpose.
func handOverSpawnLineage(name string) {
	// Re-read under the lock rather than writing back the copy the caller has held since before
	// the launch: the recreate archived it seconds ago and anything that touched it in between
	// would be undone by writing a stale snapshot.
	UpdateSessionMeta(name, func(old *session.Meta) bool {
		// Only a lineage that COSTS a slot is handed over. A session a person launched from a
		// handoff proposal also carries origin_session (origin=user), and it holds no slot — for
		// that one this would be pure loss: the superseded identity would forget who proposed it
		// and nothing would be freed.
		if !session.InUnattendedChain(*old) {
			return false
		}
		if old.RepositorySessionOf != "" {
			old.NoticeProject = old.RepositorySessionOf
		}
		old.OriginSession, old.RepositorySessionOf = "", ""
		return true
	})
}

// forkLineage is the OriginSession a fork of src inherits (ADR 0073 decision 1).
//
// Forking a CHILD keeps the lineage on purpose: the fork is stamped origin=handoff, so without
// it the successor would leave the unattended chain and be able to spawn — the exact gap the
// depth rule's wider predicate exists to close.
//
// It stops at the second producer. A session a person launched from a handoff proposal is
// origin=user WITH a lineage, and inheriting unconditionally turns its fork into
// origin=handoff + lineage — which reads as unattended and silently takes away a capability
// the fork's own source has. src's origin is what separates the two cases, so ask the same
// question the depth rule asks.
func forkLineage(src session.Meta) string {
	if !session.InUnattendedChain(src) {
		return ""
	}
	return src.OriginSession
}

// SpawnRefusal is a create that origin=session may not perform. Code is the wire error code,
// Status the HTTP status; both are surfaced to the calling model verbatim, so the message says
// what to do instead rather than only what went wrong.
type SpawnRefusal struct {
	Status  int
	Code    string
	Message string
}

// spawnDepthRefusal implements the recursion limit: a session that was itself started by a
// session may not start one.
//
// The predicate is session.InUnattendedChain — deliberately wider than the steering gate's
// origin==session (ADR 0073 decisions 4 and 5), because forking a child stamps origin=handoff
// while keeping the lineage and a rule reading origin alone would let the fork spawn. It is
// NOT "OriginSession is set": origin_session also records which session's handoff PROPOSAL a
// person launched from, and refusing there would take capability away from a session a human
// opened. Go through the named predicate — the bare field test reads as right and is not.
//
// One lookup, no walking: the answer is on the caller's own meta, so it cannot break when a
// session in the middle of the chain has been deleted. What it does not bound is a chain that
// passes through a human — a child may propose a handoff, and a session the user then launches
// from the Console is origin=user and may spawn again. That is the intended re-entry, and the
// lineage it now carries does not close it: what a person opened is a person's launch, whoever
// suggested the work.
func spawnDepthRefusal(parent string) *SpawnRefusal {
	m, ok := session.ReadMeta(parent)
	if !ok {
		// The caller named itself and no meta answers to it. Refuse rather than treat an
		// unknown caller as a root: this is the one branch where guessing grants capability.
		return &SpawnRefusal{Status: 409, Code: "spawn_unknown_parent",
			Message: fmt.Sprintf("起動元のセッション %q が見つかりません", parent)}
	}
	if session.InUnattendedChain(m) && repositorySessionOf(m) == "" {
		return &SpawnRefusal{Status: 409, Code: "spawn_depth",
			Message: fmt.Sprintf("このセッション自身が %s に起こされた子なので、さらに子は起こせません"+
				"（起こせるのは、プロジェクトのまとめ役が起こしたリポジトリ担当だけで、その下の作業役は起こせません）。"+
				"作業を分けたいときは、起こした親に頼むか、propose_session_handoff で利用者に引き継ぎを提案してください", m.OriginSession)}
	}
	return nil
}

// sessionAliveFn is SessionAlive behind a seam: liveness means "a tmux session or a managed
// runtime handle exists", neither of which a unit test can stage.
var sessionAliveFn = SessionAlive

// workingCopyKey is the identity a working copy is compared BY. Two spellings that reach the
// same directory have to produce the same key or the check below is decorative: one checkout
// can be named `/home/dev/repos/app`, a symlink to it, or a path with `..` in it.
//
// EvalSymlinks is the part that matters and the part that can fail (a path that does not exist,
// a broken link). On failure the cleaned absolute path is still a better key than the raw
// string, so it degrades rather than giving up — giving up would mean "no session is here".
func workingCopyKey(dir string) string {
	abs, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return filepath.Clean(dir)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

// copyRoots is every working copy a session with dir may run in: where the kernel takes the path,
// and where its lexical clean leads. The two differ for `link/..`, and which one a process enters
// depends on its subdir (Meta.CWD Joins, which cleans, and falls back to the raw Dir once that
// folder is gone) and on its CLI (Grok cleans the path itself), so a guard counts both.
func copyRoots(dir string) []string {
	return []string{launchRootKey(dir, ""), workingCopyKey(dir)}
}

// runningRoots is copyRoots of a running session, and the root its launch recorded, which a link
// re-pointed since does not move. The recorded one is added, never trusted alone: the write that
// records it is best effort, and a stale one would hide the copy the session is in.
func runningRoots(m session.Meta) []string {
	roots := copyRoots(m.Dir)
	if m.LaunchRoot != "" {
		roots = append(roots, m.LaunchRoot)
	}
	return roots
}

// sharedRoot is the first of a that is also in b, "" when there is none.
func sharedRoot(a, b []string) string {
	for _, r := range a {
		if slices.Contains(b, r) {
			return r
		}
	}
	return ""
}

// spawnWorkingCopyRefusal keeps two agents out of one working copy.
//
// A running session is counted in the folder its launch recorded as well as wherever its Dir may
// lead (runningRoots), and the spawn wherever its dir may lead (copyRoots): refusing for one too
// many costs a worktree, missing one puts two agents in a checkout.
//
// ⚠️ Call it with the RESOLVED dir — the one the session will actually run in — never the raw
// request. The create turns an empty dir into home and joins a relative one onto home, so
// checking the request as sent lets `dir: ""` walk past a session already running in home.
//
// The comparison is the working copy — dir — and subdir takes no part in it: one session at the
// root and another under console/ still share a checkout, an index and a branch, which is the
// accident this refuses. Stopped sessions do not count; what is guarded here is two processes
// running at once, not a quota (that is SpawnChildLimit, which counts the other way round).
//
// allowShared is the caller's explicit opt-in (allow_shared_working_copy, ADR 0073 decision 7,
// amendments 2026-10-07 and 2026-11-29) and is honoured for two kinds of directory: the PARENT's
// own canonical working copy, and the canonical working copy of one of the parent's own spawned
// children (spawnChildWorkingCopy). Any other directory stays refused even with the flag — a
// session another session owns has not agreed to a second writer. An unreadable parent meta also
// refuses: when in doubt the answer is "busy".
func spawnWorkingCopyRefusal(dir, parent string, allowShared bool) *SpawnRefusal {
	ref, _ := spawnWorkingCopyCheck(dir, parent, allowShared)
	return ref
}

// sharedSibling is one of the parent's children already in the working copy a share was granted
// for, and whether it was live when the guard decided.
type sharedSibling struct {
	Name string
	Live bool
}

// sharedCopyGrant is what the guard waived itself for: the canonical directory, and the parent's
// children found in it. No siblings means the parent's own copy.
type sharedCopyGrant struct {
	Dir      string
	Siblings []sharedSibling
}

// spawnWorkingCopyCheck is spawnWorkingCopyRefusal plus the answer it acted on: grant is the
// canonical directory the guard was waived for and who is in it, nil when it was not waived.
// The caller launches in exactly that directory and builds the warning and the siblings' notice
// from THAT answer — neither liveness nor an alias may be resolved a second time, or a session
// that stops, or a symlink that is retargeted, between the check and the launch moves the child
// somewhere never checked.
func spawnWorkingCopyCheck(dir, parent string, allowShared bool) (ref *SpawnRefusal, grant *sharedCopyGrant) {
	if allowShared {
		phys, err := physicalDir(dir)
		if err != nil {
			// A share is only ever granted on the directory as it resolves on disk: falling back
			// to a lexical clean here could name another child's copy.
			return &SpawnRefusal{Status: 409, Code: "spawn_working_copy_busy",
				Message: fmt.Sprintf("%s を解決できず、共有できるかを確かめられません。worktree=true（デフォルト）で起動してください", dir)}, nil
		}
		if clean := workingCopyKey(dir); clean != phys {
			// `link/..`: which of the two the launch means depends on its subdir and its CLI
			// (copyRoots), and a grant would start the child in one the caller may not have meant.
			return &SpawnRefusal{Status: 409, Code: "spawn_working_copy_busy",
				Message: fmt.Sprintf("%s は %s とも %s とも読めるため、共有できません。"+
					"共有したい方のパスを dir にそのまま指定するか、worktree=true（デフォルト）で起動してください", dir, phys, clean)}, nil
		}
		if spawnOwnWorkingCopy(parent, phys) {
			return nil, &sharedCopyGrant{Dir: phys}
		}
		sibs, blocker, unconfirmed := spawnChildWorkingCopy(parent, phys)
		if unconfirmed {
			// Nothing is known about who owns phys: the wording must not say it is a child's copy.
			return &SpawnRefusal{Status: 409, Code: "spawn_working_copy_busy",
				Message: fmt.Sprintf("%s は、%sため、共有できるかを確かめられません。"+
					"worktree=true（デフォルト）で起動してください。同じ呼び出しを繰り返さないでください", phys, blocker)}, nil
		}
		if blocker != "" {
			return &SpawnRefusal{Status: 409, Code: "spawn_working_copy_busy",
				Message: fmt.Sprintf("%s は自分が起動した子の作業ディレクトリですが、%s ため共有できません。"+
					"worktree=true（デフォルト）で起動してください。同じ呼び出しを繰り返さないでください", phys, blocker)}, nil
		}
		if len(sibs) > 0 {
			return nil, &sharedCopyGrant{Dir: phys, Siblings: sibs}
		}
	}
	targets := copyRoots(dir)
	// Ahead of the metas: a create that is no longer in flight has published its own.
	if who, seat := seatLaunchHolding(targets); seat != "" {
		return seatRefusal(seat, who), nil
	}
	for _, m := range session.ListMetas() {
		if m.Archived || m.Dir == "" {
			continue
		}
		if seat := ownedSeat(m); seat != "" && underAny(targets, seat) && sessionAliveFn(m) {
			return seatRefusal(seat, m.Name), nil
		}
		at := sharedRoot(targets, runningRoots(m))
		if at == "" || !sessionAliveFn(m) {
			continue
		}
		return &SpawnRefusal{Status: 409, Code: "spawn_working_copy_busy",
			Message: fmt.Sprintf("%s では既にセッション %s が動いています。"+
				"worktree=true（デフォルト）で起動するか、別の作業ディレクトリを指定してください。"+
				"自分自身の作業ディレクトリ、または自分が起動した子の作業ディレクトリを意図して共有するなら worktree=false と "+
				"allow_shared_working_copy=true を併せて指定します（自分の作業ディレクトリは自分が symlink を含まない正規のパスで"+
				"起動している場合、子の作業ディレクトリはその子が正規のパスで起動し、アーカイブされておらず、"+
				"自分とその子たち以外のセッションが動いていない場合に限ります。それ以外のセッションの作業ディレクトリは共有できません）。"+
				"フラグを付けても同じ拒否になるなら、このコピーは共有できないので、同じ呼び出しを繰り返さないでください",
				at, m.Name)}, nil
	}
	return nil, nil
}

// spawnCopyLaunchRefusal is the second half of spawnWorkingCopyCheck: what the launch asks at the
// moment it reserves its folder (reserveLaunchIf). The check reads sessions that are published and
// running, so it misses one that is still starting, or that started while this create went on.
// This refuses when a launch the check would have refused for holds a reservation, or has released
// one since watch was opened, which is before the check read anything. Of two spawns that both
// passed the check, the first to reserve wins and the second is refused here.
//
// A person's start is never refused for a spawn in flight: it may enter a copy a session already
// runs in, so one that comes after the reservation is the same case as one that comes after the
// child is up.
//
// A launch that fails is refused for as well, since nothing here can tell; the refusal says the
// call may be made again. nil means there is nothing to ask: in the parent's own copy the check
// does not look at who else runs there either.
func spawnCopyLaunchRefusal(watch *gitx.LaunchWatch, dir, parent string, grant *sharedCopyGrant) func() *SpawnRefusal {
	var occupies func(gitx.Launch) bool
	switch {
	case grant == nil:
		targets := copyRoots(dir)
		occupies = func(l gitx.Launch) bool {
			seat := l.Seat()
			return sharedRoot(targets, l.Roots()) != "" || (seat != "" && underAny(targets, seat))
		}
	case len(grant.Siblings) == 0:
		return nil
	default:
		// The parent and the siblings the child is told about may start or resume meanwhile. A
		// launch without a name (a recreate, whose successor has none yet) is nobody the child was
		// told about.
		known := map[string]bool{parent: true}
		for _, s := range grant.Siblings {
			known[s.Name] = true
		}
		in := gitx.MayLaunchIn(grant.Dir)
		dir = grant.Dir
		occupies = func(l gitx.Launch) bool { return !known[l.Name] && in(l) }
	}
	return launchRefusal(watch, occupies, fmt.Sprintf("%s では別のセッションが起動中か、たった今起動したところなので、起動しませんでした。"+
		"worktree=true（デフォルト）で起動するか、少し待ってから同じ呼び出しを 1 回だけやり直してください", dir))
}

// spawnNewWorktreeRefusal is spawnCopyLaunchRefusal for the worktree a spawn has just made. No
// session can have been in it before watch was opened, so launches are all there is to look at:
// another session may enter it by its path from the moment it exists. The worktree stays, because
// that session is in it.
func spawnNewWorktreeRefusal(watch *gitx.LaunchWatch, dir string) func() *SpawnRefusal {
	targets := copyRoots(dir)
	return launchRefusal(watch, func(l gitx.Launch) bool { return sharedRoot(targets, l.Roots()) != "" },
		fmt.Sprintf("この起動のために作った %s に、別のセッションが先に入って起動中か起動済みなので、起動しませんでした。"+
			"%s は残してあります。別のブランチ名で起動し直してください", dir, dir))
}

func launchRefusal(watch *gitx.LaunchWatch, occupies func(gitx.Launch) bool, message string) func() *SpawnRefusal {
	return func() *SpawnRefusal {
		for _, l := range watch.Launches() {
			if occupies(l) {
				return &SpawnRefusal{Status: 409, Code: "spawn_working_copy_busy", Message: message}
			}
		}
		return nil
	}
}

// spawnOwnWorkingCopy reports whether target (physicalDir's answer) is the working copy the parent is
// running in RIGHT NOW. Four conditions, each closing a way to share a copy the parent is not
// using:
//   - the parent is live and not archived: a stopped parent's stored Dir says where it WAS, and a
//     stranger may be the one working there now;
//   - the parent's stored Dir is already canonical: Meta.Dir keeps the spelling the launch used, and
//     a symlink retargeted since then makes the stored string name a copy the parent never ran in.
//     An alias-launched parent therefore cannot opt in (conservative: its real cwd is unprovable);
//   - the canonical forms match;
//   - the parent's process entered that folder (sessionRootKey): a stored Dir that is canonical now
//     was a link at launch when a real folder has taken the link's place since.
func spawnOwnWorkingCopy(parent, target string) bool {
	m, ok := session.ReadMeta(parent)
	if !ok || m.Archived || m.Dir == "" || !sessionAliveFn(m) {
		return false
	}
	key := workingCopyKey(m.Dir)
	return key == filepath.Clean(m.Dir) && key == target && sessionRootKey(m) == target
}

// spawnedChildOf is countChildren's predicate: parent created m with create_session. A fork of a
// child (origin=handoff) or a Console launch from a handoff proposal keeps the lineage but is a
// person's launch, and does not qualify.
func spawnedChildOf(m session.Meta, parent string) bool {
	return parent != "" && m.OriginSession == parent && session.OriginOf(m) == session.OriginSession
}

// physicalDir is the directory an absolute dir names on disk, resolved component by component.
// Unlike workingCopyKey it does not clean the path lexically first: "link/.." is the parent of
// link's TARGET, and a lexical clean would make it link's own parent, a different working copy.
// It has no fallback: a path that does not resolve now is an error.
func physicalDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("not an absolute path: %s", dir)
	}
	return filepath.EvalSymlinks(dir)
}

// workingCopyRootFn reports whether dir (canonical) is the root of a working copy: the top level
// of a git checkout, wherever it lives, or a space. A child that runs in a folder INSIDE a checkout
// is no basis for a share, because the occupancy check looks at and beneath the target, and a
// stranger at that checkout's root would sit above it while sharing its index and branch. err is
// set when git could not answer (a timeout, a failure other than "not a git repository"): that is
// "unknown", never "no". A variable so tests can stand in for git.
var workingCopyRootFn = func(dir string) (bool, error) {
	if spacex.FolderOf(dir) != "" {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := gitx.CmdContext(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel")
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		// Only discovery finding no repository at all is a "no". git says "not a git repository:
		// <gitdir>" when a worktree's .git file points at an admin directory it cannot use right
		// now, and that is "unknown".
		var ee *exec.ExitError
		if errors.As(err, &ee) && ctx.Err() == nil && strings.Contains(stderr.String(), "not a git repository (or any") {
			return false, nil
		}
		return false, fmt.Errorf("git rev-parse in %s: %w: %s", dir, err, strings.TrimSpace(stderr.String()))
	}
	// Only the line break git ends its answer with is taken off: a checkout whose name ends in a
	// space is still that checkout.
	top, err := filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
	if err != nil {
		return false, err
	}
	return top == dir, nil
}

// liveTmuxNamesFn is tmuxx.LiveSessionNamesChecked behind a seam: the share is decided on one
// listing that can fail, where a per-session has-session read turns a failed query into "stopped".
// Its keys are session names, the tmux prefix already taken off.
var liveTmuxNamesFn = tmuxx.LiveSessionNamesChecked

// spawnChildWorkingCopy decides a share of target (physicalDir's answer: absolute, clean, every
// symlink and ".." resolved) as the working copy of the parent's own children. siblings are the
// children whose stored Dir is exactly target, so spelled as the directory it names on disk (any
// other spelling cannot prove where that child runs, and is not resolved a second time here: a
// read that failed once would drop the child silently), and the root of a working copy
// (workingCopyRootFn), not
// archived, live OR stopped (a reviewer may come after the implementer has been stopped), sorted
// by name; none means target is not a child's copy and the caller goes on as without the flag.
// blocker, when not empty, says why the share cannot be granted:
//   - another live session may run in the copy, at its root or below (gitx.LiveIn, the delete
//     guards' own predicate, so an alias, one re-pointed since included, or a subfolder of the same
//     checkout counts). The waiver
//     covers the parent and the siblings named above, never a stranger, and not one of the
//     parent's own children whose stored Dir does not prove where it runs: it would share the
//     copy without being named in the warning or told. This matters most for a stopped child,
//     whose old worktree a different session may be working in now;
//   - one of the siblings runs, but its process entered another folder (sessionRootKey): its stored
//     Dir was a link then, and the child would be told of a neighbour that is not there;
//   - the session list, a meta in it, or the tmux session list could not be read, or git could not
//     say whether target is a checkout's top level: when in doubt the answer is "busy".
//
// unconfirmed is true when the session list or a meta in it could not be read: whose copy target
// is was never established, so its blocker is a bare reason and the refusal must not claim target
// belongs to a child. Every other blocker comes after a child's stored Dir matched target.
func spawnChildWorkingCopy(parent, target string) (siblings []sharedSibling, blocker string, unconfirmed bool) {
	metas, unreadable, listErr := session.ListMetasChecked()
	if listErr != nil {
		return nil, "セッションの一覧を読めない", true
	}
	// Ahead of looking for a basis: the unreadable meta may be the child whose copy this is.
	if len(unreadable) > 0 {
		return nil, "読めないセッション情報がある", true
	}
	var basis []session.Meta
	for _, m := range metas {
		if m.Archived || !spawnedChildOf(m, parent) || m.Dir != target {
			continue
		}
		basis = append(basis, m)
	}
	if len(basis) == 0 {
		return nil, "", false
	}
	// One answer for the target, which every basis shares: a per-child query that failed once
	// could drop just that child from the warning and the notice.
	root, err := workingCopyRootFn(target)
	if err != nil {
		return nil, "Git ワークツリーのルートかどうかを確かめられない", false
	}
	if !root {
		return nil, "", false
	}
	tmuxLive, err := liveTmuxNamesFn()
	if err != nil {
		return nil, "tmux のセッション一覧を読めず、ほかに動いているセッションがないことを確かめられない", false
	}
	// A Terminal session is live by the checked listing alone; a Managed one by its handle.
	live := func(m session.Meta) bool {
		if m.DriverKind() == session.DriverManaged {
			return sessionAliveFn(m)
		}
		return tmuxLive[m.Name]
	}
	named := map[string]bool{}
	for _, m := range basis {
		named[m.Name] = true
		s := sharedSibling{Name: m.Name, Live: live(m)}
		if s.Live && sessionRootKey(m) != target {
			return nil, fmt.Sprintf("セッション %s が別の場所で起動しており、そこで動いていることを確かめられない", m.Name), false
		}
		siblings = append(siblings, s)
	}
	in := gitx.LiveIn(target)
	for _, m := range metas {
		// Archived sessions are looked at too: archiving does not prove the process ended (a
		// failed kill is not undone), and what decides occupancy is whether it runs.
		if named[m.Name] || m.Name == parent || !in(m) || !live(m) {
			continue
		}
		return nil, fmt.Sprintf("セッション %s もそこで動いている（またはそこで動いていないことを確かめられない）", m.Name), false
	}
	sort.Slice(siblings, func(i, j int) bool { return siblings[i].Name < siblings[j].Name })
	return siblings, "", false
}

const sharedCopyRules = "Do not checkout, switch, stash, reset or change branches. Stage and commit explicitly by path " +
	"(git add <path>; git commit <path> -m ...), never git add -A / commit -a: another session's changes sit in the same index."

// SharedWorkingCopyWarning is the standing warning for a child that was started INTO a shared
// working copy: its parent's live one when siblings is empty, otherwise the copy of the named
// siblings (the parent's other children). Built here for the reason SpawnEnvelope is: a caller
// cannot omit it. "Commit only your files" is not enough — a commit takes the shared index — so
// the rule is to stage and commit explicitly by path.
//
// A stopped sibling is named as such and as one that may come back: a reviewer told the copy is
// quiet would otherwise read a resumed implementer's edits as its own tree changing under it.
//
// With a task it is appended to it. Without one it IS the first instruction, under the spawn
// envelope: a child that heard nothing about the shared copy would edit it as if it were alone
// once its user hands it work.
func SharedWorkingCopyWarning(parent string, siblings []sharedSibling, prompt string) string {
	warning := "[agent-fleet:shared-working-copy] You share this working copy, its index and its " +
		"branch with your parent session, which is working in it right now. " + sharedCopyRules
	if len(siblings) > 0 {
		parts := make([]string, 0, len(siblings))
		for _, s := range siblings {
			if s.Live {
				parts = append(parts, s.Name+" (working in it right now)")
			} else {
				parts = append(parts, s.Name+" (stopped now; it may be resumed into this same copy at any time)")
			}
		}
		other := "another session"
		if len(siblings) > 1 {
			other = "other sessions"
		}
		warning = "[agent-fleet:shared-working-copy] You share this working copy, its index and its branch with " +
			strings.Join(parts, ", ") + ", " + other + " your parent session started. " + sharedCopyRules
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return SpawnEnvelope(parent, warning+" No task has been given yet: wait for one.")
	}
	return prompt + "\n\n" + warning
}

// spawnKindRefusal refuses raw shells (ADR 0073 decision 8, the reasoning of ADR 0041
// decision 5). Starting a shell is arbitrary command execution, and the approval gate the
// operator's create has for exactly this is a no-op without a conversation — so on this surface
// it is not a weaker gate, it is no gate.
func spawnKindRefusal(kind string) *SpawnRefusal {
	switch NormalizeKind(kind) {
	case session.KindShell, session.KindSSM:
		return &SpawnRefusal{Status: 400, Code: "spawn_kind_refused",
			Message: "セッションからは shell / ssm のセッションを起こせません（任意コマンド実行になるため）。" +
				"利用者に Console から起動してもらってください"}
	}
	return nil
}

// SpawnEnvelope builds the line placed at the head of a session-spawned child's first
// instruction (ADR 0073 decision 14).
//
// Without it the child cannot tell its parent's instruction from one its user typed: delivery
// is typing into the TUI, and with report_to empty nothing else on that turn says where it came
// from. The convention is peerEnvelope's, one axis over — `from=` names the session, and the
// standing rules for receiving one live in workspace-notes.md. reply= is not part of it: a
// child answers through the report-back line the tool appends, or not at all.
//
// Built here, like the peer envelope, so that a caller cannot omit it or forge another
// session's name by replacing the thin MCP layer.
func SpawnEnvelope(parent, prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" || !session.ValidName(parent) {
		return prompt
	}
	return spawnLine(parent) + " " + prompt
}

// spawnLine is the envelope alone, "" without a parent.
func spawnLine(parent string) string {
	if !session.ValidName(parent) {
		return ""
	}
	return "[agent-fleet:spawn from=" + parent + "]"
}

// SpawnRenameRefusal keeps a parent's rename off a title the USER chose (ADR 0073 decision 4,
// amendment 2026-09-11).
//
// Renaming a child is the parent's to do — a child gets reused and its name goes stale, which is
// what makes list_child_sessions' titles and the Console's left pane disagree with the work. But
// the title is also the one field of a session the user edits by hand, and a parent that
// overwrites it takes away something a person typed with no trace that it happened. So the two
// writers are ordered rather than arbitrated: the user's rename always lands (and takes the title
// out of the parent's reach), the parent's only lands while nobody has.
//
// It lives here, beside the create refusals and in the AGENT, for the reason at the top of this
// file: an invariant held only in the MCP layer is one anyone can walk around by replacing that
// layer — and the Console writes this same endpoint.
//
// Deliberately NOT the ownership check. That one is sessionDriveAllowed's, on the MCP side with
// stop/resume, because it asks who the CALLER is; this asks only what is already stored.
func SpawnRenameRefusal(m session.Meta) *SpawnRefusal {
	if m.TitleSetBy != session.TitleSetByUser {
		return nil
	}
	return &SpawnRefusal{Status: 409, Code: "title_set_by_user",
		Message: fmt.Sprintf("セッション %q の題名は利用者が Console で付け替えたものなので、"+
			"親からは変更できません。変えたいときは利用者に頼んでください", m.Name)}
}

// SpawnCreateRefusal runs the origin=session refusals that depend only on the REQUEST: who is
// asking and what kind of session it wants.
//
// The working-copy refusal is deliberately not among them. It needs the resolved working
// directory, which the create only knows further down (an empty dir becomes home, a relative
// one is joined onto home, a worktree launch replaces it outright), so it is called separately
// at that point. Folding it in here would mean checking a path nobody will run in.
func SpawnCreateRefusal(parent, kind string) *SpawnRefusal {
	if r := spawnDepthRefusal(parent); r != nil {
		return r
	}
	return spawnKindRefusal(kind)
}

// KindStartRefusal is set by package main: it answers a refusal for a create whose kind's CLI
// failed to install at this workspace's start and is still not there. It lives behind a hook
// because the status file belongs to the entrypoint and is read in package main
// (boot_install_status.go). nil means nothing is known, and a create then proceeds.
var KindStartRefusal func(kind string) *SpawnRefusal

// startRefusal is the refusal for starting a process of kind (empty and unknown fold to claude,
// as a create does), nil when the hook is unset or has none.
func startRefusal(kind string) *SpawnRefusal {
	if KindStartRefusal == nil {
		return nil
	}
	return KindStartRefusal(NormalizeKind(kind))
}

// StartRefusalError carries a refusal out of ensureSessionTmux, whose callers otherwise see only
// an error string, so HandleStartSession can answer with the code instead of start_failed.
type StartRefusalError struct{ Ref *SpawnRefusal }

func (e *StartRefusalError) Error() string { return e.Ref.Message }
