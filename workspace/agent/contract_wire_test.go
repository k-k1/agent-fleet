package main

// contract_wire_test.go — typing the wire contracts (plan A, the golden relay), agent side.
//
// A copy of the same machinery as control-plane/contract_wire_test.go, because control-plane
// and workspace/agent are separate Go modules and cannot share a test helper (the same reason
// `wire_golden_test.go` / `routes_golden_test.go` exist on both sides). Fix one side and you
// must fix the other. The machinery itself is explained in the control-plane file's header.
//
// Three parts: (1) bind (Go field name <-> json key; catches two same-shaped types swapped)
//              (2) scan (pins the TS key set in a table: drift, and a scanner whose result
//                  depends on how the real file happens to be written)
//              (3) match (TS <-> Go, with exemptions whose lifetime is checked 4 ways)
// A broken scanner is caught by the synthetic-fixture control (TestTSInterfaceFieldsParser),
// not by (2): measured, a mutation that breaks the scanner leaves (2) green as long as the
// real TS writes one field per line. Details in the CP header.
//
// This reads outside the module (the Console's TS), so mutate locally with `go test -count=1`.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/browserx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudruns"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionsearch"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// agentContractFamilies lists the families on the workspace/agent side.
func agentContractFamilies() []contractFamily {
	return []contractFamily{
		// One chat message: the central type the Console's chat surface reads.
		{
			name:    "chatx.ChatMessage",
			goType:  reflect.TypeOf(chatx.ChatMessage{}),
			binding: chatMessageBinding,
			tsPath:  "../../console/src/types/chat.ts",
			tsName:  "ChatMessage",
			tsKeys: keySet("role", "content", "ts", "agent", "model", "steps", "session",
				"delivered", "notice_key", "notice_args", "report_kind", "report_reason", "source"),
			tsOnly: map[string]string{},
			goOnly: map[string]string{
				"instr": "[gap] chatx.ChatMessage emits it but the Console's ChatMessage does not declare it.",
			},
		},

		// One row of the branch list.
		// The only family where one TS type faces two Go types: the Console's `Branch` takes
		// the shape returned by both endpoints — local (gitx.BranchInfo) and remote
		// (gitx.remoteBranch) — in a single type. `default` exists only on the remote side.
		{
			name:    "gitx.BranchInfo",
			goType:  reflect.TypeOf(gitx.BranchInfo{}),
			binding: branchInfoBinding,
			tsPath:  "../../console/src/features/repos/BranchList.tsx",
			tsName:  "Branch",
			tsKeys:  keySet("name", "unix", "date", "subject", "default", "remote", "remote_name", "current", "worktree_path"),
			tsOnly: map[string]string{
				// Not a gap: the sibling `remoteBranch` (internal/gitx/git_remote.go:42)
				// emits `json:"default"`, and BranchList draws local and remote with the same
				// type. remoteBranch is unexported, so this family cannot reach it through
				// reflection; if a later check lands in internal/gitx, pin it there instead.
				"default": "not a gap: the sibling remoteBranch(internal/gitx/git_remote.go:42) emits json:\"default\". BranchList draws local and remote with the same TS type",
			},
			goOnly: map[string]string{},
		},

		// One past-session search hit (ADR 0110): the palette's conversations mode renders it,
		// and a renamed key leaves rows without a session to open.
		{
			name:    "sessionsearch.Hit",
			goType:  reflect.TypeOf(sessionsearch.Hit{}),
			binding: sessionSearchHitBinding,
			tsPath:  "../../console/src/features/keys/talkSearch.ts",
			tsName:  "SessionSearchHit",
			tsKeys:  keySet("session", "display", "kind", "repo", "space", "dir", "branch", "archived", "idx", "role", "ts", "snippet", "score"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// The cleanup safety net (archive).
		{
			name:    "cleanupManifest",
			goType:  reflect.TypeOf(cleanupManifest{}),
			binding: cleanupManifestBinding,
			tsPath:  "../../console/src/features/sessions/CleanupModal.tsx",
			tsName:  "CleanupArchive",
			tsKeys:  keySet("id", "at", "reason", "sessions", "branches", "worktree", "space", "bytes", "bytesPartial"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// Browser attachment state.
		{
			name:    "browserx.BrowserAttachmentResponse",
			goType:  reflect.TypeOf(browserx.BrowserAttachmentResponse{}),
			binding: browserAttachmentBinding,
			tsPath:  "../../console/src/features/browser/attachmentController.ts",
			tsName:  "BrowserAttachmentStatus",
			tsKeys:  keySet("id", "state", "title", "url", "expiresAt", "controlMode", "handoff"),
			tsOnly:  map[string]string{},
			goOnly: map[string]string{
				"openUrl": "[gap] the URL that opens the attachment. Not declared in the Console's BrowserAttachmentStatus.",
				"viewer":  "[gap] likewise.",
			},
		},

		// One af-aws-exec or af-gcloud-exec run (ADR 0126): the mirror's `cloudRuns` and the rows of GET /aws-runs.
		{
			name:    "cloudruns.Row",
			goType:  reflect.TypeOf(cloudruns.Row{}),
			binding: cloudRunRowBinding,
			tsPath:  "../../console/src/features/cloudruns/cloudRunsModel.ts",
			tsName:  "CloudRun",
			tsKeys: keySet("id", "provider", "session", "startedAt", "codexExecId", "endedAt", "profile", "account", "role", "region", "source",
				"program", "service", "operation", "approvedOutsideConsole", "refused", "signIn", "target", "identityFromSettings",
				"exit", "project", "principal", "impersonates"),
			tsOnly: map[string]string{},
			goOnly: map[string]string{},
		},

		// af-aws-exec's Console login (ADR 0102) with shared sign-ins (ADR 0125 decision 5): a
		// pending request, a profile's login state and a sign-in's, GET /aws-login and
		// GET /aws-login/profiles.
		{
			name:    "awsx.LoginRequestWire",
			goType:  reflect.TypeOf(awsx.LoginRequestWire{}),
			binding: loginRequestBinding,
			tsPath:  "../../console/src/features/awslogin/store.ts",
			tsName:  "AwsLoginRequest",
			tsKeys:  keySet("id", "profile", "label", "accountId", "roleName", "waiters", "firstAt", "lastAt", "deadline", "signIn", "profiles"),
			tsOnly: map[string]string{
				"deadline": "Intended: the store turns expiresInSec into a deadline on this browser's clock (deadlineFrom).",
			},
			goOnly: map[string]string{
				"expiresInSec": "Intended: read by the store and replaced with deadline, never kept as is.",
			},
		},
		{
			name:    "awsx.ProfileLoginStateWire",
			goType:  reflect.TypeOf(awsx.ProfileLoginStateWire{}),
			binding: profileLoginStateBinding,
			tsPath:  "../../console/src/features/awslogin/store.ts",
			tsName:  "AwsProfileState",
			tsKeys:  keySet("name", "label", "accountId", "roleName", "state", "source", "expiresAt", "expiring", "deadline", "signIn", "startUrl"),
			tsOnly: map[string]string{
				"deadline": "Intended: the store turns expiresInSec into a deadline on this browser's clock (deadlineFrom).",
			},
			goOnly: map[string]string{
				"expiresInSec": "Intended: read by the store and replaced with deadline, never kept as is.",
			},
		},
		{
			name:    "awsx.SignInStateWire",
			goType:  reflect.TypeOf(awsx.SignInStateWire{}),
			binding: signInStateBinding,
			tsPath:  "../../console/src/features/awslogin/store.ts",
			tsName:  "AwsSignInState",
			tsKeys:  keySet("name", "state", "expiresAt", "expiresInSec", "expiring", "profiles"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// A profile's logout, which signs out every member of its sign-in (ADR 0125 decision 5).
		{
			name:    "awsx.ProfileLogoutWire",
			goType:  reflect.TypeOf(awsx.ProfileLogoutWire{}),
			binding: profileLogoutBinding,
			tsPath:  "../../console/src/features/awslogin/store.ts",
			tsName:  "AwsLogoutWire",
			tsKeys:  keySet("revoked", "alreadyEnded", "noToken", "message", "profiles"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// A "confirm before use" request (ADR 0126 decision 5), GET /aws-confirm.
		{
			name:    "awsx.ConfirmRequestWire",
			goType:  reflect.TypeOf(awsx.ConfirmRequestWire{}),
			binding: confirmRequestBinding,
			tsPath:  "../../console/src/features/awsconfirm/store.ts",
			tsName:  "AwsConfirmRequest",
			tsKeys:  keySet("id", "session", "targets", "commands", "firstAt", "lastAt", "expiresInSec"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "awsx.ConfirmTargetWire",
			goType:  reflect.TypeOf(awsx.ConfirmTargetWire{}),
			binding: confirmTargetBinding,
			tsPath:  "../../console/src/features/awsconfirm/store.ts",
			tsName:  "AwsConfirmTarget",
			tsKeys:  keySet("profile", "label", "accountId", "roleName", "region", "source"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// A tool call the MCP relay holds for a person's confirmation (ADR 0146 decision 6),
		// GET /mcp-elicitations. The list's arguments go out as their text (mcpx), under the same key.
		{
			name:    "mcpreg.PendingElicitation",
			goType:  reflect.TypeOf(mcpreg.PendingElicitation{}),
			binding: pendingElicitationBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpElicitation",
			tsKeys: keySet("id", "serverId", "server", "serverLabel", "origin", "tool", "session", "sessionVerified", "arguments", "toolParams", "inputs", "post",
				"createdAt", "deadline", "expiresInMs"),
			tsOnly: map[string]string{
				"expiresInMs": "Intended: mcpx's pendingElicitationWire adds it at GET time, and the store turns it into a time on the browser's monotonic clock.",
			},
			goOnly: map[string]string{},
		},
		{
			name:    "mcpreg.HeldPost",
			goType:  reflect.TypeOf(mcpreg.HeldPost{}),
			binding: heldPostBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpHeldPost",
			tsKeys:  keySet("teamId", "channelId", "rootId", "team", "channel", "shared", "rootFrom", "rootSubject", "rootText", "account", "subject", "text", "html", "files", "chat", "repliesUntil"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "mcpreg.HeldChat",
			goType:  reflect.TypeOf(mcpreg.HeldChat{}),
			binding: heldChatBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpHeldChat",
			tsKeys:  keySet("topic", "people", "more", "outside"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "mcpreg.HeldFile",
			goType:  reflect.TypeOf(mcpreg.HeldFile{}),
			binding: heldFileBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpHeldFile",
			tsKeys:  keySet("name", "path", "size"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "mcpreg.ToolParam",
			goType:  reflect.TypeOf(mcpreg.ToolParam{}),
			binding: toolParamBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpElicitToolParam",
			tsKeys:  keySet("name", "title"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "mcpreg.ElicitInput",
			goType:  reflect.TypeOf(mcpreg.ElicitInput{}),
			binding: elicitInputBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpElicitInput",
			tsKeys:  keySet("key", "message", "fields"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "mcpreg.ElicitField",
			goType:  reflect.TypeOf(mcpreg.ElicitField{}),
			binding: elicitFieldBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpElicitField",
			tsKeys:  keySet("name", "title", "required", "options"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "mcpreg.ElicitOption",
			goType:  reflect.TypeOf(mcpreg.ElicitOption{}),
			binding: elicitOptionBinding,
			tsPath:  "../../console/src/features/mcpelicit/store.ts",
			tsName:  "McpElicitOption",
			tsKeys:  keySet("value", "label"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// One row of the AF memory change list (ADR 0108).
		// AST route: `agentMemChangeView` is an unexported type in internal/memoryx.
		{
			name:    "agentMemChangeView",
			goPath:  "internal/memoryx/agent_memory_changes.go",
			goName:  "agentMemChangeView",
			binding: agentMemChangeViewBinding,
			tsPath:  "../../console/src/features/settings/memory/memoryTypes.ts",
			tsName:  "MemoryChange",
			tsKeys: keySet("commit", "at", "op", "scope", "project", "name", "authorKind",
				"authorSession", "revertOf", "also", "reviewRun", "latest", "live", "revertible", "purgedBefore"),
			tsOnly: map[string]string{},
			goOnly: map[string]string{},
		},

		// Moving the memories of a project whose working copy is gone (#1984).
		{
			name:    "agentMemProjectRow",
			goPath:  "internal/memoryx/agent_memory_project_move.go",
			goName:  "agentMemProjectRow",
			binding: agentMemProjectRowBinding,
			tsPath:  "../../console/src/features/settings/memory/memoryTypes.ts",
			tsName:  "ProjectRow",
			tsKeys:  keySet("project", "count", "withheld", "orphaned", "live", "mergeInto"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "agentMemMoveItem",
			goPath:  "internal/memoryx/agent_memory_project_move.go",
			goName:  "agentMemMoveItem",
			binding: agentMemMoveItemBinding,
			tsPath:  "../../console/src/features/settings/memory/memoryTypes.ts",
			tsName:  "MoveItem",
			tsKeys:  keySet("name", "newName", "status", "description", "type", "revision"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "agentMemMovePreview",
			goPath:  "internal/memoryx/agent_memory_project_move.go",
			goName:  "agentMemMovePreview",
			binding: agentMemMovePreviewBinding,
			tsPath:  "../../console/src/features/settings/memory/memoryTypes.ts",
			tsName:  "MovePreview",
			tsKeys:  keySet("from", "to", "items", "counts", "withheld", "collision", "needsPolicy"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "agentMemMoveResultItem",
			goPath:  "internal/memoryx/agent_memory_project_move.go",
			goName:  "agentMemMoveResultItem",
			binding: agentMemMoveResultItemBinding,
			tsPath:  "../../console/src/features/settings/memory/memoryTypes.ts",
			tsName:  "MoveResultItem",
			tsKeys:  keySet("name", "newName", "result", "reason", "commit"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},

		// The preview of a memory import.
		// AST route: `memoryImportPreview` is an unexported type in internal/memoryx.
		{
			name:    "memoryImportPreview",
			goPath:  "internal/memoryx/memory_import.go",
			goName:  "memoryImportPreview",
			binding: memoryImportPreviewBinding,
			tsPath:  "../../console/src/features/settings/memory/memoryTypes.ts",
			tsName:  "ImportPreview",
			tsKeys: keySet("importId", "format", "head", "headTs", "snapshots", "kinds",
				"projects", "unavailable", "rejected", "secrets", "secretScanFailed"),
			tsOnly: map[string]string{},
			goOnly: map[string]string{
				"ref": "[gap] the ref the import came from. Not declared in the Console's ImportPreview.",
				// `secretScanFailed` needs no exemption any more: the reverse check on
				// exemption lifetime reports one that is no longer needed, so the table
				// shrinks the moment a gap is closed.
			},
		},

		// One browser page.
		// AST route: `browserPageResponse` is an unexported type in internal/browserx.
		{
			name:    "browserPageResponse",
			goPath:  "internal/browserx/browser_types.go",
			goName:  "browserPageResponse",
			binding: browserPageBinding,
			tsPath:  "../../console/src/features/browser/controller.ts",
			tsName:  "BrowserPageResult",
			tsKeys:  keySet("id", "port", "url", "state", "reason"),
			tsOnly:  map[string]string{},
			goOnly: map[string]string{
				"title": "[gap] the page title is returned but the Console's BrowserPageResult does not declare it.",
			},
		},

		// One transcript part: the smallest unit the mirror draws.
		{
			name:    "transcript.Part",
			goType:  reflect.TypeOf(transcript.Part{}),
			binding: transcriptPartBinding,
			tsPath:  "../../console/src/features/mirror/transcript/types.ts",
			tsName:  "Part",
			tsKeys: keySet("kind", "text", "tool", "info", "cause", "output", "prompt",
				"agentType", "status", "model", "file", "edits", "verb", "questions",
				"answer", "declined", "errored", "plan", "qid", "files", "caption", "stderr", "command", "codexExecId", "noShell"),
			tsOnly: map[string]string{
				"stderr": "[gap] the Console's Part declares it but transcript.Part never emits it. Whether the Console actually reads it has not been investigated.",
			},
			goOnly: map[string]string{},
		},

		// One transcript turn.
		{
			name:    "transcript.Turn",
			goType:  reflect.TypeOf(transcript.Turn{}),
			binding: transcriptTurnBinding,
			tsPath:  "../../console/src/features/mirror/transcript/types.ts",
			tsName:  "Turn",
			tsKeys: keySet("role", "text", "ts", "endTs", "idx", "anchorId", "pending", "resend",
				"queued", "queueId", "queueActionable", "queueRestorable", "queueSteerTurnId", "queueSteerState", "queueReason", "source", "peerFrom", "notice", "project",
				"parts", "sidechain", "compact", "reset", "resetGone", "note", "bash", "cmd", "model", "effort", "ctxWindow",
				"branch", "cwd", "inTok", "outTok", "cacheRead", "cacheCreate"),
			tsOnly: map[string]string{
				// None of the four is likely to be a gap: they look like values the Console
				// builds for rendering (bash/cmd is the "! shell command" block,
				// pending/queued are send states). The actual reads have not been traced, so
				// this claims no more than that.
				"bash":             "looks like a value the Console builds for rendering (the ! shell-command block). transcript.Turn does not emit it. Actual reads not investigated",
				"cmd":              "likewise.",
				"pending":          "looks like a send state (not yet sent) the Console holds itself. transcript.Turn does not emit it. Actual reads not investigated",
				"resend":           "the Console attaches it to the synthetic bubble of an unconfirmed send so its retry can refer to the original prompt",
				"queued":           "likewise (waiting to be sent).",
				"queueId":          "the Console builds it from messages.queuedItems for the queued bubble's actions (ADR 0105); transcript.Turn does not emit it",
				"queueActionable":  "likewise.",
				"queueRestorable":  "likewise.",
				"queueSteerTurnId": "the Console builds it from messages.queuedItems for a queued report offering native steering",
				"queueSteerState":  "the Console derives it from messages.queuedItems to show a steer in flight or awaiting confirmation",
				"queueReason":      "the Console derives it from messages.queuedItems to explain a blocked queued input",
			},
			goOnly: map[string]string{},
		},

		// What an Agent notice says, as data for the chat view's card.
		{
			name:    "transcript.Notice",
			goType:  reflect.TypeOf(transcript.Notice{}),
			binding: transcriptNoticeBinding,
			tsPath:  "../../console/src/features/mirror/transcript/types.ts",
			tsName:  "Notice",
			tsKeys:  keySet("kind", "sessions", "minutes", "detail", "events"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "transcript.NoticeEvent",
			goType:  reflect.TypeOf(transcript.NoticeEvent{}),
			binding: transcriptNoticeEventBinding,
			tsPath:  "../../console/src/features/mirror/transcript/types.ts",
			tsName:  "NoticeEvent",
			tsKeys:  keySet("source", "type", "ref", "name", "url", "count", "result", "at", "items", "more"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
		{
			name:    "transcript.NoticeItem",
			goType:  reflect.TypeOf(transcript.NoticeItem{}),
			binding: transcriptNoticeItemBinding,
			tsPath:  "../../console/src/features/mirror/transcript/types.ts",
			tsName:  "NoticeItem",
			tsKeys:  keySet("role", "text", "url", "state", "at"),
			tsOnly:  map[string]string{},
			goOnly:  map[string]string{},
		},
	}
}

var transcriptPartBinding = map[string]string{
	"Kind": "kind", "Text": "text", "Tool": "tool", "Info": "info", "Cause": "cause",
	"Output": "output", "Prompt": "prompt", "AgentType": "agentType", "Status": "status",
	"Model": "model", "Questions": "questions", "Answer": "answer", "Declined": "declined",
	"Errored": "errored", "Plan": "plan", "File": "file", "Edits": "edits", "Verb": "verb", "Files": "files",
	"Caption": "caption", "QID": "qid", "Command": "command", "CodexExecID": "codexExecId", "NoShell": "noShell",
}

var transcriptTurnBinding = map[string]string{
	"Role": "role", "Parts": "parts", "Text": "text", "Source": "source",
	"PeerFrom": "peerFrom", "Notice": "notice", "Project": "project", "Model": "model", "Effort": "effort", "CtxWindow": "ctxWindow",
	"Sidechain": "sidechain", "Branch": "branch", "Cwd": "cwd", "InTok": "inTok",
	"OutTok": "outTok", "CacheRead": "cacheRead", "CacheCreate": "cacheCreate",
	"TS": "ts", "Idx": "idx", "AnchorID": "anchorId", "EndTS": "endTs", "Compact": "compact", "Reset": "reset", "ResetGone": "resetGone", "Note": "note",
}

var transcriptNoticeBinding = map[string]string{
	"Kind": "kind", "Sessions": "sessions", "Minutes": "minutes", "Detail": "detail", "Events": "events",
}

var transcriptNoticeEventBinding = map[string]string{
	"Source": "source", "Type": "type", "Ref": "ref", "Name": "name", "URL": "url", "Count": "count",
	"Result": "result", "At": "at", "Items": "items", "More": "more",
}

var transcriptNoticeItemBinding = map[string]string{"Role": "role", "Text": "text", "URL": "url", "State": "state", "At": "at"}

var agentMemChangeViewBinding = map[string]string{
	"Commit": "commit", "At": "at", "Op": "op", "Scope": "scope", "Project": "project",
	"Name": "name", "AuthorKind": "authorKind", "AuthorSession": "authorSession",
	"RevertOf": "revertOf", "Also": "also", "ReviewRun": "reviewRun", "Latest": "latest", "Live": "live", "Revertible": "revertible",
	"PurgedBefore": "purgedBefore",
}

var agentMemProjectRowBinding = map[string]string{
	"Project": "project", "Count": "count", "Withheld": "withheld", "Orphaned": "orphaned", "Live": "live", "MergeInto": "mergeInto",
}

var agentMemMoveItemBinding = map[string]string{
	"Name": "name", "NewName": "newName", "Status": "status", "Description": "description",
	"Type": "type", "Revision": "revision",
}

var agentMemMovePreviewBinding = map[string]string{
	"From": "from", "To": "to", "Items": "items", "Counts": "counts", "Withheld": "withheld",
	"Collision": "collision", "NeedsPolicy": "needsPolicy",
}

var agentMemMoveResultItemBinding = map[string]string{
	"Name": "name", "NewName": "newName", "Result": "result", "Reason": "reason", "Commit": "commit",
}

var memoryImportPreviewBinding = map[string]string{
	"ImportID": "importId", "Format": "format", "Ref": "ref", "Head": "head",
	"HeadTs": "headTs", "Snapshots": "snapshots", "Kinds": "kinds", "Projects": "projects",
	"Unavailable": "unavailable", "Rejected": "rejected", "Secrets": "secrets",
	"SecretScanFailed": "secretScanFailed",
}

var loginRequestBinding = map[string]string{
	"ID": "id", "Profile": "profile", "Label": "label", "AccountID": "accountId", "RoleName": "roleName",
	"Waiters": "waiters", "FirstAt": "firstAt", "LastAt": "lastAt", "ExpiresInSec": "expiresInSec",
	"SignIn": "signIn", "Profiles": "profiles",
}

var profileLoginStateBinding = map[string]string{
	"Name": "name", "State": "state", "Source": "source", "Label": "label", "AccountID": "accountId",
	"RoleName": "roleName", "ExpiresAt": "expiresAt", "ExpiresInSec": "expiresInSec", "Expiring": "expiring",
	"SignIn": "signIn", "StartURL": "startUrl",
}

var signInStateBinding = map[string]string{
	"Name": "name", "State": "state", "ExpiresAt": "expiresAt", "ExpiresInSec": "expiresInSec",
	"Expiring": "expiring", "Profiles": "profiles",
}

var profileLogoutBinding = map[string]string{
	"Revoked": "revoked", "AlreadyEnded": "alreadyEnded", "NoToken": "noToken", "Message": "message",
	"Profiles": "profiles",
}

var confirmRequestBinding = map[string]string{
	"ID": "id", "Session": "session", "Targets": "targets", "Commands": "commands", "FirstAt": "firstAt",
	"LastAt": "lastAt", "ExpiresInSec": "expiresInSec",
}

var pendingElicitationBinding = map[string]string{
	"ID": "id", "ServerID": "serverId", "ServerName": "server", "ServerLabel": "serverLabel", "Origin": "origin", "Tool": "tool",
	"Session": "session", "SessionVerified": "sessionVerified", "Arguments": "arguments", "ToolParams": "toolParams", "Inputs": "inputs", "Post": "post", "CreatedAt": "createdAt", "Deadline": "deadline",
}

var heldPostBinding = map[string]string{
	"TeamID": "teamId", "ChannelID": "channelId", "RootID": "rootId", "Team": "team", "Channel": "channel", "Shared": "shared",
	"RootFrom": "rootFrom", "RootSubject": "rootSubject", "RootText": "rootText", "Account": "account", "Subject": "subject", "Text": "text", "HTML": "html", "RepliesUntil": "repliesUntil",
	"Files": "files", "Chat": "chat",
}

var heldChatBinding = map[string]string{"Topic": "topic", "People": "people", "More": "more", "Outside": "outside"}

var heldFileBinding = map[string]string{"Name": "name", "Path": "path", "Size": "size"}

var toolParamBinding = map[string]string{"Name": "name", "Title": "title"}

var elicitInputBinding = map[string]string{"Key": "key", "Message": "message", "Fields": "fields"}

var elicitFieldBinding = map[string]string{"Name": "name", "Title": "title", "Required": "required", "Options": "options"}

var elicitOptionBinding = map[string]string{"Value": "value", "Label": "label"}

var confirmTargetBinding = map[string]string{
	"Profile": "profile", "Label": "label", "AccountID": "accountId", "RoleName": "roleName", "Region": "region",
	"Source": "source",
}

var cloudRunRowBinding = map[string]string{
	"ID": "id", "Provider": "provider", "Session": "session", "StartedAt": "startedAt", "CodexExecID": "codexExecId", "EndedAt": "endedAt",
	"Profile": "profile", "Account": "account", "Role": "role", "Region": "region", "Source": "source",
	"Program": "program", "Service": "service", "Operation": "operation", "ApprovedOutsideConsole": "approvedOutsideConsole",
	"Refused": "refused", "SignIn": "signIn", "Target": "target", "IdentityFromSettings": "identityFromSettings",
	"Exit": "exit", "Project": "project", "Principal": "principal", "Impersonates": "impersonates",
}

var browserPageBinding = map[string]string{
	"ID": "id", "Port": "port", "URL": "url", "Title": "title", "State": "state", "Reason": "reason",
}

var chatMessageBinding = map[string]string{
	"Role": "role", "Content": "content", "TS": "ts", "Agent": "agent", "Model": "model",
	"Steps": "steps", "Session": "session", "Instr": "instr", "Delivered": "delivered",
	"NoticeKey": "notice_key", "NoticeArgs": "notice_args", "ReportKind": "report_kind",
	"ReportReason": "report_reason", "Source": "source",
}

var branchInfoBinding = map[string]string{
	"Name": "name", "Remote": "remote", "Unix": "unix", "Date": "date",
	"Subject": "subject", "Current": "current", "WorktreePath": "worktree_path", "RemoteName": "remote_name",
}

var cleanupManifestBinding = map[string]string{
	"ID": "id", "At": "at", "Reason": "reason", "Sessions": "sessions",
	"Branches": "branches", "Worktree": "worktree", "Space": "space", "Bytes": "bytes", "BytesPartial": "bytesPartial",
}

var sessionSearchHitBinding = map[string]string{
	"Session": "session", "Display": "display", "Kind": "kind", "Repo": "repo", "Space": "space", "Dir": "dir",
	"Branch": "branch", "Archived": "archived", "Idx": "idx", "Role": "role", "TS": "ts", "Snippet": "snippet", "Score": "score",
}

var browserAttachmentBinding = map[string]string{
	"ID": "id", "State": "state", "Title": "title", "URL": "url", "OpenURL": "openUrl",
	"ExpiresAt": "expiresAt", "Viewer": "viewer", "ControlMode": "controlMode", "Handoff": "handoff",
}

func TestContractFamilies(t *testing.T) {
	fams := agentContractFamilies()
	// Guard the population being scanned (the #320 shape): a family that silently
	// disappears is caught here.
	if len(fams) != 32 {
		t.Fatalf("only %d families - one has dropped out of the table (if you added one, fix the count too)", len(fams))
	}
	for _, f := range fams {
		t.Run(f.name, func(t *testing.T) { checkContractFamily(t, f) })
	}
}

// ===== shared machinery starts here (byte-identical in control-plane and workspace/agent; the check below watches it) =====
// Anything shared by both modules must live inside this region. What the check below
// protects is the region, not the file: a shared helper added outside it can exist on only
// one side and still pass green (measured). Since there is a place that is not looked at,
// the text has to tell the reader which place is.
// contractFamily is the contract for one family.
type contractFamily struct {
	name string // family name, for error messages

	// The Go-side wire type. There are two routes and the choice is mechanical (see the
	// goStructFieldsFromSource comment): goType (reflect) when the type is reachable from
	// this package, goPath + goName (go/ast) for an unexported type in another package.
	// Never fill in both.
	goType  reflect.Type
	goPath  string            // only when reflect cannot reach it: path to the declaring file
	goName  string            // ditto; struct name
	binding map[string]string // Go field name → json key (the source for ①)

	tsPath string          // where the Console's hand-written type lives
	tsName string          // TS interface name
	tsKeys map[string]bool // TS-side key set (the source for ②)

	// Exemptions. Always write down the reason when adding one: this is not a place to
	// hide "not fixed yet".
	tsOnly map[string]string // declared in TS, not emitted by Go
	goOnly map[string]string // emitted by Go, not declared in TS
}

func keySet(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// checkContractFamily applies ①bind ②scan ③match to one family.
//
// Where each check takes its source from matters:
//   - The Go side ③ reads is reflect (the actual struct). Feed it the hand-written table
//     instead and a fix to the struct never reaches ③, so the reverse check on an
//     exemption's lifetime stops firing.
//   - The TS side ③ reads is the actual scan result; feed it the table instead and a fix
//     to the TS never reaches ③.
//   - The tables (binding / tsKeys) are what ①② protect, not what ③ reads.
func checkContractFamily(t *testing.T, f contractFamily) {
	t.Helper()

	// --- ① the binding between Go field name and json key ---
	goFields := contractGoFields(t, f)
	for name, want := range f.binding {
		got, ok := goFields[name]
		if !ok {
			t.Errorf("%s has no field %s (removed or renamed)", f.name, name)
			continue
		}
		if got != want {
			t.Errorf("%s.%s has json tag %q (the table says %q)"+
				" - swapping the tags of two fields of the same type leaves the wire key set unchanged and swaps only the values",
				f.name, name, got, want)
		}
	}
	for name, key := range goFields {
		if _, ok := f.binding[name]; !ok {
			t.Errorf("%s.%s (json:%q) is not in the table - if you added it, add it to the table too (the Console type should need it as well)", f.name, name, key)
		}
	}

	// --- ② pin the TS-side key set to the table ---
	scanned := consoleInterfaceFields(t, f.tsPath, f.tsName)
	for k := range f.tsKeys {
		if !scanned[k] {
			t.Errorf("%s: %s is missing %q, which the table pins. One of two causes: "+
				"(a) the key was removed on purpose -> fix the tsKeys table and the exemption table too "+
				"('the exemption is no longer needed' should appear further down the same run); (b) the scanner broke -> the synthetic fixture control "+
				"(TestTSInterfaceFieldsParser) should have gone red along with it",
				f.name, f.tsName, k)
		}
	}
	for k := range scanned {
		if !f.tsKeys[k] {
			t.Errorf("%s: %s has gained %q - add it to the table too (check ③ does not pass through here)", f.name, f.tsName, k)
		}
	}

	// --- ③ TS ↔ Go key sets, with exemptions ---
	goKeys := map[string]bool{}
	for _, k := range goFields {
		goKeys[k] = true
	}
	var tsOnly, goOnly []string
	for k := range scanned {
		if !goKeys[k] {
			tsOnly = append(tsOnly, k)
		}
	}
	for k := range goKeys {
		if !scanned[k] {
			goOnly = append(goOnly, k)
		}
	}
	sort.Strings(tsOnly)
	sort.Strings(goOnly)
	for _, k := range tsOnly {
		if _, ok := f.tsOnly[k]; !ok {
			t.Errorf("%s: %s declares %q but %s does not emit it"+
				" - the Console reads undefined forever (it is optional, so the type check never complains)", f.name, f.tsName, k, f.name)
		}
	}
	for _, k := range goOnly {
		if _, ok := f.goOnly[k]; !ok {
			t.Errorf("%s: %s emits %q but %s does not declare it - it is invisible to the Console at the type level",
				f.name, f.name, k, f.tsName)
		}
	}

	// --- exemption lifetime: four directions, "now aligned" and also "now gone" ---
	for k, why := range f.tsOnly {
		if goKeys[k] {
			t.Errorf("%s: the exemption %q (%s) is no longer needed - %s now emits it", f.name, k, why, f.name)
		}
		if !scanned[k] {
			t.Errorf("%s: the exemption %q (%s) is no longer needed - it is gone from %s (an exemption for a key absent on both sides makes its reason a lie)",
				f.name, k, why, f.tsName)
		}
	}
	for k, why := range f.goOnly {
		if !goKeys[k] {
			t.Errorf("%s: the exemption %q (%s) is no longer needed - %s no longer emits it (an exemption for a key absent on both sides makes its reason a lie)",
				f.name, k, why, f.name)
		}
		if scanned[k] {
			t.Errorf("%s: the exemption %q (%s) is no longer needed - %s now declares it", f.name, k, why, f.tsName)
		}
	}
}

// contractGoFields collects "Go field name → json key" along the family's route.
func contractGoFields(t *testing.T, f contractFamily) map[string]string {
	t.Helper()
	if (f.goType == nil) == (f.goPath == "") {
		t.Fatalf("%s: fill in exactly one of goType and goPath (both are set, or both are empty)", f.name)
	}
	if f.goPath != "" {
		return goStructFieldsFromSource(t, f.goPath, f.goName)
	}
	out, err := reflectJSONFields(f.goType, 0)
	if err != nil {
		t.Fatalf("%s: %v", f.name, err)
	}
	if len(out) == 0 {
		t.Fatalf("not a single json tag could be read from %s = this check has gone silent", f.goType)
	}
	return out
}

// reflectJSONFields returns a struct's "Go field name → json key".
//
// Embedded (anonymous) fields are promoted, exactly as encoding/json promotes them.
// Written naively as "skip when `Tag.Get("json")` is empty", the untagged embedded field
// is skipped along with every key it promotes: `usageHourPoint`
// (control-plane/usage_hourly.go:55) embeds `store.UsageHourCounters`, and skipping it
// drops 7 of its 8 keys, which then surface as 7 "TS only" findings. Reading shallowly and
// producing a false red is the worst way this side can break.
//
// A shape that cannot be followed fails instead of returning a shallow result (the same
// discipline as the AST route): embedding two or more levels deep, and a promotion whose
// keys collide, are errors. json's promotion rules are more intricate than that
// (depth-first, a same-depth collision drops both), so nothing passes on an approximation
// — everything unexpected fails.
func reflectJSONFields(rt reflect.Type, depth int) (map[string]string, error) {
	if rt.Kind() != reflect.Struct {
		return nil, fmt.Errorf("%s is not a struct", rt)
	}
	out := map[string]string{}
	for i := 0; i < rt.NumField(); i++ {
		fl := rt.Field(i)
		tag := fl.Tag.Get("json")
		if fl.Anonymous && tag == "" {
			// An untagged embedded field is a promotion. Only one level is allowed.
			et := fl.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() != reflect.Struct {
				// json emits an exported non-struct embedded field under its type name
				// (embedding `MyDur int64` yields `{"MyDur":0}`), so skipping it would
				// lose a key. An unexported one json does not emit, but deciding
				// emitted-or-not from the exportedness of a type name is not this
				// scanner's job, so both fail here.
				if fl.IsExported() {
					return nil, fmt.Errorf("%s has an exported non-struct embedded field (%s %s)"+
						" - json emits it keyed by the type name, but this scan does not follow it. "+
						"Point this family at a type with the embedding unfolded", rt, fl.Name, et)
				}
				continue
			}
			if depth > 0 {
				return nil, fmt.Errorf("%s has embedding two or more levels deep (%s)"+
					" - json promotion rules are depth-first and handle collisions intricately, so nothing passes on an approximation. "+
					"Point this family at a type with the embedding unfolded, or rebuild the route", rt, et)
			}
			sub, err := reflectJSONFields(et, depth+1)
			if err != nil {
				return nil, err
			}
			for k, v := range sub {
				if err := putJSONField(out, rt, k, v); err != nil {
					return nil, err
				}
			}
			continue
		}
		if tag == "-" || (tag == "" && !fl.IsExported()) {
			continue // json:"-" and unexported fields never reach the wire
		}
		// json emits an exported field with no tag under its Go field name; "skip when the
		// tag is empty" loses it (measured by differential test).
		name := splitJSONName(tag)
		if name == "" {
			name = fl.Name
		}
		if err := putJSONField(out, rt, fl.Name, name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// --- Route for reading an unexported type in another package (go/ast) ---
//
// Which route to use is decided mechanically; when in doubt, read the branch condition:
//
//	from this package (package main, or an exported type) → reflect (goType)
//	an unexported type in another package                 → go/ast (goPath + goName)
//
// This route exists only for types reflect cannot reach; always use reflect when it can.
// reflect sees the actual type, the AST sees only what the source looks like, so it is
// weaker by exactly the embedding, type aliases and generated code it cannot follow.
//
// Syntax the AST cannot follow fails rather than returning a shallow result. The
// measurement "today's input has zero embedded fields, so AST and reflect are equivalent"
// holds for today's input only, and the day someone adds an embedded field it would
// silently read shallow — hence Fatal on an embedded field, and likewise when a move
// changes the path (never silence it with Skip).

// goStructFieldsFromSource is a thin wrapper over parseGoStructFields; Fatal when it
// cannot read. Never Skip — when a move changes the path, fix goPath in the family table.
func goStructFieldsFromSource(t *testing.T, path, name string) map[string]string {
	t.Helper()
	out, err := parseGoStructFields(path, name)
	if err != nil {
		t.Fatalf("%v - if a move changed the path, fix goPath in the family table (never silence it with Skip)", err)
	}
	return out
}

// parseGoStructFields reads `type <name> struct` in <path> and returns
// "Go field name → json key". Syntax it cannot follow is an error, not a shallow result.
//
// It returns an error rather than calling Fatal so that the failing itself can be checked
// by a control (TestGoStructFieldsFromSourceGuards); with Fatal, "it should fail" is not
// testable.
func parseGoStructFields(path, name string) (map[string]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %v", path, err)
	}
	var st *ast.StructType
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != name {
			return true
		}
		if s, ok := ts.Type.(*ast.StructType); ok {
			st = s
		}
		return false
	})
	if st == nil {
		return nil, fmt.Errorf("%s has no type %s struct = this check has gone silent", path, name)
	}
	out := map[string]string{}
	for _, fl := range st.Fields.List {
		// An embedded (anonymous) field: the AST cannot follow its contents, so fail
		// instead of returning a shallow result. reflect can see the difference, so move
		// the family to the reflect route once it needs embedding.
		if len(fl.Names) == 0 {
			return nil, fmt.Errorf("%s: %s has an embedded field (%s)"+
				" - the AST cannot follow the json tags inside it. Reading shallow produces a missed 'TS only' and "+
				"a false 'Go only' red at the same time, so move this family to the reflect route",
				path, name, exprString(fl.Type))
		}
		if fl.Tag == nil {
			continue
		}
		tv, err := strconv.Unquote(fl.Tag.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: cannot read the tag (%s): %v", path, name, fl.Tag.Value, err)
		}
		jt := reflect.StructTag(tv).Get("json")
		if jt == "" || jt == "-" {
			continue
		}
		key := splitJSONName(jt)
		if key == "" {
			continue
		}
		for _, id := range fl.Names {
			if id.IsExported() {
				out[id.Name] = key
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: %s yielded not a single json tag = this check has gone silent", path, name)
	}
	return out, nil
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.StarExpr:
		return "*" + exprString(x.X)
	}
	return "?"
}

func splitJSONName(tag string) string {
	for i := 0; i < len(tag); i++ {
		if tag[i] == ',' {
			return tag[:i]
		}
	}
	return tag
}

// tsProbeFixture is the synthetic fixture used as the scanner's positive control. It holds
// only shapes that were actually hit, or nearly hit.
//
// It is folded into a constant rather than a separate file (testdata/*.ts) because this one
// page is of a piece with the check: split off, it is orphaned by a move, and its ownership
// unit differs from `console/src/types/*`.
const tsProbeFixture = `
// (1) One field per line (the real Session looks like this; passing only here proves nothing)
export interface OnePerLine {
  a1: string;
  a2?: number;
  a3: boolean;
}

// (2) A few lines carry more than one key. This is the dangerous one: a line-based scan
// drops b11, yet the total still exceeds 10, so the "too few fields" Fatal never fires and
// the hole opens silently.
export interface Mixed {
  b01: string;
  b02: string;
  b03: string;
  b04: string;
  b05: string;
  b06: string;
  b07: string;
  b08: string;
  b09: string;
  b10: string; b11?: number;
}

// (3) A nested one-line object. Splitting lines on ";" to fix (2) makes name / display
// inside nested count as keys directly under this type (measured: the scanner did exactly
// that).
export interface Nested {
  n1: string;
  n2?: { name: string; display?: string }[];
  n3: boolean;
}

// (4) Comments and string literals containing : ; { } — these throw off both the depth and
// the start-of-statement decisions
export interface Tricky {
  // a comment: it contains a semicolon; and braces { }
  t1: "a;b" | "c:{d}" | string;
  /* block comment: t9: string; <- this must NOT be picked up */
  t2?: string;
  t3: string;
}

// (5a) A type alias (as common as an interface; the real UptimePoint looks like this)
export type AliasShape = {
  al1: string;
  al2?: number;
  al3: boolean;
};

// (5) A different type whose name is a prefix of another (Session vs SessionContextUsage)
export interface Pre {
  p1: string;
  p2: string;
  p3: string;
}

export interface PreExtra {
  x1: string;
  x2: string;
  x3: string;
}
`

// TestTSInterfaceFieldsParser is the positive control for the scanner itself.
//
// Why it is needed: `Session` is one field per line, so Session alone passes even with a
// broken scanner. Carried over to other families, a single `a: string; b?: number;` turns a
// missed key into "absent from TS" — a false red, or a real gap gone unnoticed. The
// synthetic fixture above holds only shapes that were actually hit.
//
// Measured: with the scanner mutated (dropping `;` as a statement separator, dropping the
// depth test), both ①`TestSessionWireFieldBinding` and
// ②`TestSessionWireMatchesConsoleType` stayed PASS — the real `Session` is one field per
// line, so a broken scanner leaves the production comparison silent and only this control
// fires. Every family added here needs its own synthetic fixture: real input is too easy
// to serve as a control.
func TestTSInterfaceFieldsParser(t *testing.T) {
	src := tsProbeFixture
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"OnePerLine", []string{"a1", "a2", "a3"}},
		// Two keys on one line: a line-based scan drops b11, and with 11 in total it
		// does not trip the Fatal.
		{"Mixed", []string{"b01", "b02", "b03", "b04", "b05", "b06", "b07", "b08", "b09", "b10", "b11"}},
		// The nested name / display must not be picked up.
		{"Nested", []string{"n1", "n2", "n3"}},
		// A `t9` inside a comment or a string must not be picked up.
		{"Tricky", []string{"t1", "t2", "t3"}},
		// A different type with a matching prefix must not be grabbed (Pre must not
		// pick up PreExtra). A type alias must read like an interface; otherwise the
		// whole family Fatals.
		{"AliasShape", []string{"al1", "al2", "al3"}},
		{"Pre", []string{"p1", "p2", "p3"}},
		{"PreExtra", []string{"x1", "x2", "x3"}},
	} {
		got, err := tsInterfaceFields(src, tc.name)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		want := map[string]bool{}
		for _, k := range tc.want {
			want[k] = true
		}
		for k := range want {
			if !got[k] {
				t.Errorf("%s: %q was dropped (the scanner is broken)", tc.name, k)
			}
		}
		for k := range got {
			if !want[k] {
				t.Errorf("%s: %q was picked up when it should not be (a nested object, a comment or a string got pulled in)", tc.name, k)
			}
		}
	}

	// A TS template literal type (backticks) must not make the depth count go astray.
	// The fixture above is a raw string, so this one case is built as an ordinary string.
	tmpl := "export interface Tmpl {\n  m1: `a;b{c}`;\n  m2: string;\n  m3: string;\n}\n"
	if got, err := tsInterfaceFields(tmpl, "Tmpl"); err != nil {
		t.Errorf("Tmpl: %v", err)
	} else if len(got) != 3 || !got["m1"] || !got["m2"] || !got["m3"] {
		t.Errorf("Tmpl: the depth count went astray on a template literal: %v", got)
	}

	// Looking for something absent must be an error — no Skip, no silent empty result.
	if _, err := tsInterfaceFields(src, "NoSuchInterface"); err == nil {
		t.Error("looking for an interface that does not exist is not an error = this check can go silent")
	}
}

// consoleInterfaceFields returns the depth-1 field names of the TS
// `interface <name> { ... }`.
func consoleInterfaceFields(t *testing.T, path, name string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read the Console type (%s): %v"+
			" - if a move changed the path, fix consoleSessionTS (never silence it with Skip)", path, err)
	}
	out, err := tsInterfaceFields(string(b), name)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	// The only lower bound on the count is "zero". That is deliberate, not an omission.
	//
	// A bound of "the number of keys pinned in the table" pointed the diagnosis the wrong
	// way: removing one key from TS always Fataled with the wording "the scanner is
	// broken", when the real cause was a key removed on purpose and the scanner was
	// intact — and since the Fatal stopped everything after it, the correct instruction
	// ("drop the exemption") never appeared. Deleting a dead TS declaration goes through
	// this path.
	//
	// The count guard is unnecessary because the caller's ② (matching the key set against
	// the table) covers the same surface down to which key it is: if the scan goes thin,
	// the unreadable key reddens by name in ②, and shows up as "Go only" in ③. The count
	// adds no information, and it wrongly Fataled the small families of 6-7 keys (SsmHost
	// / SsmProfileEntry / GitOAuthApp). Do not add a lower bound back on seeing none here.
	//
	// What catches scanner breakage in general is neither ② nor ③ but
	// TestTSInterfaceFieldsParser (the synthetic fixture): every family's real input is one
	// field per line and never reaches the broken branch (measured).
	if len(out) == 0 {
		t.Fatalf("not a single field could be read from interface %s = the scan has gone silent", name)
	}
	return out
}

// tsInterfaceFields walks a TS interface body one character at a time and returns the
// depth-1 field names.
//
// Never take "one key per line" line by line: a shape like `a: string; b?: number;` puts
// several keys on one line and is missed, and since the total still exceeds 10 it does not
// trip the Fatal above — it produces a missed "TS only" (a gap gone unnoticed) and a false
// "Go only" (a false red) at the same time.
//
// Splitting the line on `;` is wrong too: it pulls in a one-line nested object. Splitting
// `sessions?: { name: string; display?: string }[];` on `;` counts `name` / `display` as
// keys directly under this type (hit for real). Depth is the only way.
func tsInterfaceFields(src, name string) (map[string]bool, error) {
	start := -1
	// Both `interface X { … }` and `type X = { … }` are considered. Without the `type`
	// alias, that family alone Fatals with "not found": `UptimePoint`
	// (console/src/features/usage/uptime.ts:11) is `export type … = { … }`. Both spellings
	// are equally ordinary in TS, so a scanner that sees only one cannot choose families.
	for _, pre := range []string{
		"export interface " + name, "interface " + name,
		"export type " + name, "type " + name,
	} {
		for i := 0; i+len(pre) <= len(src); i++ {
			if !strings.HasPrefix(src[i:], pre) {
				continue
			}
			if i > 0 && isTSIdentRune(rune(src[i-1])) {
				continue // only matched the tail of another name (SessionFoo and the like)
			}
			// The declared name must not be followed by more identifier runes
			// (Session vs SessionContextUsage).
			if j := i + len(pre); j < len(src) && isTSIdentRune(rune(src[j])) {
				continue
			}
			if k := strings.IndexByte(src[i:], '{'); k >= 0 {
				start = i + k
			}
			break
		}
		if start >= 0 {
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("interface / type %s not found = this check has gone silent", name)
	}

	out := map[string]bool{}
	depth := 0
	stmt := true // at a statement head: only an identifier starting here can be a field name
	for i := start; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			stmt = true
			continue
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			if k := strings.Index(src[i+2:], "*/"); k >= 0 {
				i += 2 + k + 1
			} else {
				i = len(src)
			}
			continue
		case c == '"' || c == '\'' || c == '`':
			q := c
			for i++; i < len(src); i++ {
				if src[i] == '\\' {
					i++
					continue
				}
				if src[i] == q {
					break
				}
			}
			stmt = false
			continue
		case c == '{':
			depth++
			stmt = true
			continue
		case c == '}':
			depth--
			stmt = true
			if depth == 0 {
				return out, nil
			}
			continue
		case c == ';' || c == ',' || c == '\n':
			stmt = true
			continue
		case c == ' ' || c == '\t' || c == '\r':
			continue
		}
		if depth != 1 || !stmt {
			stmt = false
			continue
		}
		// Statement head at depth 1: read an identifier; with an optional `?` before a
		// `:`, it is a field name.
		j := i
		for j < len(src) && isTSIdentRune(rune(src[j])) {
			j++
		}
		if j > i {
			k := j
			for k < len(src) && (src[k] == ' ' || src[k] == '\t') {
				k++
			}
			if k < len(src) && src[k] == '?' {
				k++
				for k < len(src) && (src[k] == ' ' || src[k] == '\t') {
					k++
				}
			}
			if k < len(src) && src[k] == ':' {
				out[src[i:j]] = true
			}
		}
		if j > i {
			i = j - 1
		}
		stmt = false
	}
	return nil, fmt.Errorf("the body of interface %s is never closed = the scan is broken", name)
}

func isTSIdentRune(r rune) bool {
	return r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// putJSONField adds one entry. Duplicates are judged by json name, not by Go field name:
// `encoding/json`'s collision rule is decided on the json name, so two different Go names
// sharing one json name are both dropped by json (at the same depth). Judging by Go name
// gives the worst direction of disagreement — "json does not emit it but we do" (measured
// by differential test against json.Marshal).
func putJSONField(out map[string]string, rt reflect.Type, field, jsonName string) error {
	for f, j := range out {
		if j == jsonName {
			return fmt.Errorf("%s: the json name %q collides between %s and %s"+
				" - encoding/json emits neither on a same-depth collision. nothing passes on an approximation", rt, jsonName, f, field)
		}
	}
	if _, dup := out[field]; dup {
		return fmt.Errorf("%s: the field name %s is duplicated", rt, field)
	}
	out[field] = jsonName
	return nil
}

// TestReflectJSONFieldsMatchesEncodingJSON differential-tests against the implementation of
// the spec itself.
//
// The goal of `reflectJSONFields` is to match `encoding/json`'s promotion rules, and that
// goal is executable: running a synthetic type through both and comparing the output is
// faster and stronger than reading the rules on paper. Three disagreements were found this
// way.
//
// Only two expectations can be written: the same key set as json, or an error (erring on
// the safe side). "json does not emit it but we do" is not allowed — that puts a key which
// does not exist into the contract, and grows a false gap in the exemption table.
func TestReflectJSONFieldsMatchesEncodingJSON(t *testing.T) {
	type inner struct {
		A string `json:"a"`
		B int    `json:"b"`
	}
	type innerDup struct {
		P string `json:"p"`
	}
	type innerDup2 struct {
		P2 string `json:"p"` // different Go name, same json name as innerDup
	}
	type deep2 struct{ inner }
	type MyDur int64

	for _, tc := range []struct {
		name    string
		v       any
		wantErr bool // true = a shape we cannot follow, so err out (narrower than json is fine)
	}{
		{"① plain one-level embedding", struct {
			Hour string `json:"hour"`
			inner
		}{}, false},
		{"② tagged embedding (becomes nested)", struct {
			Hour  string `json:"hour"`
			Inner inner  `json:"inner"`
		}{}, false},
		// ③ is a json-name collision within one struct. Written in source it is rejected
		// by `go vet` (structtag), so it is built and passed at run time.
		//
		// Division of labour with vet, measured:
		//   vet sees … ③ within one struct, and ⑤ between embedded fields (it checks
		//   duplicates among promoted tags too).
		//   vet does not see … ④ an outer field against an embedded one, ⑥ two-level
		//   embedding, ⑨ an exported non-struct embedded field, ⑩ an exported field with
		//   no tag.
		// So the shapes only this scanner can protect are ④⑥⑨⑩.
		{"③ different Go name, same json name (built at run time)", reflect.New(reflect.StructOf([]reflect.StructField{
			{Name: "X", Type: reflect.TypeOf(""), Tag: `json:"a"`},
			{Name: "Y", Type: reflect.TypeOf(""), Tag: `json:"a"`},
		})).Elem().Interface(), true},
		{"④ the same json name collides between the outer field and a promotion", struct {
			A string `json:"a"`
			inner
		}{}, true},
		// ⑤-a is the control for the non-colliding side: one embedded field, and json:"-"
		// is not emitted. The label is kept consistent with the body — in a template, a
		// label that disagrees with its body propagates as far as an error in the
		// implementation does.
		{"⑤-a one embedded field, no collision (json:\"-\" is not emitted)", struct {
			innerDup
			Other struct{} `json:"-"`
		}{}, false},
		// ⑤-b is the real "two embedded fields at the same depth with the same json name".
		// encoding/json emits neither, so the scanner errs out. The implementation was
		// already right, but no permanent control covered this shape, so a regression from
		// touching `putJSONField`'s condition or the scan order would have gone unnoticed.
		// Like ③, written in source it is rejected by `go vet` (structtag), so it is built
		// at run time.
		{"⑤-b two embedded fields at the same depth with the same json name (built at run time)",
			reflect.New(reflect.StructOf([]reflect.StructField{
				{Name: "InnerDupA", Type: reflect.TypeOf(innerDup{}), Anonymous: true},
				{Name: "InnerDupB", Type: reflect.TypeOf(innerDup2{}), Anonymous: true},
			})).Elem().Interface(), true},
		{"⑥ two-level embedding", struct {
			Z string `json:"z"`
			deep2
		}{}, true},
		// A nil pointer embed makes json omit the fields, so compare with a non-nil value.
		// That is a property of how the control is built, not a difference in the rules.
		{"⑦ pointer embedding (non-nil)", struct {
			Hour string `json:"hour"`
			*inner
		}{Hour: "h", inner: &inner{}}, false},
		{"⑨ exported non-struct embedding", struct {
			MyDur
			C string `json:"c"`
		}{}, true},
		{"⑩ exported field with no tag (json emits it under the Go name)", struct {
			Plain string
			C     string `json:"c"`
		}{}, false},
	} {
		got, err := reflectJSONFields(reflect.TypeOf(tc.v), 0)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: should have errored but returned %v (a disagreement with json is not erred on the safe side)", tc.name, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: a shape that should be followable errored: %v", tc.name, err)
			continue
		}
		// Compare against the key set json.Marshal actually emits.
		b, mErr := json.Marshal(tc.v)
		if mErr != nil {
			t.Errorf("%s: marshal: %v", tc.name, mErr)
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Errorf("%s: unmarshal: %v", tc.name, err)
			continue
		}
		mine := map[string]bool{}
		for _, jn := range got {
			mine[jn] = true
		}
		for k := range raw {
			if !mine[k] {
				t.Errorf("%s: json emits %q but the scan drops it (a missed key)", tc.name, k)
			}
		}
		for k := range mine {
			if _, ok := raw[k]; !ok {
				t.Errorf("%s: the scan emits %q but json does not"+
					" - a key that does not exist lands in the contract, and a false gap grows in the exemption table", tc.name, k)
			}
		}
	}
}

// TestReflectJSONFieldsEmbedding is the positive control for how the reflect route handles
// embedding.
//
// Written naively as "skip when the json tag is empty", the untagged embedded field is
// skipped along with every key it promotes. The real input (usageHourPoint) embeds one
// level, so a broken promotion only shows up as 7 "TS only" findings and the embedding
// cannot be read as the cause. Hence a synthetic type pins both that promotion happens and
// that unfollowable shapes fail.
func TestReflectJSONFieldsEmbedding(t *testing.T) {
	type inner struct {
		A string `json:"a"`
		B int    `json:"b,omitempty"`
	}
	type deeper struct{ inner }
	type flat struct {
		X string `json:"x"`
		Y string // exported with no tag: json emits it as "Y"
		z string // unexported: not emitted
	}

	// ① One level of embedding is promoted.
	type promoted struct {
		Hour string `json:"hour"`
		inner
	}
	got, err := reflectJSONFields(reflect.TypeOf(promoted{}), 0)
	if err != nil {
		t.Fatalf("cannot read one level of embedding: %v", err)
	}
	if len(got) != 3 || got["Hour"] != "hour" || got["A"] != "a" || got["B"] != "b" {
		t.Fatalf("wrong promotion result: %v (should be 1 outer + 2 promoted)", got)
	}

	// ② An exported field with no tag is emitted by json under its Go name, so it is
	// emitted here too; an unexported one never reaches the wire and is dropped. The
	// differential test against json.Marshal (TestReflectJSONFieldsMatchesEncodingJSON) is
	// the authority: a hand-written expectation of "drop untagged fields" was simply wrong.
	// On the rules, the standard library is always the authority.
	got, err = reflectJSONFields(reflect.TypeOf(flat{}), 0)
	if err != nil || len(got) != 2 || got["X"] != "x" || got["Y"] != "Y" {
		t.Fatalf("untagged fields are handled wrongly: %v (%v)", got, err)
	}

	// ③ Two or more levels of embedding is an error, not a shallow result.
	type twoLevel struct {
		Z string `json:"z"`
		deeper
	}
	if _, err := reflectJSONFields(reflect.TypeOf(twoLevel{}), 0); err == nil {
		t.Error("two-level embedding does not error" +
			" - json promotion rules are depth-first and handle collisions intricately, so nothing may pass on an approximation")
	}

	// ④ A promotion colliding with the outer field is an error (json drops both on a
	// same-depth collision).
	type clash struct {
		A string `json:"outerA"`
		inner
	}
	if _, err := reflectJSONFields(reflect.TypeOf(clash{}), 0); err == nil {
		t.Error("a promoted field name collides with the outer field yet it does not error")
	}

	// ⑤ A non-struct argument is an error — never a silent empty result.
	if _, err := reflectJSONFields(reflect.TypeOf(""), 0); err == nil {
		t.Error("a non-struct type does not error = this route can go silent")
	}
}

// TestGoStructFieldsFromSourceGuards is the positive control for the AST route itself.
//
// This route rides on the measurement "today's input has zero embedded fields". Its worst
// failure mode is reading shallow, silently, the day someone adds an embedded field, so a
// synthetic fixture pins that it fails. (Same reason the TS scanner has one: while the real
// input stays easy, a breakage leaves the production comparison silent.)
func TestGoStructFieldsFromSourceGuards(t *testing.T) {
	dir := t.TempDir()
	write := func(base, body string) string {
		p := filepath.Join(dir, base)
		if err := os.WriteFile(p, []byte("package x\n\n"+body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// A plain shape must read correctly — the check that this control is not measuring
	// nothing.
	ok := write("ok.go", "type T struct {\n\tA string `json:\"a\"`\n\tB int    `json:\"b,omitempty\"`\n\tC string `json:\"-\"`\n\tD string\n}\n")
	got, err := parseGoStructFields(ok, "T")
	if err != nil {
		t.Fatalf("cannot read a plain struct: %v", err)
	}
	if len(got) != 2 || got["A"] != "a" || got["B"] != "b" {
		t.Fatalf("a plain struct is read wrongly: %v (json:\"-\" and untagged fields are dropped)", got)
	}

	// An embedded (anonymous) field is an error, not a shallow result.
	emb := write("emb.go", "type Base struct {\n\tX string `json:\"x\"`\n}\n\ntype T struct {\n\tBase\n\tA string `json:\"a\"`\n}\n")
	if _, err := parseGoStructFields(emb, "T"); err == nil {
		t.Error("an embedded field is present yet it does not error" +
			" - the AST cannot follow the json tags inside it, so reading shallow produces a missed gap and a false red at the same time")
	}

	// A missing type is an error; this route must not go silent.
	if _, err := parseGoStructFields(ok, "NoSuchType"); err == nil {
		t.Error("a type that does not exist does not error = this route can go silent")
	}

	// A missing path is an error (the case where a move changed the path).
	if _, err := parseGoStructFields(filepath.Join(dir, "nope.go"), "T"); err == nil {
		t.Error("a path that does not exist does not error = a path changed by a move passes silently")
	}

	// Not a single json tag is an error: "zero found" is never taken as a result.
	none := write("none.go", "type T struct {\n\tA string\n\tB int\n}\n")
	if _, err := parseGoStructFields(none, "T"); err == nil {
		t.Error("zero json tags does not error = this route can go silent")
	}
}

// ===== shared machinery ends here =====
