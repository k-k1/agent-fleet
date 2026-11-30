package sessionx

// GET /sessions/cleanup — an on-demand survey of what can be tidied up: finished
// sessions still listed, and worktrees whose work is done. It only READS and
// classifies; acting is the caller's job (archive_session / delete_worktree, guarded).
// The passive TTL sweep (HandleListSessions) only ever ARCHIVES (ADR 0097), so this is
// the only route by which a session or a worktree is actually removed — surfaced to both
// the Console and the assistant so a fleet that has drifted into chaos can be swept
// deliberately, by a person.

import (
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// cleanupCandidate is one tidy-up target. safety grades how safe it is to act on:
//   - "safe":   reversible or provably done (a merged, clean worktree with no live
//     session; the assistant may act after a one-line confirm).
//   - "review": act only after checking (a stopped session might still be wanted; a
//     clean-but-unmerged worktree holds commits not yet in the parent).
//   - "keep":   do NOT auto-clean (live sessions, uncommitted/unpushed work) — needs
//     the user to stop/push/force in the Console.
//
// action names the tool that acts on it ("archive_session" / "delete_worktree" /
// "delete_cache" — the last is a Console action only, the assistant has no tool for it), or
// "" when there is no assistant action (informational — orphan panes, archived rows).
type cleanupCandidate struct {
	Type    string `json:"type"` // "session" | "worktree" | "branch" | "cache"
	Action  string `json:"action,omitempty"`
	ID      string `json:"id"` // session name, or repo base name (delete_worktree arg)
	Display string `json:"display,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Path    string `json:"path,omitempty"`
	// Repo is the working-copy FOLDER basename under ~/repos ("agent-fleet@wip-sw32vcm"
	// for a worktree, "agent-fleet" for the clone). Every type carries it — it is what
	// the Console groups the list by (repo → working copy), so a session candidate has to
	// name its working copy just like the worktree and branch candidates do. A space or home
	// session names its directory's folder instead (session.FolderLabel). "" for an orphan
	// pane (no meta ⇒ no known dir).
	Repo      string `json:"repo,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Relation  string `json:"relation,omitempty"` // worktree vs parent: same|contained|unmerged|diverged
	Dirty     bool   `json:"dirty,omitempty"`
	Ahead     int    `json:"ahead,omitempty"`
	Safety    string `json:"safety"` // safe | review | keep
	ReasonKey string `json:"reason_key,omitempty"`
	Reason    string `json:"reason"`
	// Bytes / Files size a "cache" row (what the delete reclaims); Dirs counts the
	// per-session directories it covers. 0 on every other type.
	Bytes int64 `json:"bytes,omitempty"`
	Files int   `json:"files,omitempty"`
	Dirs  int   `json:"dirs,omitempty"`
	// Truncated = the scan behind a "cache" row stopped at its entry budget: the row covers
	// only what was looked at, a delete takes only that, and the next survey shows the rest.
	Truncated bool `json:"truncated,omitempty"`
	// Unreadable counts orphan folders a "cache" row leaves out because something inside
	// could not be read — a state that surveying again does not change.
	Unreadable int `json:"unreadable,omitempty"`
	// Stuck = the scan behind a "cache" row could not finish a single folder within its
	// budget, and would stop at the same place again.
	Stuck bool `json:"stuck,omitempty"`
	// Unjudged counts session folders left alone because the session store is missing.
	Unjudged int `json:"unjudged,omitempty"`
}

// The "reason" of a candidate is text WE generate for the user to read, so per ADR 0033
// it is carried as a catalog key and rendered by the Console (`clean.reason.*` in
// console/src/lib/i18n/locales/{ja,en}/admin.ts) — it follows settings.locale instead of
// freezing to Japanese as it did before.
//
// Reason still ships the source-language (ja, ADR 0016 §4) sentence: it is the fallback
// for a Console that does not know a key (version skew), and it is what the assistant /
// operator actually reads — list_cleanup_candidates relays this JSON to the model, which
// has no catalog. Two readers, one field each: key for the Console, prose for the model.
const (
	cleanReasonLocked       = "clean.reason.locked"
	cleanReasonArchived     = "clean.reason.archived"
	cleanReasonStopped      = "clean.reason.stopped"
	cleanReasonPRsMerged    = "clean.reason.prs_merged"
	cleanReasonEphemeral    = "clean.reason.ephemeral"
	cleanReasonOrphanPane   = "clean.reason.orphan_pane"
	cleanReasonWtLive       = "clean.reason.wt_live"
	cleanReasonWtLockedSess = "clean.reason.wt_locked_session"
	cleanReasonWtDirty      = "clean.reason.wt_dirty"
	cleanReasonWtMerged     = "clean.reason.wt_merged"
	cleanReasonWtUnmerged   = "clean.reason.wt_unmerged"
	cleanReasonWtPushed     = "clean.reason.wt_pushed"
	cleanReasonWtLanded     = "clean.reason.wt_landed"
	cleanReasonBranchMerged = "clean.reason.branch_merged"
	cleanReasonCacheOrphan  = "clean.reason.cache_orphan"
	cleanReasonCacheUnsafe  = "clean.reason.cache_unsafe"
	cleanReasonCachePartial = "clean.reason.cache_partial"
	cleanReasonCacheUnread  = "clean.reason.cache_unreadable"
	cleanReasonCacheStalled = "clean.reason.cache_stalled"
	cleanReasonCacheStuck   = "clean.reason.cache_stuck"
	cleanReasonCacheNoStore = "clean.reason.cache_no_store"
)

var cleanupReasonJA = map[string]string{
	cleanReasonLocked:       "ロック中（削除保護。解除するまで掃除対象外）",
	cleanReasonArchived:     "アーカイブ済み（自動では消えない。delete_session で回収可・復元可）",
	cleanReasonStopped:      "停止中（再開可能）。完了していれば archive で一覧から整理（放置でも期限が来ればアーカイブへ移る）",
	cleanReasonPRsMerged:    "停止中で、このセッションのプルリクエストはすべて終わっている（1 件以上マージ済み、残りはクローズ）。最後に見た状態なので、確認してから archive で整理（復元可）",
	cleanReasonEphemeral:    "停止中の shell/ssm（残す会話なし）。削除で片付く",
	cleanReasonOrphanPane:   "orphan（メタ無しの実行中ペイン）。Console でアタッチ/整理",
	cleanReasonWtLive:       "稼働中のセッションがある（先に停止が必要）",
	cleanReasonWtLockedSess: "削除ロックされたセッションが残っている（解除するまで削除不可）",
	cleanReasonWtDirty:      "未コミット/未pushの変更あり（push か Console で強制削除）",
	cleanReasonWtMerged:     "マージ済み・クリーン（親に取り込み済み）",
	cleanReasonWtUnmerged:   "クリーンだが未マージ（固有コミットあり。削除でブランチは残るが要確認）",
	cleanReasonWtPushed:     "クリーンで、コミットはすべてリモートのブランチに push 済み。残っているセッションもない（削除はごみ箱から復元可）",
	cleanReasonWtLanded:     "クリーンで、作成したセッションのプルリクエストはマージ済み。残っているセッションもない（削除はごみ箱から復元可）",
	cleanReasonBranchMerged: "マージ済みローカルブランチ（親に取り込み済み。削除しても復元可）",
	cleanReasonCacheOrphan:  "削除済みセッション／会話のキャッシュ（ごみ箱にも無く、もう参照されない。削除は元に戻せない）",
	cleanReasonCacheUnsafe:  "読めないセッション情報かごみ箱があり、参照の有無を判定できない（何も消さない）",
	cleanReasonCachePartial: "件数が多く、上限まで点検した分だけが対象（削除後にもう一度点検すると残りが出る。元に戻せない）",
	cleanReasonCacheUnread:  "中身を読めないフォルダがあり、それは対象外（そのフォルダは点検し直しても対象にならない。権限かファイルシステムの確認が必要）",
	cleanReasonCacheStalled: "セッション情報とごみ箱が多すぎて参照の有無を判定できない（点検し直しても変わらない。ごみ箱を整理すると進む）",
	cleanReasonCacheNoStore: "セッションの保存先が見つからないので、セッションのフォルダは判定しない（チャットの分だけが対象。保存先が戻れば点検できる。元に戻せない）",
	cleanReasonCacheStuck:   "点検の上限までに 1 つも判定できない（大きすぎるフォルダか、手前に多数のフォルダがある。点検し直しても同じ所で止まるので ~/.cache/agent-fleet を手で確認する）",
}

// cleanupReasonText resolves a reason key to its source-language sentence. An unknown key
// degrades to the key itself rather than to an empty reason.
func cleanupReasonText(key string) string {
	if s, ok := cleanupReasonJA[key]; ok {
		return s
	}
	return key
}

// classifySessionCleanup grades a session meta. Returns ok=false to skip it entirely
// (it is live — working, not clutter). ephemeral = shell/ssm: no conversation worth
// keeping, so archiving is meaningless — deletion is the whole tidy-up. Pure: no
// git/tmux, so it is unit-tested.
//
// prsMerged is session.PRsAllMerged. It only changes the reason a stopped session gives: still
// review, never safe, because the record is the links as last polled, and a PR opened on the
// session's branch since then is not in it, so "select all safe" must not archive on it alone.
func classifySessionCleanup(locked, archived, live, ephemeral, prsMerged bool) (action, safety, reasonKey string, ok bool) {
	switch {
	case live:
		return "", "", "", false // running — not a cleanup target
	case locked:
		// Deletion lock (docs/log/45): not a cleanup target. Shown as keep rather than
		// silently hidden, so both the user and the operator can see why it stays.
		return "", "keep", cleanReasonLocked, true
	case archived:
		// The shelf is where the TTL sweep parks stopped sessions and where automation
		// stops (ADR 0097), so it only ever grows: delete_session is the one thing that
		// reclaims it (meta + jsonl), bundled to a recoverable archive first. Review before
		// acting — a row here may have been shelved by hand precisely to keep it.
		return "delete_session", "review", cleanReasonArchived, true
	case ephemeral:
		// A stopped shell/ssm holds nothing restorable — delete_session still bundles
		// its meta to the recoverable archive, so this is safe to act on in bulk.
		return "delete_session", "safe", cleanReasonEphemeral, true
	case prsMerged:
		return "archive_session", "review", cleanReasonPRsMerged, true
	default:
		// Stopped but resumable: finished work sitting in the active list. archive is
		// reversible (restore), but "stopped" ≠ "finished", so review before acting.
		return "archive_session", "review", cleanReasonStopped, true
	}
}

// worktreeFacts is what classifyWorktreeCleanup grades a linked worktree from. The handler
// reads the git and session state; the grading stays pure.
type worktreeFacts struct {
	locked         bool
	lockedSessions int
	liveCount      int
	// sessions counts the non-archived sessions that may run in the worktree, live or stopped.
	sessions int
	ahead    int
	dirty    bool
	// upstream: the branch's upstream ref exists, so ahead 0 means every commit is on the remote.
	upstream bool
	relation string
	// landed: the session that created the worktree has its pull requests all merged
	// (session.PRsAllMerged), read from its meta even when it is archived.
	landed bool
}

// classifyWorktreeCleanup grades a linked worktree from its sessions and git state. Mirrors
// maybePruneWorktree's conservatism (never touch dirty/ahead). Since the stopped-TTL sweep
// stopped taking worktrees down with it (ADR 0097), this is the only thing that proposes the
// worktree of a session that is merely shelved.
//
// Safe means nothing exists only here: the parent has the commits, or they are on the
// remote branch or in a merged pull request. A squash-merged branch never reaches the
// parent's history, so the parent alone would leave every finished run's worktree for review.
// The remote and merged-PR cases also want no session left in the copy: one still listed may
// be waiting on a review of that very branch. The delete itself is restorable from the trash
// (recordWorktreeTombstone pins the commit).
func classifyWorktreeCleanup(f worktreeFacts) (action, safety, reasonKey string) {
	switch {
	case f.locked:
		return "", "keep", cleanReasonLocked // docs/log/45
	case f.lockedSessions > 0:
		// handleDeleteRepo refuses a worktree a deletion-locked session (docs/log/45) lives
		// in with 403. Proposing it as safe would only fail at execution time, so show it as
		// keep together with the reason.
		return "", "keep", cleanReasonWtLockedSess
	case f.liveCount > 0:
		return "", "keep", cleanReasonWtLive
	case f.dirty || f.ahead > 0:
		return "", "keep", cleanReasonWtDirty
	case f.relation == "contained" || f.relation == "same":
		return "delete_worktree", "safe", cleanReasonWtMerged
	case f.sessions == 0 && f.landed:
		return "delete_worktree", "safe", cleanReasonWtLanded
	case f.sessions == 0 && f.upstream:
		return "delete_worktree", "safe", cleanReasonWtPushed
	default:
		// clean but the branch has commits not in the parent (unmerged/diverged/unknown).
		return "delete_worktree", "review", cleanReasonWtUnmerged
	}
}

func HandleSessionsCleanup(w http.ResponseWriter, r *http.Request) {
	out := []cleanupCandidate{}

	// Sessions: finished/stale rows in (or hidden from) the active list.
	live := tmuxx.LiveSessionNames()
	metas := session.ListMetas()
	for _, m := range metas {
		isLive := live[m.Name] || (m.DriverKind() == session.DriverManaged && ManagedAlive(m))
		ephemeral := m.Kind == session.KindShell || m.Kind == session.KindSSM
		action, safety, reasonKey, ok := classifySessionCleanup(m.Locked, m.Archived, isLive, ephemeral, session.PRsAllMerged(m))
		if !ok {
			continue
		}
		out = append(out, cleanupCandidate{
			Type: "session", Action: action, ID: m.Name, Display: session.Display(m),
			Kind: m.Kind, Path: m.Dir, Repo: session.FolderLabel(m), Safety: safety,
			ReasonKey: reasonKey, Reason: cleanupReasonText(reasonKey),
		})
	}
	// Orphan tmux panes (live session, no meta): can't be archived by name until a meta
	// exists — informational so the operator points the user at the Console.
	for name := range live {
		if _, ok := session.ReadMeta(name); ok {
			continue
		}
		out = append(out, cleanupCandidate{
			Type: "session", ID: name, Display: name, Kind: PaneKind(name),
			Safety: "review", ReasonKey: cleanReasonOrphanPane, Reason: cleanupReasonText(cleanReasonOrphanPane),
		})
	}

	// Worktrees under ~/repos: linked worktrees whose work may be done.
	byName := make(map[string]session.Meta, len(metas))
	for _, m := range metas {
		byName[m.Name] = m
	}
	entries, _ := os.ReadDir(gitx.ReposRoot())
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(gitx.ReposRoot(), e.Name())
		if !gitx.IsGitRepo(dir) || !gitx.IsLinkedWorktree(dir) {
			continue
		}
		liveCount := len(LiveSessionsInDir(dir))
		st, _ := gitx.GitStatus(dir)
		relation := ""
		if parent := gitx.WorktreeParent(dir); parent != "" {
			relation = gitx.GitWorktreeIntegration(parent, dir, gitx.GitCurrentBranch(parent)).Relation
		}
		// Deleting a worktree that holds a deletion-locked session (stopped and archived
		// ones count) is refused with 403 too, so the same check handleDeleteRepo uses
		// (LockedSessionsInDir) marks it keep first.
		lockedSess := len(LockedSessionsInDir(metas, dir))
		action, safety, reasonKey := classifyWorktreeCleanup(worktreeFacts{
			locked: RepoLocked(dir), lockedSessions: lockedSess, liveCount: liveCount,
			sessions: len(sessionsInDir(metas, func(session.Meta) bool { return true }, dir)),
			ahead:    st.Ahead, dirty: st.Dirty, upstream: st.Upstream, relation: relation,
			landed: creatorLanded(byName, dir),
		})
		out = append(out, cleanupCandidate{
			Type: "worktree", Action: action, ID: e.Name(), Path: dir, Repo: e.Name(), Branch: st.Branch,
			Relation: relation, Dirty: st.Dirty, Ahead: st.Ahead, Safety: safety,
			ReasonKey: reasonKey, Reason: cleanupReasonText(reasonKey),
		})
	}

	// Merged local branches left behind by removed worktrees (temp/*, etc.). Only NON-
	// worktree repos are scanned as the branch home; a worktree's branch is checked out
	// there and excluded by mergedLocalBranches anyway. Deleting a merged branch is
	// recoverable (its commits are in the parent line; delete_branch records the SHA).
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(gitx.ReposRoot(), e.Name())
		if !gitx.IsGitRepo(dir) || gitx.IsLinkedWorktree(dir) {
			continue
		}
		for _, b := range gitx.MergedLocalBranches(dir) {
			out = append(out, cleanupCandidate{
				Type: "branch", Action: "delete_branch", ID: e.Name(), Repo: e.Name(), Branch: b,
				Safety: "safe", ReasonKey: cleanReasonBranchMerged, Reason: cleanupReasonText(cleanReasonBranchMerged),
			})
		}
	}

	out = append(out, cacheCleanupCandidates(time.Now())...)

	counts := map[string]int{"safe": 0, "review": 0, "keep": 0}
	for _, c := range out {
		counts[c.Safety]++
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"candidates": out, "counts": counts})
}

// cacheCleanupCandidates turns the cache orphan scan (cache_orphans.go) into one row per
// feature — hundreds of per-session directories as hundreds of rows would bury the rest of
// the survey, and nobody picks among them: they are all equally unreachable.
//
// Graded safe: "provably done" is the grade's other half, and unreachable is provable here.
// It is the one delete in this list with no gz trash behind it — images do not compress and
// the restore reads a whole archive into memory — so the reason text says it cannot be undone.
// An unprovable scan is shown as keep rather than hidden, like a locked session.
func cacheCleanupCandidates(now time.Time) []cleanupCandidate {
	var out []cleanupCandidate
	for _, feature := range CacheOrphanFeatures {
		found, err := ScanCacheOrphans(feature, now, nil)
		if err != nil {
			out = append(out, cleanupCandidate{
				Type: "cache", ID: feature, Safety: "keep",
				ReasonKey: cleanReasonCacheUnsafe, Reason: cleanupReasonText(cleanReasonCacheUnsafe),
			})
			continue
		}
		reason := cacheReason(found)
		if len(found.Dirs) == 0 {
			if reason != cleanReasonCacheOrphan {
				// Nothing it could clear, but something it could not judge: say so rather
				// than show nothing, which would read as "nothing to tidy".
				out = append(out, cleanupCandidate{
					Type: "cache", ID: feature, Safety: "keep",
					Truncated: found.Truncated, Unreadable: found.Unreadable, Stuck: found.Stuck, Unjudged: found.Unjudged,
					ReasonKey: reason, Reason: cleanupReasonText(reason),
				})
			}
			continue
		}
		out = append(out, cleanupCandidate{
			Type: "cache", Action: "delete_cache", ID: feature, Safety: "safe",
			Bytes: found.Bytes, Files: found.Files, Dirs: len(found.Dirs),
			Truncated: found.Truncated, Unreadable: found.Unreadable, Stuck: found.Stuck, Unjudged: found.Unjudged,
			ReasonKey: reason, Reason: cleanupReasonText(reason),
		})
	}
	return out
}

// cacheReason picks the note a cache row carries — the one whose fix comes first. Too many
// records to judge anything at all; then no session store to judge sessions against; then
// folders that could not be read (a definite fault a
// person must fix); then a scan that could not finish anything (look by hand); then a budget
// cut the next press resolves. The other states still ride on the row's own fields, so the
// Console can show that part was left unchecked.
func cacheReason(found CacheOrphans) string {
	switch {
	case found.Stalled:
		return cleanReasonCacheStalled
	case found.Unjudged > 0:
		return cleanReasonCacheNoStore
	case found.Unreadable > 0:
		return cleanReasonCacheUnread
	case found.Stuck:
		return cleanReasonCacheStuck
	case found.Truncated:
		return cleanReasonCachePartial
	}
	return cleanReasonCacheOrphan
}

// creatorLanded reports whether the session recorded as the worktree's creator has its pull
// requests all merged. An unknown or unreadable creator answers false: when in doubt, review.
func creatorLanded(byName map[string]session.Meta, dir string) bool {
	creator, _ := gitx.ReadWorktreeCreatorState(dir)
	if creator == "" {
		return false
	}
	m, ok := byName[creator]
	return ok && session.PRsAllMerged(m)
}
