package main

// contract_session_test.go — the smallest instance of a typed contract (family:
// agentsession.Session), the second leg of docs/log/23's "triple manual sync" diagnosis.
//
// The Console's `console/src/types/session.ts` is a HAND-WRITTEN TS type with no
// mechanical relationship to Go's `sessionWire`. Fix a json tag on one side and the
// other silently reads `undefined` — and the Go suite and the Console suite both stay
// green.
//
// This adds to the existing safety nets rather than replacing them:
//   - `routes_golden_test.go` = does the endpoint exist. Says nothing about JSON shape.
//   - `wire_golden_test.go`   = json keys, their JSON types and omitempty. Closed over
//     the Go side alone, never compared against the Console's type. It also does not
//     capture Go FIELD names, so swapping the json tags of two same-typed fields leaves
//     the key set identical and passes green (the binding check below closes that).
//   - `session_wire_test.go`  = nothing is dropped on the Agent → CP round trip. Does
//     not look at the Console.
//
// The wire itself is not changed by any of this: all these tests do is write down the
// wire as it already is.

import (
	"reflect"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
)

// consoleSessionTS is where the Console's hand-written type lives. Existence is checked
// by RESOLVING this path, not by matching a pattern (when editing this constant, read the
// Fatal below too).
//
// Pass `go test -count=1` when applying a mutation by hand. This check reads OUTSIDE the
// module (the Console's TS), so editing only the TS leaves the test binary unchanged, the
// result comes back from `go test`'s cache as `ok (cached)`, and the mutation looks green
// when it is not. Every family of this design has that property (see the precedent,
// `workspace/agent/errcodes_catalog_test.go`). CI is unaffected — it starts clean — so
// what rots is the local claim that a mutation was applied and stayed green.
const consoleSessionTS = "../console/src/types/session.ts"

// --- 1. swap check: pin the Go field ↔ json key BINDING ---

// sessionWireBinding is agentsession.Session's "Go field name → json key".
//
// The binding, not the set of json keys: swapping the json tags of two same-typed fields
// (Branch / CurrentBranch, ExitReason / Carried) leaves the key set on the wire byte for
// byte identical. wire.golden and the TS key comparison both stay green, and the screen
// shows a different branch's name. Against this table the swap shows up as a diff.
//
// Capturing field names does not cause a false red when code is moved between packages.
// wire.golden deliberately does not capture Go TYPE names because a `main` → `internal/x`
// move necessarily changes them; field names do not change, because json tags only apply
// to exported fields and a move does not rename an exported field (measured on develop:
// json-tagged unexported fields across both modules: 0; exported fields: 3,001).
var sessionWireBinding = map[string]string{
	"Name":                 "name",
	"Kind":                 "kind",
	"Driver":               "driver",
	"Route":                "route",
	"LaunchRoute":          "launchRoute",
	"Dir":                  "dir",
	"Subdir":               "subdir",
	"Repo":                 "repo",
	"Space":                "space",
	"SpaceFromRoot":        "spaceFromRoot",
	"Place":                "place",
	"SSM":                  "ssm",
	"WorkingCopyID":        "workingCopyId",
	"Title":                "title",
	"TermTitle":            "termTitle",
	"CurrentCommand":       "currentCommand",
	"CurrentPath":          "currentPath",
	"LastUsedAt":           "lastUsedAt",
	"LastOutputAt":         "lastOutputAt",
	"TitleSetBy":           "titleSetBy",
	"PlanReviewers":        "planReviewers",
	"Display":              "display",
	"StoppedAt":            "stoppedAt",
	"Color":                "color",
	"Label":                "label",
	"Started":              "started",
	"CreatedAt":            "createdAt",
	"RemoteUrl":            "remoteUrl",
	"State":                "state",
	"Alive":                "alive",
	"Resumable":            "resumable",
	"Locked":               "locked",
	"Archived":             "archived",
	"BackgroundBusy":       "backgroundBusy",
	"BackgroundBusyReason": "backgroundBusyReason",
	"BackgroundSince":      "backgroundSince",
	"BackgroundAgeSec":     "backgroundAgeSec",
	"ProgressAt":           "progressAt",
	"ProgressAgeSec":       "progressAgeSec",
	"StateSince":           "stateSince",
	"RateLimitResumeAt":    "rateLimitResumeAt",
	"StoppedLimit":         "stoppedLimit",
	"AuthOkAt":             "authOkAt",
	"ForkAtTerminal":       "forkAtTerminal",
	"Context":              "context",
	"Branch":               "branch",
	"CurrentBranch":        "currentBranch",
	"BranchDrift":          "branchDrift",
	"Worktree":             "worktree",
	"ExitReason":           "exitReason",
	"ExitCode":             "exitCode",
	"ExitSignal":           "exitSignal",
	"KeepAwakeUntil":       "keepAwakeUntil",
	"StopAfterTurnAt":      "stopAfterTurnAt",
	"SpendCapUSD":          "spendCapUsd",
	"SpendCapHitAt":        "spendCapHitAt",
	"Carried":              "carried",
	"CarriedLive":          "carriedLive",
	"HandoffPending":       "handoffPending",
	"OriginSession":        "originSession",
	"ScheduleID":           "scheduleId",
	"QueueCategoryID":      "queueCategoryId",
	"ProjectID":            "projectId",
	"ProjectPrompt":        "projectPrompt",
	"Coordinator":          "coordinator",
	"RepositorySession":    "repositorySession",
	"WorkerOf":             "workerOf",
	"ConversationUnsaved":  "conversationUnsaved",
	"MayMerge":             "mayMerge",
	"HeldByPause":          "heldByPause",
	"UnderProject":         "underProject",
	"Origin":               "origin",
	"InboxOrigin":          "inboxOrigin",
	"LastSay":              "lastSay",
	"LastAnswerAt":         "lastAnswerAt",
	"LastAnswerModel":      "lastAnswerModel",
	"SelectedModel":        "selectedModel",
	"TokenSpends":          "tokenSpends",
	"PR":                   "pr",
	"Ports":                "ports",
	"Links":                "links",
	"GeneratedImages":      "generatedImages",
	"GeneratedImagesPath":  "generatedImagesPath",
	"Studio":               "studio",
	"InitialPromptState":   "initialPromptState",
	"InitialPromptReason":  "initialPromptReason",
	"InitialPromptDetail":  "initialPromptDetail",
	"Moving":               "moving",
	"QueueSuccessor":       "queueSuccessor",
	"QueueReplaces":        "queueReplaces",
	"MovedTo":              "movedTo",
	"Retired":              "retired",
	"QueueDelivery":        "queueDelivery",
	"InputNotDelivered":    "inputNotDelivered",
	"Wakers":               "wakers",
	"WakersUnknown":        "wakersUnknown",
	"PendingPeers":         "pendingPeers",
	"QueueTurn":            "queueTurn",
	"LastTurnStartAt":      "lastTurnStartAt",
	"LastTurnRanFromAt":    "lastTurnRanFromAt",
	"LastTurnEndAt":        "lastTurnEndAt",
	"LastTurnEndReason":    "lastTurnEndReason",
	"TurnEndReadAt":        "turnEndReadAt",
}

// --- 2. exemption tables for the correspondence check (the family list itself is
// cpContractFamilies in contract_wire_test.go) ---

// consoleOnlyExempt holds the keys the Console's Session declares that Go's agentsession.Session
// INTENTIONALLY does not emit. Every addition must carry its reason; this is not a place
// to park "not fixed yet".
//
// The two entries below are not intended exemptions — they are holes this check found.
// Which side is right (drop the TS declaration, or add the field in Go) is a design
// decision about the wire, so they are exempted untouched and raised with the user
// instead. Closing one forces its exemption out, via the reverse check.
var consoleOnlyExempt = map[string]string{
	"model": "[gap] session.ts:51 declares `model?: string; // claude model`, but " +
		"neither sessionWire nor the Agent's session.Session has such a key. No actual read of it on the Console side either = likely a dead declaration.",
	"path": "[gap] session.ts:34 declares `path?: string; // absolute working dir`, but " +
		"neither sessionWire nor the Agent's session.Session has such a key (the actual working directory is dir).",
}

// goOnlyExempt is the mirror image: keys agentsession.Session emits that the Console's Session
// type INTENTIONALLY does not declare. Same rule about reasons.
//
// All three below are holes. `started` in particular is patched locally by the Console —
// `console/src/features/sessions/ArchivedModal.tsx:19` declares
// `type ArchivedSession = Session & { started?: string };` — a feature filling in with an
// intersection type because the shared type has not caught up with the actual wire.
var goOnlyExempt = map[string]string{
	"started":  "[gap] ArchivedModal.tsx:19 adds it locally with an intersection type. Putting it on the shared Session is the right move, but that changes the type at existing call sites.",
	"display":  "[gap] sessionWire emits it, but Session has no declaration for it.",
	"archived": "[gap] sessionWire emits it, but Session has no declaration for it.",
	// Not a gap: the Control Plane slice of message queues relays it before the Console slice
	// (#4164) declares it. That slice removes this entry when it adds the key to Session.
	"queueDelivery": "the Console declares it in the message-queue Console slice (#4164)",
	// The queue reads these three off the session list (ADR 0137 sections 6 and 7) and the
	// Console slice declares them with the rest of its queue display.
	"wakers":        "the Console declares it in the message-queue Console slice (#4164)",
	"wakersUnknown": "the Console declares it in the message-queue Console slice (#4164)",
	"queueTurn":     "the Console declares it in the message-queue Console slice (#4164)",
	// Read by the Control Plane alone (a run stays open on it); the Console's list shows the
	// card through `carried` and must not change.
	"carriedLive": "read only by the Control Plane's queue rule (#4291); the Console does not draw it",
	// Read by the Control Plane alone: a queue run's hand-back is dropped when a turn of its tree
	// started after the call (ADR 0137, addendum 2026-11-19, part B). The Console draws nothing from it.
	"lastTurnStartAt": "read only by the Control Plane's queue hand-back (#4541); the Console does not draw it",
	// The same hand-back check, for a start recorded late.
	"lastTurnRanFromAt": "read only by the Control Plane's queue hand-back (#6942); the Console does not draw it",
	// Read by the Control Plane alone: a queue run is not closed while a child's finished turn is
	// unread by its idle parent (#4643). The Console draws nothing from it.
	"lastTurnEndReason": "read by the queue runner to close a failed turn; the Console uses the delivery outcome",
	// Read by the Control Plane alone: where a queue run ends for its last-answer read (#5036).
	"turnEndReadAt": "read only by the Control Plane's queue answer read (#5036); the Console does not draw it",
	// Read by the Control Plane alone: a queue run is not closed while a peer message to a member
	// of its tree is in transit (#5270). The Console draws nothing from it.
	"pendingPeers": "read only by the Control Plane's queue hold (#5270); the Console does not draw it",
}

// sessionContractFamily describes the agentsession.Session family. The body of the check lives in
// checkContractFamily (contract_wire_test.go), table-driven so other families reuse it.
// The assertions are (1) the binding, (2) the pinned TS scan, and (3) the comparison in
// both directions plus the four-way lifecycle.
func sessionContractFamily() contractFamily {
	return contractFamily{
		name:    "sessionWire",
		goType:  reflect.TypeOf(agentsession.Session{}),
		binding: sessionWireBinding,
		tsPath:  consoleSessionTS,
		tsName:  "Session",
		tsKeys: keySet("name", "kind", "driver", "title", "titleSetBy", "planReviewers", "color", "label", "repo", "space", "spaceFromRoot", "place", "ssm", "workingCopyId",
			"termTitle", "currentCommand", "currentPath", "lastUsedAt", "lastOutputAt",
			"path", "dir", "subdir", "route", "launchRoute", "remoteUrl", "state", "alive", "resumable", "backgroundBusy",
			"backgroundBusyReason", "backgroundSince", "backgroundAgeSec", "progressAt", "progressAgeSec", "stateSince", "rateLimitResumeAt", "stoppedLimit", "authOkAt", "forkAtTerminal", "createdAt", "stoppedAt", "model", "context", "branch",
			"currentBranch", "branchDrift", "worktree", "exitReason", "exitCode", "exitSignal",
			"carried", "handoffPending", "locked", "keepAwakeUntil", "stopAfterTurnAt",
			"spendCapUsd", "spendCapHitAt", "originSession", "origin", "scheduleId", "queueCategoryId", "projectId", "projectPrompt", "coordinator", "repositorySession", "workerOf", "mayMerge", "conversationUnsaved", "heldByPause", "underProject", "lastSay", "lastAnswerAt", "lastTurnEndAt", "lastAnswerModel", "selectedModel", "tokenSpends", "pr", "ports", "links", "generatedImages", "generatedImagesPath",
			"studio", "initialPromptState", "initialPromptReason", "initialPromptDetail", "moving", "movedTo", "retired", "queueReplaces", "queueSuccessor", "inboxOrigin", "inputNotDelivered"),
		tsOnly: consoleOnlyExempt,
		goOnly: goOnlyExempt,
	}
}
