package main

import "net/http"

// Memo queue (docs/log/21) — per-member notes accumulated across devices, then flushed
// to a session as one message. Scoped by membership (no workspace build for CRUD).
func registerMemoRoutesFor(mux *http.ServeMux, cp memoCP) {
	memo := newMemoAPI(cp)
	// The face each route is registered with is what the memo cores read the provenance and
	// the queue rules from (memo_queue.go). It is never taken from the request.
	console, token := memoViaConsole, memoVia{face: memoFaceToken}
	mux.HandleFunc("GET /api/memos", memo.withMembership(memo.listConsole))
	mux.HandleFunc("POST /api/memos", memo.withMembership(memo.create(console)))
	mux.HandleFunc("POST /api/memos/flush", memo.withResolved(memo.flush(console)))
	// Release (ADR 0137): Console only. The workspace does not hold the member's session, and
	// the token face has no route for it.
	mux.HandleFunc("POST /api/memos/release", memo.withMembership(memo.release))
	// Stop chain (ADR 0137, addendum 2026-11-20): Console only, like the release it takes back.
	mux.HandleFunc("POST /api/memos/{id}/stop-chain", memo.withMembership(memo.stopChain))
	// Run next (#5021): Console only, like Run now; the token face has no route that changes it.
	mux.HandleFunc("POST /api/memos/{id}/run-next", memo.withMembership(memo.setRunNext))
	mux.HandleFunc("POST /api/memos/{id}/confirm-prerequisite", cp.JSONSameOriginOnly(memo.withMembership(memo.confirmPrerequisite)))
	mux.HandleFunc("PATCH /api/memos/{id}", memo.withMembership(memo.update(console)))
	mux.HandleFunc("DELETE /api/memos/{id}", memo.withMembership(memo.delete(console)))

	// First-class categories (docs/log/21 UI overhaul): add empty, rename (cascades), reorder.
	mux.HandleFunc("GET /api/memo-categories", memo.withMembership(memo.listCategories))
	mux.HandleFunc("POST /api/memo-categories", memo.withMembership(memo.createCategory))
	mux.HandleFunc("PATCH /api/memo-categories/{id}", memo.withMembership(memo.updateCategory(console)))
	mux.HandleFunc("DELETE /api/memo-categories/{id}", memo.withMembership(memo.deleteCategory(console)))

	// Queue settings (ADR 0137): written from the Console only, like the release. The list is also
	// read on the token face (below); no write is.
	mux.HandleFunc("GET /api/memo-queues", memo.withMembership(memo.listQueues))
	mux.HandleFunc("PUT /api/memo-queues/{categoryId}", memo.withMembership(memo.putQueue))
	mux.HandleFunc("DELETE /api/memo-queues/{categoryId}", memo.withMembership(memo.deleteQueue))
	mux.HandleFunc("POST /api/memo-queues/{categoryId}/resume", memo.withMembership(memo.resumeQueue))
	// Fire now and the delivery ledger (ADR 0137 section 6): the fire, resume, end and return are
	// Console only; the ledger is also read on the token face, without hand-back reasons. The fire is a
	// person's press, through the same reservation and claim as an automatic fire.
	mux.HandleFunc("POST /api/memo-queues/{categoryId}/fire", memo.withResolved(memo.fire))
	mux.HandleFunc("POST /api/memo-queues/{categoryId}/fire/{memoId}", memo.withResolved(memo.fireOne))
	// The repository's settings file (#4881): how it differs from the member's settings, the
	// member's approval of some or all of the differences, and the member's settings written as a
	// file. Console only; 404 when AF_MEMO_QUEUE_REPO_SETTINGS is turned off.
	mux.HandleFunc("GET /api/memo-queues/{categoryId}/repo-settings", memo.repoSettingsRoute())
	mux.HandleFunc("POST /api/memo-queues/{categoryId}/repo-settings/approve", memo.repoApproveRoute())
	mux.HandleFunc("GET /api/memo-queues/{categoryId}/repo-settings/export", memo.repoExportRoute())
	mux.HandleFunc("GET /api/memo-queues/{categoryId}/deliveries", memo.withMembership(memo.listDeliveries(console)))
	// End an open run from the history: close it as "ended" and retire its session. Console only.
	mux.HandleFunc("POST /api/memo-queues/{categoryId}/deliveries/{id}/end", memo.withMembership(memo.endDelivery))
	// Return a closed run's messages to the queue (ADR 0137, addendum 2026-11-19, part B): the
	// person's own press, Console only. Never on the token face or /mcp.
	mux.HandleFunc("POST /api/memo-queues/{categoryId}/deliveries/{id}/return", memo.withMembership(memo.returnDelivery))
	// Tidy runs (ADR 0137 section 8): the Console's run list and undo. Neither is on the token face or /mcp.
	mux.HandleFunc("GET /api/memo-queues/{categoryId}/tidy-runs", memo.withMembership(memo.listTidyRuns))
	mux.HandleFunc("POST /api/memo-tidy-runs/{runId}/undo", memo.withMembership(memo.undoTidy))
	// The manual Tidy's apply: the member's approved preview, applied as one run. Console only, and
	// it never calls the Agent.
	mux.HandleFunc("POST /api/memo-tidy/apply", memo.withMembership(memo.applyTidy))

	// Internal (operator-token) face: an in-container fleet operator has no
	// gateway session, so it hits these with its AF_MEMO_TOKEN Bearer (memo_bridge.go).
	// /internal/* is session-exempt; auth + membership scoping live in withMemoToken.
	mux.HandleFunc("GET /internal/memos", memo.withMemoToken(memo.list))
	mux.HandleFunc("POST /internal/memos", memo.withMemoToken(memo.create(token)))
	mux.HandleFunc("POST /internal/memos/flush", memo.withMemoTokenResolved(memo.flush(token)))
	mux.HandleFunc("PATCH /internal/memos/{id}", memo.withMemoToken(memo.update(token)))
	mux.HandleFunc("DELETE /internal/memos/{id}", memo.withMemoToken(memo.delete(token)))
	// A queue run's session hands its message back (defer_queue_item, relayed by the Agent with
	// the session's name). Only records the request: a clean close applies it.
	mux.HandleFunc("POST /internal/memo-deliveries/{id}/defer", memo.withMemoToken(memo.deferDelivery))
	// Auto-run queues for the fleet operator (ADR 0137, addendum 2026-11-21): reads only, the
	// settings and the run history. AF_MEMO_TOKEN is in the environment of every session of the
	// workspace, so nothing here may write the settings, release, return a run's messages, run
	// now, resume or end a run: the same handlers on /api need the member's Console login.
	// The history answers without the sessions' hand-back reasons (listDeliveries(token)).
	// TestMemoQueueTokenFaceIsTheReadOnlyAllowlist holds the list.
	mux.HandleFunc("GET /internal/memo-queues", memo.withMemoToken(memo.listQueues))
	mux.HandleFunc("GET /internal/memo-queues/{categoryId}/deliveries", memo.withMemoToken(memo.listDeliveries(token)))
	mux.HandleFunc("GET /internal/memo-categories", memo.withMemoToken(memo.listCategories))
	mux.HandleFunc("POST /internal/memo-categories", memo.withMemoToken(memo.createCategory))
	mux.HandleFunc("PATCH /internal/memo-categories/{id}", memo.withMemoToken(memo.updateCategory(token)))
	mux.HandleFunc("DELETE /internal/memo-categories/{id}", memo.withMemoToken(memo.deleteCategory(token)))
}
