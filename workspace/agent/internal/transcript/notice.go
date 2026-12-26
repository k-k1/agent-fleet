package transcript

// Notice is what an Agent notice says, as data: the chat view words it in the member's language
// and keeps the turn's text, which is written for the model, one click away. It is recorded with
// the injection (sessionx recordNotice), never parsed back out of the text, so rewording a notice
// cannot change what the member sees. A turn without one is shown as its text.
//
// Everything in it that a provider or another program wrote (Detail, a NoticeItem's text, every
// URL) is untrusted: it is rendered as text, and a URL only through the Console's own check.
type Notice struct {
	Kind string `json:"kind"` // one of the Notice* constants; a Console that does not know it shows the text
	// Sessions are the sessions the notice is about, by name.
	Sessions []string `json:"sessions,omitempty"`
	// Minutes is how long those sessions had been idle (NoticeStalledTree).
	Minutes int `json:"minutes,omitempty"`
	// Detail is the reason a program gave (NoticeAFMissing).
	Detail string `json:"detail,omitempty"`
	// Events are the changes the notice reports (NoticePRFeedback).
	Events []NoticeEvent `json:"events,omitempty"`
}

// NoticeEvent is one change: what happened (Type, the watch engine's event type) to what (Ref).
type NoticeEvent struct {
	Source string       `json:"source"`
	Type   string       `json:"type"`
	Ref    string       `json:"ref,omitempty"`
	URL    string       `json:"url,omitempty"`
	Count  int          `json:"count,omitempty"`
	Items  []NoticeItem `json:"items,omitempty"`
}

// NoticeItem is one named thing of an event: a failed check and its link.
type NoticeItem struct {
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}

// The kinds of Notice. The first five are also the kind= token of the notice's own envelope; the
// shared-copy notice has an envelope of its own (sharedCopyNoticeOpening).
const (
	NoticeStalledTree    = "stalled-tree"
	NoticeBackgroundDone = "background-done"
	NoticeLimitResume    = "limit-resume"
	NoticeAFMissing      = "af-mcp-missing"
	NoticePRFeedback     = "pr-feedback"
	NoticeSharedCopy     = "shared-copy"
)
