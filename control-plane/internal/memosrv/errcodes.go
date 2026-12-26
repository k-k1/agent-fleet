package memosrv

// Wire codes of the memo family. Each is declared in control-plane/errcodes.go too, which is what
// puts it under the test that holds the codes against the Console's catalogue.
const (
	errCodeQuotaSessions = "quota_sessions"
	// A memo taken in from the inbox is flushed on its own, never in one message with other
	// memos (ADR 0111 decision 3).
	errCodeMemoOriginAlone = "memo_origin_alone"

	// The rules of a queue category and the refusals of a fire (ADR 0137).
	errCodeMemoLocked              = "memo_locked"
	errCodeMemoSending             = "memo_sending"
	errCodeMemoInQueue             = "memo_in_queue"
	errCodeMemoQueueCategory       = "memo_queue_category"
	errCodeMemoInboxInQueue        = "memo_inbox_in_queue"
	errCodeMemoReleaseStale        = "memo_release_stale"
	errCodeMemoTooLarge            = "memo_too_large"
	errCodeMemoEnvelope            = "memo_envelope"
	errCodeMemoRateLimited         = "memo_rate_limited"
	errCodeMemoQueueNoInstruction  = "memo_queue_no_instruction"
	errCodeMemoQueueBadSettings    = "memo_queue_bad_settings"
	errCodeMemoQueuesDisabled      = "memo_queues_disabled"
	errCodeMemoQueueNothingPending = "memo_queue_nothing_pending"
	errCodeMemoQueueNoSlot         = "memo_queue_no_slot"
	errCodeMemoQueueMemberLimit    = "memo_queue_member_limit"
	errCodeMemoQueueBadRepo        = "memo_queue_bad_repo"
	errCodeMemoQueueItemInvalid    = "memo_queue_item_invalid"
	errCodeMemoQueueMemoNotReady   = "memo_queue_memo_not_ready"
	errCodeMemoRefInvalid          = "memo_ref_invalid"
	errCodeMemoRefDuplicate        = "memo_ref_duplicate"
	errCodeMemoAfterInvalid        = "memo_after_invalid"
	errCodeMemoStartAfterInvalid   = "memo_start_after_invalid"
	errCodeMemoRecipeInvalid       = "memo_recipe_invalid"
	errCodeMemoModelUnavailable    = "memo_model_unavailable"
	errCodeMemoRunNextInvalid      = "memo_run_next_invalid"
	errCodeMemoTidyNotUndoable     = "memo_tidy_not_undoable"
	errCodeMemoTidyStale           = "memo_tidy_stale"
	errCodeMemoTidyInvalid         = "memo_tidy_invalid"
	errCodeMemoTidyBusy            = "memo_tidy_busy"
	// The revision a settings PUT carries (#4920).
	errCodeMemoQueueSettingsStale    = "memo_queue_settings_stale"
	errCodeMemoQueueRevisionRequired = "memo_queue_revision_required"
	// Repository settings of a queue (#4881).
	errCodeMemoQueueNoRepo         = "memo_queue_no_repo"
	errCodeMemoQueueRepoUnreadable = "memo_queue_repo_unreadable"
	errCodeMemoQueueRepoStale      = "memo_queue_repo_stale"
	errCodeMemoQueueRepoExportName = "memo_queue_repo_export_name"
	errCodeMemoQueueRepoExportSize = "memo_queue_repo_export_size"
)
