package sessionx

import (
	"strings"
	"testing"
)

func TestClassifySessionCleanup(t *testing.T) {
	// Live → skipped entirely (working, not clutter).
	if _, _, _, ok := classifySessionCleanup(false, false, true, false, false); ok {
		t.Fatal("live session must not be a cleanup candidate")
	}
	// Stopped, not archived → propose archive, but review (stopped ≠ finished).
	action, safety, _, ok := classifySessionCleanup(false, false, false, false, false)
	if !ok || action != "archive_session" || safety != "review" {
		t.Fatalf("stopped: action=%q safety=%q ok=%v", action, safety, ok)
	}
	// Already archived → delete_session reclaims it (TTL-exempt, so it accumulates).
	action, safety, _, ok = classifySessionCleanup(false, true, false, false, false)
	if !ok || action != "delete_session" || safety != "review" {
		t.Fatalf("archived: action=%q safety=%q ok=%v", action, safety, ok)
	}
	// Stopped shell/ssm: no conversation to archive — propose deletion, and safe
	// (delete_session still bundles the meta to the recoverable archive).
	action, safety, reasonKey, ok := classifySessionCleanup(false, false, false, true, false)
	if !ok || action != "delete_session" || safety != "safe" || reasonKey != cleanReasonEphemeral {
		t.Fatalf("ephemeral: action=%q safety=%q reason=%q ok=%v", action, safety, reasonKey, ok)
	}
	// Deletion lock (docs/log/45): listed, but keep and with no action — the operator must
	// never propose a tool call that the Agent will refuse with 403.
	for _, archived := range []bool{false, true} {
		action, safety, reasonKey, ok := classifySessionCleanup(true, archived, false, false, false)
		if !ok || action != "" || safety != "keep" || reasonKey != cleanReasonLocked {
			t.Fatalf("locked(archived=%v): action=%q safety=%q reason=%q ok=%v", archived, action, safety, reasonKey, ok)
		}
	}
}

func TestClassifyWorktreeCleanup(t *testing.T) {
	cases := []struct {
		name       string
		f          worktreeFacts
		wantAction string
		wantSafety string
		wantReason string
	}{
		{"live session blocks", worktreeFacts{liveCount: 1, sessions: 1, relation: "contained"}, "", "keep", cleanReasonWtLive},
		{"dirty is protected", worktreeFacts{dirty: true, relation: "contained"}, "", "keep", cleanReasonWtDirty},
		{"ahead is protected", worktreeFacts{ahead: 2, upstream: true, relation: "contained"}, "", "keep", cleanReasonWtDirty},
		{"merged clean is safe", worktreeFacts{relation: "contained"}, "delete_worktree", "safe", cleanReasonWtMerged},
		{"same as parent is safe", worktreeFacts{relation: "same"}, "delete_worktree", "safe", cleanReasonWtMerged},
		{"merged clean is safe with a stopped session", worktreeFacts{sessions: 1, relation: "contained"}, "delete_worktree", "safe", cleanReasonWtMerged},
		{"clean unmerged needs review", worktreeFacts{relation: "unmerged"}, "delete_worktree", "review", cleanReasonWtUnmerged},
		{"clean diverged needs review", worktreeFacts{relation: "diverged"}, "delete_worktree", "review", cleanReasonWtUnmerged},
		{"unknown relation reviews", worktreeFacts{}, "delete_worktree", "review", cleanReasonWtUnmerged},
		// A squash-merged branch stays "unmerged" against the parent; its commits are on the
		// remote branch, so a worktree nobody is in loses nothing.
		{"pushed unmerged without sessions is safe", worktreeFacts{upstream: true, relation: "unmerged"}, "delete_worktree", "safe", cleanReasonWtPushed},
		{"pushed diverged without sessions is safe", worktreeFacts{upstream: true, relation: "diverged"}, "delete_worktree", "safe", cleanReasonWtPushed},
		{"pushed but a stopped session is still listed", worktreeFacts{sessions: 1, upstream: true, relation: "unmerged"}, "delete_worktree", "review", cleanReasonWtUnmerged},
		// The remote branch deleted after the merge: no upstream, but the creator's PR merged.
		{"landed without upstream is safe", worktreeFacts{landed: true, relation: "unmerged"}, "delete_worktree", "safe", cleanReasonWtLanded},
		{"landed but a stopped session is still listed", worktreeFacts{sessions: 1, landed: true, relation: "unmerged"}, "delete_worktree", "review", cleanReasonWtUnmerged},
		{"landed but dirty is protected", worktreeFacts{landed: true, dirty: true, relation: "unmerged"}, "", "keep", cleanReasonWtDirty},
		// A deletion lock (docs/log/45) stops at keep even when the "safe to delete"
		// conditions are met.
		{"locked beats safe", worktreeFacts{locked: true, relation: "contained"}, "", "keep", cleanReasonLocked},
		{"locked beats pushed", worktreeFacts{locked: true, upstream: true, landed: true, relation: "unmerged"}, "", "keep", cleanReasonLocked},
		// Same for a worktree a deletion-locked session lives in — handleDeleteRepo
		// refuses with 403, so it must never be proposed as safe (locks on stopped and
		// archived sessions count too).
		{"locked session inside beats safe", worktreeFacts{lockedSessions: 1, relation: "contained"}, "", "keep", cleanReasonWtLockedSess},
		{"locked session inside beats pushed", worktreeFacts{lockedSessions: 1, upstream: true, relation: "unmerged"}, "", "keep", cleanReasonWtLockedSess},
	}
	for _, c := range cases {
		action, safety, reasonKey := classifyWorktreeCleanup(c.f)
		if action != c.wantAction || safety != c.wantSafety || reasonKey != c.wantReason {
			t.Errorf("%s: action=%q safety=%q reason=%q (want %q/%q/%q)", c.name, action, safety, reasonKey, c.wantAction, c.wantSafety, c.wantReason)
		}
		// A classifier must return a KNOWN key — an ad-hoc sentence would reach the Console
		// untranslated (ADR 0033) and cleanupReasonText would echo it back as its own text.
		if _, known := cleanupReasonJA[reasonKey]; !known {
			t.Errorf("%s: reason key %q is not in cleanupReasonJA", c.name, reasonKey)
		}
	}
}

// The reason keys of a cleanup candidate are translated by the Console's catalogues
// (ADR 0033). Add a key on the Go side and forget the catalogue, and only the English
// Console quietly falls back to ja, where nobody notices.
func TestCleanupReasonKeysExistInConsoleCatalogs(t *testing.T) {
	for _, locale := range []string{"ja", "en"} {
		catalog := consoleCatalog(t, locale)
		for key := range cleanupReasonJA {
			if !consoleCatalogHasKey(catalog, key) {
				t.Errorf("%s catalog is missing %q", locale, key)
			}
			// The Console also renders each reason as a state badge + hint (row line 2,
			// clean.reason_badge.* / clean.reason_hint.*). A missing pair degrades to the
			// full sentence silently — keep the split catalogs complete instead.
			suffix := strings.TrimPrefix(key, "clean.reason.")
			for _, derived := range []string{"clean.reason_badge." + suffix, "clean.reason_hint." + suffix} {
				if !consoleCatalogHasKey(catalog, derived) {
					t.Errorf("%s catalog is missing %q", locale, derived)
				}
			}
		}
	}
}

func TestAStoppedSessionWhosePRsAllMergedSaysSoButStaysReview(t *testing.T) {
	// Review, not safe: the links are as last polled, and "select all safe" must not archive a
	// session whose branch may have gained an open PR since.
	action, safety, reasonKey, ok := classifySessionCleanup(false, false, false, false, true)
	if !ok || action != "archive_session" || safety != "review" || reasonKey != cleanReasonPRsMerged {
		t.Fatalf("got %q %q %q %v, want archive_session review prs_merged", action, safety, reasonKey, ok)
	}
	// Still running, locked, already archived or a shell: the merged PRs change nothing.
	if _, _, _, ok := classifySessionCleanup(false, false, true, false, true); ok {
		t.Fatal("a live session became a cleanup candidate")
	}
	if _, safety, _, _ := classifySessionCleanup(true, false, false, false, true); safety != "keep" {
		t.Fatalf("locked: safety %q, want keep", safety)
	}
	if action, _, reasonKey, _ := classifySessionCleanup(false, true, false, false, true); action != "delete_session" || reasonKey != cleanReasonArchived {
		t.Fatalf("archived: %q %q, want the archived row unchanged", action, reasonKey)
	}
	if reasonKey := cleanupReasonText(cleanReasonPRsMerged); reasonKey == cleanReasonPRsMerged {
		t.Fatal("no source-language sentence for prs_merged")
	}
}
