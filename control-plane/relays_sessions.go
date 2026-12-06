package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// sessionRelays are the session operations the Agent answers: lifecycle, cleanup, drive I/O,
// transcripts, and the cloud CLI logins af-aws-exec and af-gcloud-exec start from a session.
// Deleting a session (to the trash, ADR 0101) is audited under both of its routes: /stop is its
// old name, and moving the Console to DELETE must not drop it from the log.
var sessionRelays = []agentRelay{
	{route: "GET /api/sessions/{name}/move/preview"},
	// The move's follow-ups (ADR 0115 decisions 1, 11.4 and 11.6) are audited as
	// session.move.<step>; the preview is a read.
	{route: "POST /api/sessions/{name}/move/cancel", audit: auditByName("session.move.cancel")},
	{route: "POST /api/sessions/{name}/move/reopen", audit: auditByName("session.move.reopen")},
	{route: "POST /api/sessions/{name}/move/deliver", audit: auditByName("session.move.deliver")},
	// Switching a stopped subscription session to a metered route (ADR 0128 decision 10): the
	// preview is a read, the switch spends on another bill and is audited.
	{route: "GET /api/sessions/{name}/route-switch"},
	{route: "POST /api/sessions/{name}/route-switch", audit: auditByName("session.route_switch")},
	{route: "POST /api/sessions/{name}/stop", audit: auditByName("session.delete")},
	{route: "POST /api/sessions/{name}/halt"},
	{route: "POST /api/sessions/{name}/recreate", audit: auditByName("session.recreate")},
	{route: "GET /api/sessions/archived"},
	{route: "POST /api/sessions/{name}/archive", audit: auditByName("session.archive")},
	// Bulk archive of the sessions a member confirmed, each only while still stopped (#5354).
	// Audited only when something was archived, with the archived names as the target.
	{route: "POST /api/sessions/archive-stopped", audit: auditAs("session.archive_stopped", nil), auditIf: archivedAnyStopped, auditAnswer: archivedStoppedAudit},
	{route: "POST /api/sessions/{name}/restore", audit: auditByName("session.restore")},
	// Cleanup (docs/log/32): survey, per-session usage, delete-with-reclaim, and the gz
	// safety-net archive (list/restore/purge). Proxied verbatim; also used by the MCP
	// cleanup tools, which reach the Agent directly via the resolved runtime.
	{route: "GET /api/sessions/usage"},
	// Per-feature usage time series (docs/log/46 P3 / ADR0029) — relayed verbatim; the
	// Agent has already aggregated it.
	{route: "GET /api/usage/series"},
	// The member's own MCP tool-call counts and detail log (ADR 0149 decision 3): answered by
	// the Agent and relayed verbatim to the workspace's owner. Never stored, its body never
	// logged, and no admin API reaches it: tool and session names stay the member's.
	{route: "GET /api/usage/mcp-calls"},
	{route: "GET /api/usage/mcp-calls/{date}"},
	// Past-session search (ADR 0110): the full-text index lives in the workspace, so the
	// Console's search box reaches it through the relay like every other workspace read.
	{route: "GET /api/session-search"},
	{route: "GET /api/session-search/turns"},
	{route: "GET /api/sessions/cleanup"},
	// Fleet session graph (ADR 0096): lanes = sessions, x = time. Proxied verbatim like
	// the other GETs above; the Agent has already assembled the page.
	{route: "GET /api/fleet-graph"},
	{route: "DELETE /api/sessions/{name}", audit: auditByName("session.delete")},
	{route: "POST /api/sessions/{name}/lock", audit: auditByName("session.lock")}, // deletion lock (docs/log/45)
	{route: "GET /api/cleanup/archives"},
	{route: "POST /api/cleanup/archives/{id}/restore", audit: auditArchiveByID("cleanup.archive.restore")},
	{route: "DELETE /api/cleanup/archives/{id}", audit: auditArchiveByID("cleanup.archive.purge")},
	{route: "DELETE /api/cleanup/archives", audit: auditArchivePurgeOld}, // ?older_than_days=N (ADR 0101 decision 6)
	{route: "GET /api/cleanup/usage"},
	{route: "DELETE /api/cleanup/cache/{feature}"},
	{route: "GET /api/cleanup/tool-caches"},
	{route: "DELETE /api/cleanup/tool-caches/{name}"},
	{route: "GET /api/cleanup/home"},
	{route: "POST /api/cleanup/home/measure"}, // starts a read-only walk (#3083)
	// Drop regenerable build output from a dormant worktree (#3202). Irreversible, so audited;
	// the survey GET and ?dry_run=1 change nothing, so a call is audited only when its answer lists removed directories.
	{route: "GET /api/cleanup/worktree-output"},
	{route: "POST /api/cleanup/worktree-output", audit: auditAs("cleanup.worktree_output", query("worktree")), auditIf: removedAny},
	{route: "GET /api/cleanup/leftovers"},
	{route: "DELETE /api/cleanup/leftovers/{kind}"},
	// Per-folder, age-based removal of unmarked ~/.af-work folders (#3881). Audited only when
	// the answer lists a removed folder; the survey GET changes nothing.
	{route: "GET /api/cleanup/af-work"},
	{route: "POST /api/cleanup/af-work", audit: auditAs("cleanup.af_work", nil), auditIf: removedAny},
	// Programmatic drive I/O (docs/0006 P3-6 E) — proxied to the Agent. Also used
	// by the MCP tools, which call the Agent directly via the resolved runtime.
	{route: "POST /api/sessions/{name}/input"},
	// Drop a peer message queued behind the user's answer (#1031).
	{route: "DELETE /api/sessions/{name}/pending-peer/{id}"},
	// End one of the session's watches from the mirror's watches panel (#3947). Steering, like
	// the shell stop beside it: the owner is the path's session, so one session cannot end
	// another's watch.
	{route: "DELETE /api/sessions/{name}/watches/{id}"},
	// Semantic turn ops + Interaction reply (docs/log/27 P1.5) — proxied verbatim.
	{route: "POST /api/sessions/{name}/turn"},
	{route: "POST /api/sessions/{name}/respond"},
	// Plan approval response (docs/log/30 / ExitPlanMode) — lets the Console's plan card
	// send a rejection plus feedback in one action. The Agent takes care of Escape,
	// waiting for the composer to come back, and the submission. Posting to /input while
	// the approval dialog is open feeds the text to the modal and turns Enter into an
	// approval, so this is the only route that delivers it safely.
	{route: "POST /api/sessions/{name}/plan-respond"},
	// Tool-permission answer (#3354): allow / always / deny by meaning. The Agent reads the
	// dialog's rows off the pane and presses the matching digit, because the rows differ per
	// prompt and keys aimed at fixed positions answered the wrong one.
	{route: "POST /api/sessions/{name}/permission-respond"},
	// Where that pending plan lives on disk — read by the plan card's "review in another
	// session" launch, which puts the path (never the 12-36 KB body) in the reviewer's
	// first prompt.
	{route: "GET /api/sessions/{name}/plan-file"},
	// Keep-awake pin (docs/log/75) — shields the session and the Workspace from idle
	// auto-stop for a bounded time.
	{route: "POST /api/sessions/{name}/keep-awake"},
	// Work item links (#3134, #3166): the item details' Remove button. The Agent validates the
	// key and refuses to drop the launch item.
	{route: "POST /api/sessions/{name}/links"},
	// Stop-after-turn arm (docs/log/85) — fold this session away once the turn it is
	// running ends. The pin's mirror image, and proxied the same way.
	{route: "POST /api/sessions/{name}/stop-after-turn"},
	// Stop one background shell the session left running (#3279), from the mirror's
	// background panel. Steering, like halt: out of the audit scope by decision (#2883).
	{route: "POST /api/sessions/{name}/background-stop"},
	// Spend budget (#1054) — set the cap, and read the spend against it (with the
	// session's create_session children beside it). The Agent enforces it; proxied verbatim.
	{route: "POST /api/sessions/{name}/spend-cap", audit: auditByName("session.spend_cap")},
	{route: "GET /api/sessions/{name}/spend"},
	// Read and live-update a managed session's ThreadSettings (docs/log/27 P2 §9.4-3) —
	// proxied verbatim.
	{route: "GET /api/sessions/{name}/settings"},
	{route: "POST /api/sessions/{name}/settings"},
	// Exclusive driver switch (docs/log/27 P3 §2: tui ⇄ managed) — proxied verbatim.
	{route: "POST /api/sessions/{name}/driver"},
	{route: "POST /api/sessions/{name}/paste-image"},
	{route: "GET /api/sessions/{name}/pasted/{file}"},
	{route: "GET /api/sessions/{name}/status"},
	{route: "GET /api/sessions/{name}/output"},
	// SSM login status polled by the New Session modal (docs/log/p3-ssm-session.md)
	// — surfaces the device-auth URL and the "ready" transition without attaching yet.
	{route: "GET /api/sessions/{name}/ssm-login"},
	// af-aws-exec's Console login (ADR 0102) and af-gcloud-exec's (ADR 0107 decision 3): the
	// presses, the cancels and the log-outs are audited (auditAWSLogin, gcpLoginAudit), the
	// polls and lists are reads. The presses are wrapped, at the end of this table.
	// Settings' "Recent runs" (ADR 0126 decision 2): af-aws-exec's run rows, a read. The
	// session mirror's rows come with /messages and need no route of their own.
	{route: "GET /api/aws-runs"},
	// "Confirm before use" (ADR 0126 decision 5): the pending requests are a read, the member's
	// answer is audited with the request id and the Console's profile and session hints.
	{route: "GET /api/aws-confirm"},
	{route: "POST /api/aws-confirm/{id}/approve", audit: auditAWSConfirm},
	{route: "POST /api/aws-confirm/{id}/deny", audit: auditAWSConfirm},
	{route: "GET /api/aws-login"},
	{route: "POST /api/aws-login/{id}/cancel", audit: auditAWSLogin},
	// The Settings row's "Log in" (#1028): an attempt without a request, and each row's state.
	{route: "GET /api/aws-login/profiles"},
	// "Log out" of one profile: a plain request, nothing lives on in the Agent's memory.
	{route: "POST /api/aws-login/profiles/{name}/logout", audit: auditAWSLogin},
	{route: "GET /api/gcp-login"},
	{route: "POST /api/gcp-login/{id}/cancel", audit: auditGCPLogin},
	{route: "GET /api/gcp-login/profiles"},
	// "Log out" of one profile: a plain request, as for AWS.
	{route: "POST /api/gcp-login/profiles/{name}/logout", audit: auditGCPLogin},
	// Structured transcript for the Console chat view (case-A).
	{route: "GET /api/sessions/{name}/messages"},
	{route: "GET /api/sessions/{name}/export"},
	{route: "GET /api/sessions/{name}/handoff-proposal"},
	{route: "POST /api/sessions/{name}/handoff-proposal"},
	{route: "DELETE /api/sessions/{name}/handoff-proposal"},
	// Transcript marks (docs/log/69 / ADR 0050) — the owner's Console route. The
	// recipient's route is in registerSessionShareRoutes, where the CP evaluates the ACL
	// and stamps the author.
	{route: "GET /api/sessions/{name}/marks"},
	{route: "POST /api/sessions/{name}/marks"},
	{route: "DELETE /api/sessions/{name}/marks"},
	// Auto session-title suggestion accept/dismiss (session_title.go, Agent-side).
	{route: "POST /api/sessions/{name}/title/accept"},
	{route: "POST /api/sessions/{name}/title/dismiss"},
	{route: "POST /api/sessions/{name}/title/suggest"},
	{route: "POST /api/sessions/{name}/title/set"},
	{route: "POST /api/sessions/{name}/suggest-branch"},  // LLM branch-name suggestion (this session's convo)
	{route: "POST /api/sessions/{name}/suggest-replies"}, // LLM reply suggestion v2 (this session's convo)
	{route: "GET /api/sessions/{name}/skills"},           // mirror skill picker (docs/log/50 / ADR0034)
	{route: "GET /api/sessions/{name}/committed"},        // changed-files bar's "committed" verdict (docs/log/68 P2)
	// Per-answer translation (docs/log/97) — the OWNER's route only, deliberately with no twin
	// in registerSessionShareRoutes: pressing it runs a model in the owner's Workspace and
	// spends the owner's tokens, so a recipient reading a shared session must not be able to
	// fire it. The shared view therefore shows the answer as it was written, and renders no
	// translate button at all (the absent-capability rule in transcript/capabilities.ts).
	{route: "POST /api/sessions/{name}/translate"},
	{route: "GET /api/sessions/{name}/translations"},
	{route: "POST /api/sessions/{name}/rename-branch", audit: auditByName("session.rename_branch")}, // worktree deferred-naming: git branch -m
	// Wrapped in routes.go: create, fork, move and start go through the CP's quota check, and the
	// login presses through restLoginFlow because the attempt lives only in the Agent's memory.
	{route: "POST /api/sessions", audit: auditAs("session.create", nil), wrapped: true},
	{route: "POST /api/sessions/{name}/fork", audit: auditByName("session.fork"), wrapped: true},
	{route: "POST /api/sessions/{name}/start", audit: auditSessionStart, wrapped: true},
	{route: "POST /api/sessions/{name}/move", audit: auditByName("session.move"), wrapped: true},
	{route: "POST /api/sessions/{name}/move/retry", audit: auditByName("session.move.retry"), wrapped: true},
	{route: "POST /api/aws-login/{id}/start", audit: auditAWSLogin, wrapped: true},
	{route: "POST /api/aws-login/profiles/{name}/start", audit: auditAWSLogin, wrapped: true},
	{route: "POST /api/gcp-login/{id}/start", audit: auditGCPLogin, wrapped: true},
	{route: "POST /api/gcp-login/profiles/{name}/start", audit: auditGCPLogin, wrapped: true},
	{route: "POST /api/gcp-login/profiles/{name}/attempts/{attempt}/code", audit: auditGCPLogin, wrapped: true},
}

// archiveStoppedAnswer is the part of the Agent's POST /sessions/archive-stopped answer the audit
// reads.
type archiveStoppedAnswer struct {
	Results []struct {
		Name    string `json:"name"`
		Outcome string `json:"outcome"`
	} `json:"results"`
	Archived int `json:"archived"`
	Skipped  int `json:"skipped"`
	Failed   int `json:"failed"`
}

// archivedAnyStopped holds the audit until the answer says at least one session was archived: a
// batch that skipped every session changed nothing.
func archivedAnyStopped(body []byte) bool {
	var out archiveStoppedAnswer
	return json.Unmarshal(body, &out) == nil && out.Archived > 0
}

// archivedStoppedAudit names the archived sessions (space-separated, each only in the session
// slug's shape) and carries the three counts as the detail.
func archivedStoppedAudit(body []byte) (target, detail string) {
	var out archiveStoppedAnswer
	if json.Unmarshal(body, &out) != nil {
		return "", "unknown"
	}
	var names []string
	for _, r := range out.Results {
		if r.Outcome == "archived" && auditSessionNameRe.MatchString(r.Name) {
			names = append(names, r.Name)
		}
	}
	return strings.Join(names, " "), fmt.Sprintf("archived=%d skipped=%d failed=%d", out.Archived, out.Skipped, out.Failed)
}
