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
