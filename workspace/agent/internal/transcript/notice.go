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
	// Sessions are the sessions the notice is about, by name. NoticeWatch: the child that asked for
	// the watch, when it is not this session's own.
	Sessions []string `json:"sessions,omitempty"`
	// Minutes is how long those sessions had been idle (NoticeStalledTree).
	Minutes int `json:"minutes,omitempty"`
	// Detail is the reason a program gave (NoticeAFMissing).
	Detail string `json:"detail,omitempty"`
	// Events are the changes the notice reports (NoticePRFeedback, NoticeWatch).
	Events []NoticeEvent `json:"events,omitempty"`
}

// NoticeEvent is one change: what happened (Type, the watch engine's event type) to what (Ref).
type NoticeEvent struct {
	Source string `json:"source"`
	Type   string `json:"type"`
	Ref    string `json:"ref,omitempty"`
	// Name is what the provider calls the subject, sent instead of Ref: a Teams channel, whose
	// reference is ids. The turn's text does not hold it, so a shared view leaves it out.
	Name  string `json:"name,omitempty"`
	URL   string `json:"url,omitempty"`
	Count int    `json:"count,omitempty"`
	// Result is the outcome as one of the source's own words ("passed", "cancelled"): Type does not
	// say how a CI run ended.
	Result string `json:"result,omitempty"`
	// At is when the event was due (a timer), RFC 3339.
	At    string       `json:"at,omitempty"`
	Items []NoticeItem `json:"items,omitempty"`
	// More is how many further items the notice's text left out as well.
	More int `json:"more,omitempty"`
}

// NoticeItem is one named thing of an event: a failed check and its link, who mentioned the member
// and when. Role is what the thing is to the event (the watch engine's Role* constants), "" for one
// that needs no word.
type NoticeItem struct {
	Role  string `json:"role,omitempty"`
	Text  string `json:"text"`
	URL   string `json:"url,omitempty"`
	State string `json:"state,omitempty"` // the provider's own word for its state ("major_outage")
	At    string `json:"at,omitempty"`    // RFC 3339
}

// The kinds of Notice. The first six are also the kind= token of the notice's own envelope; the
// shared-copy notice has an envelope of its own (sharedCopyNoticeOpening).
const (
	NoticeStalledTree    = "stalled-tree"
	NoticeWatch          = "watch"
	NoticeBackgroundDone = "background-done"
	NoticeLimitResume    = "limit-resume"
	NoticeAFMissing      = "af-mcp-missing"
	NoticePRFeedback     = "pr-feedback"
	NoticeSharedCopy     = "shared-copy"
)
