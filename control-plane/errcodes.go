package main

// Error codes the Console localises, paired with ERR_TEXT in
// console/src/core/api/client.ts. Change a string here and the Console's lookup misses and
// falls back to the developer message, so both sides must move together; the Agent's
// counterpart is workspace/agent/errcodes.go.
const (
	errCodeQuotaSessions = "quota_sessions"

	// A write that names another user than the one signed in (internal/writegate emits the literal).
	errCodeSignedInAsOther = "signed_in_as_other"

	// The owner's workspace is running but its session catalog could not be read
	// (catalogSyncAPIError). Distinct from workspace_not_running, which sends the owner to
	// start a workspace that is already up.
	errCodeCatalogSyncFailed = "catalog_sync_failed"
	// The same sync, refused because the catalog exceeds agentCatalogMaxBytes. Permanent
	// until sessions are deleted, so it must not share catalog_sync_failed's "try again".
	errCodeCatalogTooLarge = "catalog_too_large"

	// An irreversible admin action refused because its request could not be written to the
	// audit log first (store.BeginIrreversible). internal/tenantsrv emits the same literal.
	errCodeAuditUnavailable = "audit_unavailable"

	// A new default-tenant membership refused because its user key would share a
	// directory under the data root (store.ErrDataRootNameReserved / ...Taken).
	// internal/tenantsrv emits the same literals, and tenant_slug_reserved /
	// tenant_slug_conflict for the tenant side.
	errCodeUserKeyReserved = "user_key_reserved"
	errCodeUserKeyConflict = "user_key_conflict"

	// File editor API (docs/log/44 Phase 1). The CP validates the public envelope
	// before proxying and preserves the Agent's matching stable codes.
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

	// The engine admin panel and the model catalogue (ADR 0072). These were string
	// literals until the ingest shipped, which is exactly why they had no Japanese: the
	// check below only sees constants declared here, so a literal is a code nobody is
	// watching. 🔴 Measured on the dev deployment (2026-09-09): a mistyped filename
	// answered "the repository does not list flux1-dev.safetensor" — the developer
	// message, in English, on a Japanese screen.
	//
	// Every one of these carries the WHY in its message (which file, which host, which
	// engine), so the catalogue supplies the framing only and the panel reads them with
	// errDetail. A translation alone would replace the reason with a generality.
	errCodeEngineUnknown       = "engine_unknown"
	errCodeEngineModelUnknown  = "model_unknown"
	errCodeEngineBadBody       = "bad_body"
	errCodeEngineECSError      = "engine_ecs_error"
	errCodeEnginePublishFailed = "engine_publish_failed"
	errCodeEngineClassUnknown  = "engine_class_unknown"
	// The membership a borrowing token was asked for is not active, so the engine gateway would
	// refuse the token this route would hand out (ADR 0079 decision 3). DECLARED rather than left
	// a literal like admin_stats.go's siblings: this one is read by a super_admin on a screen that
	// may be Japanese, and an untranslated developer sentence there is the defect the note at the
	// top of this block records.
	errCodeMembershipInactive = "membership_inactive"
	// The catalogue of a BORROWED engine is the far administrator's document, so it is not
	// editable from this panel (ADR 0079 decision 7). Its own code rather than bad_body because
	// nothing about the request was malformed — it arrived at the wrong deployment, and the
	// message says which one to go to.
	errCodeEngineNotOurs = "engine_not_ours"
	// The model wants more VRAM than the chosen instance class declares, and the request did
	// not say it knew that (ADR 0074 decision 6). A REFUSAL TO GUESS, not a refusal: repeating
	// the call with confirm_vram succeeds, because quantisation and offloading are real and the
	// panel points rather than decides.
	errCodeEngineVramConfirm = "engine_vram_confirm"
	// The row's declared family names a workflow that reads files the row does not have (ADR
	// 0072 P2 欠落 10). Unlike the VRAM one this has no confirm: it is not a risk, it is
	// `comfyBuildGraph` refusing before it dials anything, so enabling would only put an id in
	// generate_image's list that every request bounces off.
	errCodeEngineFilesMissing = "engine_files_missing"
	// The row's checkpoint was read and carries no VAE tensors, and the row declares no `--vae`
	// file either (ADR 0072 follow-up). Like files_missing and unlike the VRAM gate it has no
	// confirm: `generate_image` has no VAE argument and the template has no other source of one,
	// so switching the row on offers a model whose every request dies inside ComfyUI after the
	// checkpoint switch.
	errCodeEngineVaeMissing = "engine_vae_missing"
	// There is no model page behind this row to read a name and an example image off (ADR 0088):
	// nothing was recorded about where it came from, or what was recorded is a plain URL, which
	// addresses the weights themselves. Its own code because the answer is neither a mistake nor
	// something pressing again fixes — the row simply has no upstream, which is the normal state
	// of a seeded row and of one an operator registered from the bucket by hand.
	errCodeEngineNoSource = "engine_no_source"
	// The discovery button (ADR 0082 decisions 6 and 7): reading what an external ComfyUI's own
	// checkpoint/LoRA/VAE folders hold. Two codes because the two refusals send the reader to
	// opposite places — `unsupported` is a row this button was never for (a borrowed mirror, a
	// managed row, a non-comfy provider) and nothing about the network changes that; `unreachable`
	// is the right kind of row answering "that machine did not answer this time", which pressing
	// the button again may fix.
	errCodeEngineDiscoverUnsupported = "engine_discover_unsupported"
	errCodeEngineDiscoverUnreachable = "engine_discover_unreachable"
	// The Civitai Red search source (internal/engineadmin/civitai_red.go). Two codes because the two refusals
	// are answered by different people: `off` is a search for a source this deployment does not
	// offer, which a granted tenant_admin can reach and whose answer is "not here"; `unavailable`
	// is an attempt to MOVE the switch on a deployment that has none, and the reader's next act
	// is on the stack rather than in the Console.
	errCodeEngineCivitaiRedOff         = "engine_civitai_red_off"
	errCodeEngineCivitaiRedUnavailable = "engine_civitai_red_unavailable"
	errCodeIngestBadSource             = "bad_source"
	errCodeIngestFileUnknown           = "file_unknown"
	errCodeIngestNoChecksum            = "no_checksum"
	errCodeIngestSourceUnreach         = "source_unreachable"
	errCodeIngestSourceForbid          = "source_forbidden"
	errCodeIngestSourceError           = "source_error"
	errCodeIngestStartFailed           = "ingest_start_failed"
	errCodeIngestUnavailable           = "ingest_unavailable"
	errCodeIngestNotAccepted           = "license_not_accepted"
	errCodeIngestGatedNoToken          = "gated_no_token"
	// The token DID reach the ingest task and Hugging Face still refused (403): that account
	// has not accepted this repository's terms. Measured on af-sandbox (ADR 0072 P5 実機検証):
	// one token, FLUX.1-dev through and SD3.5 Medium refused, and accepting on the model page
	// fixed it. A different act from registering a token, so a different code — the two share
	// the word "gated" and nothing else.
	errCodeIngestGatedNotAccepted = "gated_not_accepted"
	errCodeIngestIDExists         = "model_id_exists"
	// A Civitai download that failed with 403: a token reached the task and this deployment's
	// Civitai account still cannot have the file (an uploader-restricted asset, or an account
	// with no entitlement for it) — the same "the token arrived, the account cannot" shape as
	// `gated_not_accepted`, spelled differently because the fix is on Civitai's site, not
	// Hugging Face's.
	errCodeIngestCivitaiLogin = "civitai_login_required"
	// A Civitai download that failed with 401: no token reached the task, either because none
	// is registered or because it did not carry into the secret. The counterpart of
	// `gated_no_token`.
	errCodeIngestCivitaiNoToken = "civitai_gated_no_token"
	// Forgetting a row of the job history (ADR 0072 P4, the delete the table never had). Two
	// codes because the two refusals send the reader to opposite places: `ingest_job_unknown`
	// is the id — and also the answer a granted tenant_admin gets for another tenant's job,
	// which is why it must not be spelled "forbidden"; `ingest_job_live` is a job that is still
	// downloading, where the answer is to wait, because forgetting the row does not stop the
	// ECS task and the task still writes its catalogue row afterwards.
	errCodeIngestJobUnknown = "ingest_job_unknown"
	errCodeIngestJobLive    = "ingest_job_live"
	// The plan the form was looking at is not what taking this model in would do now (ADR 0085
	// decision 4). Its own code because it is the one refusal that is not a mistake: the bucket,
	// the licence or the size changed between the resolve and the press, the caller did nothing
	// wrong, and the answer carries the fresh plan beside the error for it to look at again.
	errCodeEnginePlanStale = "engine_plan_stale"

	// 揃える was asked to put a file in a role the row already fills (ADR 0085 decision 3). Its own
	// code and not `bad_body`, because it is the one refusal in that area that is a QUESTION: the
	// same request with `replace` succeeds, and the Console draws the refusal's `next` as that
	// button. Swapping a part changes what an enabled row loads at the next cold start, which is
	// not something a mis-click may do.
	errCodeEngineSlotFilled = "engine_slot_filled"

	// Registering the operator's Hugging Face token (ADR 0072 decision 6 as revised). The
	// write reaches two places — the sealed setting and the stack's secret — and they fail
	// for different reasons, so a single "could not save" would send the reader to the wrong
	// place: no secret means the stack predates P5, a refused write means IAM.
	errCodeHfTokenUnsupported = "hf_token_unsupported"
	errCodeHfTokenEmpty       = "hf_token_empty"
	errCodeHfTokenStoreFailed = "hf_token_store_failed"
	errCodeHfTokenPutFailed   = "hf_token_put_failed"

	// Registering the operator's Civitai token, the same shape as the Hugging Face token above
	// and for the same reason: the write reaches a sealed setting and the stack's secret.
	errCodeCivitaiTokenUnsupported = "civitai_token_unsupported"
	errCodeCivitaiTokenEmpty       = "civitai_token_empty"
	errCodeCivitaiTokenStoreFailed = "civitai_token_store_failed"
	errCodeCivitaiTokenPutFailed   = "civitai_token_put_failed"

	// The LAN ComfyUI's URL and key entered from the admin panel (#957). A managed table row
	// holding the role is its own code because the remedy is the stack, not the form.
	errCodeEngineComfyURLInvalid     = "engine_comfy_url_invalid"
	errCodeEngineComfyURLCredentials = "engine_comfy_url_credentials"
	errCodeEngineComfyManaged        = "engine_comfy_managed"
	errCodeEngineComfyUnsupported    = "engine_comfy_unsupported"
	errCodeEngineComfyStoreFailed    = "engine_comfy_store_failed"

	// A member's Recreate or Clean home on a deployment whose runtime cannot reach the
	// workspace home (internal/runtime/home_wipe.go). Its own code because the answer is
	// "not on this deployment": nothing was stopped, pressing again changes nothing, and the
	// Console hides both buttons there, so a stale page is the usual way to meet it.
	errCodeHomeWipeUnsupported = "home_wipe_unsupported"
	// The same request while a Start of that workspace is still converging in the
	// background (ecs-ec2). Nothing was stopped; pressing again once it has started works.
	errCodeHomeWipeWhileStarting = "home_wipe_while_starting"
	// A start, a Recreate, a Clean home or a Destroy while a task operating on the same
	// home is still running (ecs, internal/runtime/runtime_ecs_home_task.go). Nothing was
	// stopped; it is over in minutes.
	errCodeHomeOperationInProgress = "home_operation_in_progress"

	// Internal-git repository management refused by role. Create needs a role that
	// may push; delete and rename also need to be the repository's creator or a
	// tenant_admin, because deleting takes the bare and its LFS objects with it.
	errCodeGitRepoCreateForbidden = "git_repo_create_forbidden"
	errCodeGitRepoManageForbidden = "git_repo_manage_forbidden"
	// The internal git feature is refused because AF_DATA_DURABLE_REQUIRED is set and the
	// data root is not durable storage (data_durable.go). Always a 503.
	errCodeGitDataNotDurable = "git_data_not_durable"

	// The member inbox (ADR 0111, inbox.go). An unknown, removed or other-tenant recipient
	// is one code with one message, so the answer tells nobody who exists. A recipient who
	// does not accept from the sender has its own code and is named, because the roster
	// already shows who is a member (docs/log/130 §130.8 item 1).
	errCodeInboxInvalidRecipient  = "inbox_invalid_recipient"
	errCodeInboxNotAccepting      = "inbox_recipient_not_accepting"
	errCodeInboxTooManyRecipients = "inbox_too_many_recipients"
	errCodeInboxBodyTooLarge      = "inbox_body_too_large"
	errCodeInboxRateLimited       = "inbox_rate_limited"
	errCodeInboxPendingLimit      = "inbox_pending_limit"
	errCodeInboxBadRequest        = "inbox_bad_request"
	errCodeInboxStateConflict     = "inbox_state_conflict"
	errCodeInboxNotFound          = "inbox_not_found"
	errCodeInboxLaunchBusy        = "inbox_launch_in_progress"
	// A launch from a request asked the Agent and the CP cannot tell whether a session came
	// of it. It is never asked again under a new key (that could make a second session):
	// the assignee checks their sessions, and handing the request back clears it.
	errCodeInboxLaunchUnknown = "inbox_launch_unknown"
	// Attachments (ADR 0111 decisions 4 and 5). A repository that does not reduce to a
	// canonical host/owner/repo is refused rather than passed through; only a session's owner
	// can share it by attaching, and only with every recipient and the scope confirmed.
	errCodeInboxAttachmentInvalid = "inbox_attachment_invalid"
	errCodeInboxRepoInvalid       = "inbox_repo_invalid"
	errCodeInboxShareNotOwner     = "inbox_share_not_owner"
	errCodeInboxShareUnconfirmed  = "inbox_share_unconfirmed"
	// A memo taken in from the inbox is flushed on its own, never in one message with other
	// memos (ADR 0111 decision 3).
	errCodeMemoOriginAlone = "memo_origin_alone"

	// Memo queues (ADR 0137): the rules of a queue category and the refusals of a fire.
	// internal/memosrv emits these and declares them again; the codes stay here for the catalogue
	// test.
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

	// Route policy administration (ADR 0138). internal/routepolicysrv emits the same literals;
	// declaring them here is what puts them in TestCPEmittedErrCodesHaveConsoleCatalogEntry's
	// view, which only looks for the values declared in this file.
	errCodeInvalidRoutePolicy               = "invalid_route_policy"
	errCodeRoutePolicyExceedsCeiling        = "route_policy_exceeds_ceiling"
	errCodeRoutePolicyEndpointNotApprovable = "route_policy_endpoint_not_approvable"
	errCodeRoutePolicyStale                 = "route_policy_stale"

	// The MCP catalog (ADR 0150). internal/mcpcatalogsrv emits the same literals; declared
	// here for the same reason as the route policy codes above.
	errCodeMCPCatalogOff                 = "mcp_catalog_off"
	errCodeMCPCatalogQueryInvalid        = "mcp_catalog_query_invalid"
	errCodeMCPCatalogBusy                = "mcp_catalog_busy"
	errCodeMCPCatalogRegistryUnavailable = "mcp_catalog_registry_unavailable"
	errCodeMCPCatalogPolicyInvalid       = "mcp_catalog_policy_invalid"
	errCodeMCPCatalogRefused             = "mcp_catalog_refused"
	errCodeMCPCatalogRemoteUnusable      = "mcp_catalog_remote_unusable"
	errCodeMCPCatalogWarning             = "mcp_catalog_warning"
	errCodeMCPCatalogPolicy              = "mcp_catalog_policy"
	errCodeMCPCatalogHeadersInvalid      = "mcp_catalog_headers_invalid"
	errCodeMCPCatalogOriginUnavailable   = "mcp_catalog_origin_unavailable"
	errCodeMCPCatalogVerdictURL          = "mcp_catalog_verdict_url"
	errCodeMCPCatalogFeaturedMoved       = "mcp_catalog_featured_moved"
	errCodeMCPCatalogFeaturedNone        = "mcp_catalog_featured_none"
	errCodeMCPCatalogFeaturedOff         = "mcp_catalog_featured_off"
	// The tenant distribution of a catalog entry (internal/mcpcatalogsrv distribute.go,
	// internal/mcpsrv mcp_catalog_def.go).
	errCodeMCPCatalogConfirm       = "mcp_catalog_confirm"
	errCodeMCPCatalogRemoteHeaders = "mcp_catalog_remote_headers"
	errCodeMCPCatalogNoWorkspace   = "mcp_catalog_no_workspace"
	errCodeMCPCatalogAdoptOther    = "mcp_catalog_adopt_other"
	errCodeMCPCatalogAdoptClient   = "mcp_catalog_adopt_client"
	errCodeMCPCatalogAdoptHeaders  = "mcp_catalog_adopt_headers"
	// The tenant issuer confirmation (internal/mcpcatalogsrv issuer_confirm.go).
	errCodeMCPCatalogNotPinnedOAuth  = "mcp_catalog_not_pinned_oauth"
	errCodeMCPCatalogIssuerUnchanged = "mcp_catalog_issuer_unchanged"
	errCodeMCPCatalogIssuerStale     = "mcp_catalog_issuer_stale"
)
