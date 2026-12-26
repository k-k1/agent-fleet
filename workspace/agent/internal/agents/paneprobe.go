package agents

import "github.com/k-k1/agent-fleet/workspace/agent/internal/session"

// PaneModeReader is an optional Agent capability for a kind whose Terminal composer can be
// read off its tmux pane. sessionx.PaneMode resolves it by exact registry key; a kind without
// it has no mode chip and never counts as "composer drawn".
type PaneModeReader interface {
	// PaneMode is the composer's mode label (the Console's mode chip: "Plan", "Default",
	// "Build", …) read off the whole captured pane, "" while the composer is not drawn.
	PaneMode(pane string) string
	// SendWaitsForComposer reports that text typed before the composer is drawn is lost (a
	// boot or sign-in screen eats it), so a Terminal send waits for PaneMode to answer.
	SendWaitsForComposer() bool
}

// SendBootProbe is an optional Agent capability for a kind that loses text typed while its TUI
// starts but whose PaneMode is also empty in states that do take keys, so SendWaitsForComposer
// would hold every send there. PaneBooting reports, from the whole captured pane, that the TUI is
// positively still starting; a Terminal send waits while it does, and is refused if it still does
// when the wait ends.
type SendBootProbe interface {
	PaneBooting(pane string) bool
	// ScreenModal is the blocking state ("permission", …) of a modal only the pane shows, ""
	// when none: judged on the same snapshot as PaneBooting, of the pane the keys go to.
	ScreenModal(pane string) string
}

// BootScreenProbe is an optional Agent capability for a kind that waits for its composer
// (PaneModeReader.SendWaitsForComposer) and can also tell, off the captured pane, a screen that is
// positively a boot or sign-in step. An unreadable composer alone proves nothing (a dialog hides
// it too), so a send that outlasted its wait is typed into anyway; on a screen PaneBootScreen
// names, the text would be lost and the send answered as delivered, so it is refused instead.
type BootScreenProbe interface {
	// PaneBootScreen reports the boot or sign-in screen. When in doubt, false: it refuses a send.
	PaneBootScreen(pane string) bool
}

// ModalProbe is an optional Agent capability for a kind whose Terminal modals (question,
// permission, approval menus) never reach the status store: PromptModal is the modal it is
// showing now, "" when none, read from the same source its live state is built on so a refused
// prompt and the Console's badge agree. sessionx's prompt gate refuses typed text while it is
// non-free. Every kind with a Terminal route has it except claude, whose hooks write its
// modals into the status store, and shell / ssm, which have none.
type ModalProbe interface {
	PromptModal(m session.Meta) string
}

// PaneInstaller is an optional Agent capability for a kind whose Terminal pane program may install
// or update its CLI before the TUI starts. PaneInstalling reports that the launch in paneID is
// still at that step, which takes minutes: nothing typed into the pane then reaches the CLI, so a
// Terminal send is refused while it lasts and a launch prompt waits for it to end.
type PaneInstaller interface {
	PaneInstalling(paneID string) bool
}

// EmptyComposerReader is an optional Agent capability for a Terminal kind whose composer can be read
// off the captured pane. ComposerEmpty reports an idle composer holding nothing and no dialog: an
// Enter there submits nothing and starts no turn. frame is captured with its escape sequences
// (capture-pane -e), for a kind that tells its placeholder by the style. When in doubt, false.
type EmptyComposerReader interface {
	ComposerEmpty(frame string) bool
}

// TypedDraftReader is an optional Agent capability for a Terminal kind whose composer shows typed
// text apart from its placeholder. TypedDraft is the first row of the text surely typed into m's
// composer, "" when it is empty, is not on screen or cannot be told: a slash command typed behind
// a draft is an ordinary prompt, while a command taken for a prompt is marked as a turn that never
// started. frame is captured as for EmptyComposerReader.
type TypedDraftReader interface {
	TypedDraft(m session.Meta, frame string) string
}

// SubmitGate is an optional Agent capability for a kind whose Terminal TUI draws its composer
// while it cannot run what is typed there: without a working sign-in, or still starting up. Such a
// failure reaches neither a hook nor the transcript, so all of it is read off the captured pane.
// Every Terminal send asks it, and what it refuses is answered to the sender.
type SubmitGate interface {
	// SignedOut reports the CLI saying it has no sign-in: a prompt typed now is thrown away.
	// Slash commands still go through (/login is the way out).
	SignedOut(pane string) bool
	// PromptStuck reports a composer still holding text under a failure that keeps it from being
	// submitted: anything typed now would be appended to that text.
	PromptStuck(pane string) bool
	// SubmitDoubtful reports signs that the next submit may fail that way, so the composer is
	// read again after the Enter. A healthy screen answers false and a send costs nothing extra.
	SubmitDoubtful(pane string) bool
	// ComposerDraft is the text in the composer; ok is false when no composer can be read.
	ComposerDraft(pane string) (draft string, ok bool)
	// SubmitHeld reports a prompt the CLI refused because it is still starting up and kept in the
	// composer: a later Enter submits it.
	SubmitHeld(pane string) bool
	// Refused reports that refusal still on screen with no turn after it, whatever the composer
	// holds: an empty composer under it means the prompt did not go.
	Refused(pane string) bool
	// OwnDraft reports a composer draft that is text, typed by a send, as this CLI shows it.
	// When in doubt, false: it licenses keys pressed on that draft.
	OwnDraft(text, draft string) bool
	// TurnRunning reports a turn in progress on screen: what was just submitted was taken.
	TurnRunning(pane string) bool
	// EraseKeys are the keys that delete, in one press with the cursor at its end, all of draft,
	// this CLI's showing of text; nil when one press cannot. More than one press is never used:
	// stopped in between, it would leave part of a prompt behind.
	EraseKeys(text, draft string) []string
	// SubmitRefusal is the wire code and message of a send refused for a missing sign-in.
	SubmitRefusal() (code, message string)
}
