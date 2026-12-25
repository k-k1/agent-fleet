package main

// Error codes the Console localizes into Japanese; the counterpart is ERR_TEXT in
// console/src/core/api/client.ts (docs/log/23 P0-3). Change a string here and the Console's
// text lookup fails and falls back to the developer message — always change both sides
// together. The CP-side counterpart is control-plane/errcodes.go (quota_sessions).
const (
	// File editor API (docs/log/44 Phase 1). Keep these synchronized with the CP
	// proxy constants and Console err.<code> catalogs.
	errCodeFSBadPath            = "bad_path"
	errCodeFSSymlinkNotAllowed  = "symlink_not_allowed"
	errCodeFSBadRequest         = "bad_request"
	errCodeFSUnsupportedMedia   = "unsupported_media_type"
	errCodeFSDenied             = "denied"
	errCodeFSNotFile            = "not_file"
	errCodeFSRevisionConflict   = "revision_conflict"
	errCodeFSTooLarge           = "too_large"
	errCodeFSBinaryNotSupported = "binary_not_supported"
	errCodeFSUnsupportedNewline = "unsupported_newline"
	errCodeFSReadFailed         = "read_failed"
	errCodeFSWriteFailed        = "write_failed"
	errCodeFSWriteStateUnknown  = "write_state_unknown"
	// Folder zip download (internal/fsx/fs_zip.go, ADR 0111). zip_too_large rides 413 and says which limit
	// in its message; changed_during_zip rides 409 ("try again").
	errCodeZipTooLarge = "zip_too_large"
	errCodeZipBusy     = "zip_busy"
	errCodeZipUnsafe   = "unsafe_name"
	errCodeZipChanged  = "changed_during_zip"
	errCodeZipNoSpace  = "zip_no_space"
	errCodeZipNotDir   = "zip_not_dir"
	// Sent only when the client already abandoned the request (timeout /
	// disconnect observed at mutex acquisition), so no live client ever renders
	// it — deliberately absent from the Console i18n catalogs.
	errCodeFSWriteCancelled = "write_cancelled"

	errCodeSessionsRunning       = "sessions_running"
	errCodeSessionsRunningDelete = "sessions_running_delete"
	// A working-copy delete that named the running sessions to stop (?stop=, #5639) was refused for
	// another one running or starting there. Not the code above: the Console reads that one, from
	// an Agent that does not know ?stop=, as the sign to stop the sessions itself (DeleteCopyModal).
	errCodeSessionsRunningUnlisted = "sessions_running_unlisted"
	// A working-copy delete would settle a session its ?expect= list (what the confirm dialog showed)
	// did not name, e.g. one that came to live there through a link since the dialog opened.
	errCodeWorkingCopySessionsChanged = "working_copy_sessions_changed"
	// A branch git can only hold in one working copy at a time was requested for a
	// second one (checkout or worktree launch). The payload carries `worktree` — the
	// occupying copy's folder — so the Console can offer to open it; the localized
	// err.branch_in_use text is the fallback for callers that only toast errText.
	errCodeBranchInUse          = "branch_in_use"
	errCodeWorktreeDirty        = "worktree_dirty"
	errCodeWorktreeRemoveFailed = "worktree_remove_failed"
	errCodeHasWorktrees         = "has_worktrees"
	// Deletion lock (docs/log/45): the target itself is locked, or a deletion was refused
	// because it would have taken locked sessions down with it.
	errCodeLocked         = "locked"
	errCodeLockedSessions = "locked_sessions"
	// Deleting a working copy moves its shell / ssm sessions to the trash first (ADR 0101); if
	// one cannot be (a full disk), the working copy is left as it is and this is the answer.
	errCodeSessionsTrashFailed = "sessions_trash_failed"
	// A working-copy delete asked to stop the running sessions it names (?stop=) could not stop
	// one, and removed nothing (#5639).
	errCodeSessionsStopFailed = "sessions_stop_failed"
	// A working-copy delete that cannot tell which sessions live in the folder (a meta it cannot
	// read, tmux not answering) removes nothing (#5122).
	errCodeSessionsUnobservable = "sessions_unobservable"
	// Deleting a worktree records it in the trash first (commit pinned, uncommitted work
	// snapshotted — issue #1042); when that cannot be done, the worktree is left as it is.
	errCodeWorktreeArchiveFailed = "worktree_archive_failed"
	// The worktree holds a repository git does not track (a clone inside it), whose contents
	// the trash cannot keep, so the delete is refused rather than losing them silently.
	errCodeWorktreeNestedRepo = "worktree_nested_repo"
	// Recreating a deleted worktree at its original path (worktree_recreate.go): the path is
	// taken, no parent working copy is left to add it to, the candidate the client chose no
	// longer resolves, or git refused the add.
	errCodeRecreatePathExists    = "recreate_path_exists"
	errCodeRecreateParentMissing = "recreate_parent_missing"
	errCodeRecreateStale         = "recreate_stale"
	errCodeRecreateFailed        = "recreate_failed"
	// The chosen way back can only be taken on a new branch: the branch has moved since the
	// delete, or HEAD was detached (issue #1042).
	errCodeRecreateNeedsNewBranch = "recreate_needs_new_branch"
	// A fast-forward failed on an index.lock no running git holds (gitx/index_lock.go). The
	// payload carries `lock`, its path; the Console offers to remove it and retry.
	errCodeIndexLockStale = "git_index_lock_stale"
)

// Stable codes for the user-facing errors (docs/log/28 P3). The backend message is a
// language-neutral English developer fallback; the displayed text is resolved by the
// Console's "err.<code>" catalogs (console/src/lib/i18n/locales). Each code is unique per
// meaning — when adding or renaming one, always add "err.<code>" to both language catalogs
// (ja.ts / en.ts) as well.
const (
	// Assistant chat (chat_handlers.go)
	errCodeChatAssistantNotFound  = "chat_assistant_not_found"
	errCodeChatAgentUnsupported   = "chat_agent_unsupported"
	errCodeChatPromptEmpty        = "chat_prompt_empty"
	errCodeChatTitleEmpty         = "chat_title_empty"
	errCodeChatMessageEmpty       = "chat_message_empty"
	errCodeChatConversationNotFnd = "chat_conversation_not_found"
	errCodeChatNothingToCompact   = "chat_nothing_to_compact"

	// Connection settings (connections.go)
	errCodeConnAPIKeyRequired     = "conn_api_key_required"
	errCodeConnGrafanaFields      = "conn_grafana_fields_required"
	errCodeConnURLScheme          = "conn_url_scheme"
	errCodeConnAWSProfileRequired = "conn_aws_profile_required"
	errCodeConnSSORegionMissing   = "conn_sso_region_missing"
	errCodeConnZabbixFields       = "conn_zabbix_fields_required"
	errCodeConnZabbixHTTPS        = "conn_zabbix_https"
	// One of several Grafana / CloudWatch / AWS connections (connections_ops_entries.go, #5778)
	errCodeConnOpsNotFound      = "conn_ops_not_found"
	errCodeConnOpsLabelInvalid  = "conn_ops_label_invalid"
	errCodeConnOpsLabelTaken    = "conn_ops_label_taken"
	errCodeConnOpsLabelRequired = "conn_ops_label_required"

	// Jira connections (connections_jira.go, docs/log/80 P1)
	errCodeConnJiraFields   = "conn_jira_fields_required"
	errCodeConnJiraRejected = "conn_jira_rejected"

	// llama.cpp member connection (connections.go, docs/log/107)
	errCodeConnLcppURLRequired = "conn_lcpp_url_required"
	errCodeConnCustomAPIFields = "conn_custom_api_fields"

	// Chat bridge connections (connections.go, docs/log/37 P1)
	errCodeConnDiscordTokenRequired = "conn_discord_token_required"
	errCodeConnDiscordDestRequired  = "conn_discord_destination_required"
	errCodeConnDiscordDestInvalid   = "conn_discord_destination_invalid"
	errCodeConnDiscordTokenInvalid  = "conn_discord_token_invalid"

	// Slack chat bridge connections (connections_slack.go, docs/log/37 Slack follow-up)
	errCodeConnSlackTokenRequired    = "conn_slack_token_required"
	errCodeConnSlackDestRequired     = "conn_slack_destination_required"
	errCodeConnSlackDestInvalid      = "conn_slack_destination_invalid"
	errCodeConnSlackTokenInvalid     = "conn_slack_token_invalid"
	errCodeConnSlackAppTokenRequired = "conn_slack_app_token_required"

	// Assistant CRUD (assistants.go)
	errCodeAssistantNotFound      = "assistant_not_found"
	errCodeAssistantBuiltinEdit   = "assistant_builtin_readonly_edit"
	errCodeAssistantBuiltinDelete = "assistant_builtin_readonly_delete"
	// Create/update validation (applyInput). integration_unsupported also carries the
	// rejected id in an `integration` field.
	errCodeAssistantNameRequired           = "assistant_name_required"
	errCodeAssistantAgentUnsupported       = "assistant_agent_unsupported"
	errCodeAssistantToolsUnsupported       = "assistant_tools_unsupported"
	errCodeAssistantIntegrationUnsupported = "assistant_integration_unsupported"

	// Image paste (session_paste.go)
	errCodePasteTooLarge         = "paste_too_large"
	errCodePasteUnsupportedKind  = "paste_unsupported_kind"
	errCodePasteUnsupportedAgent = "paste_unsupported_agent"

	// Session fork (session_handlers.go)
	errCodeForkUnsupportedKind = "fork_unsupported_kind"
	errCodeForkMissingDir      = "fork_missing_dir"
	// Forking at a message (docs/log/55). The boundary that stops a point fork quietly
	// degrading into a fork of the whole conversation. Split in two because the meanings
	// differ: unsupported means this kind or launch method has no point-fork feature at all
	// (so the affordance should never have been offered), bad_anchor means the feature
	// exists but this fork point cannot be used (not in the conversation, a subagent
	// message, or a stale mirror).
	errCodeForkAtUnsupported = "fork_at_unsupported"
	errCodeForkBadAnchor     = "fork_bad_anchor"

	// AI title suggestion (session_title.go)
	// generation_failed is deliberately left out of the catalogs so it can keep its detail
	// (the CLI/auth reason): it stays a literal code and shows the English developer
	// message (see session_title.go).
	errCodeTitleFeatureDisabled = "title_feature_disabled"
	errCodeTitleNoContent       = "title_no_content"

	// Mirror translation (session_translate.go, docs/log/97). too_long names the answer, not
	// the request body: the reader pressed a button on one specific reply, and "this one is too
	// long" is the only wording that tells them which. generation_failed is shared with the
	// suggestions above and stays out of the catalogs for the same reason (it carries detail).
	errCodeTranslateDisabled = "translate_disabled"
	errCodeTranslateEmpty    = "translate_empty"
	errCodeTranslateTooLong  = "translate_too_long"

	// Agent memory versioning (memory_handlers.go, docs/log/39 / ADR 0022)
	errCodeMemoryBadRequest     = "memory_bad_request"
	errCodeMemoryBadRev         = "memory_bad_rev"
	errCodeMemoryBadPath        = "memory_bad_path"
	errCodeMemoryNoSnapshots    = "memory_no_snapshots"
	errCodeMemorySnapshotFailed = "memory_snapshot_failed"
	errCodeMemoryDiffFailed     = "memory_diff_failed"
	errCodeMemoryBadScope       = "memory_bad_scope"
	errCodeMemoryRestoreFailed  = "memory_restore_failed"
	// P3 (export / import: memory_export.go / memory_import.go)
	errCodeMemoryExportFailed   = "memory_export_failed"
	errCodeMemoryImportFailed   = "memory_import_failed"
	errCodeMemoryBadImport      = "memory_bad_import"
	errCodeMemorySecretDetected = "memory_secret_detected"
	errCodeMemoryTooLarge       = "memory_too_large"
	// AF-owned agent memory (agent_memory.go, ADR 0108)
	errCodeMemoryNotFound  = "memory_not_found"
	errCodeMemoryConflict  = "memory_conflict"
	errCodeMemoryNoProject = "memory_no_project"
	errCodeMemoryDisabled  = "memory_disabled"

	// The reason for failing to wake the managed runtime (the shared daemon) that waiting
	// will not fix. Its only content: the daemon was not started because the CLI is not
	// logged in or connected. Kept apart from runtime_failed (a transient failure, 502)
	// because both the Console's wording and isTransientErr turn on whether waiting helps.
	// Used by internal/sessionx/runtime_err.go; the value is passed in by session_wiring.go
	// through sessionx.Deps — do not redefine it inside sessionx (see the note in deps.go).
	errCodeAgentNotConnected = "agent_not_connected"

	// The agent CLI found on PATH is a version af refuses (opencode 1.x). Permanent, so 409 and
	// not runtime_failed; the Console renders it from its catalogue because the Agent does not
	// know the member's language. Used by internal/sessionx/runtime_err.go, wired through
	// sessionx.Deps like errCodeAgentNotConnected.
	errCodeAgentUnsupportedVersion = "agent_unsupported_version"
)
