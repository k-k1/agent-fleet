package agentsession

import (
	"encoding/json"
	"time"
)

// Envelope is the Agent's GET /sessions body. RepoJobs is the count of
// running repository imports (docs/log/78) — a workspace with none of its own sessions can
// still be busy for an hour cloning, and the reaper must not stop it (the import dies
// with the container and leaves a half-written working copy). ImageJobs is the same for the
// image queue (running, or queued and not paused): a cold engine can take ~16 minutes, and the
// queue lives in the Agent process, so a stop loses it.
//
// Limits is the Agent's limit snapshot (ADR 0111 decision 6), present only when asked for
// with ?limits=1 and only from an Agent new enough to build one. It stays raw here on purpose:
// nothing in it may fail this decode or reach an idle, busy or presence decision. The board
// parses it on its own (parseLimitSnapshot), after the sweep has decided everything else.
type Envelope struct {
	Sessions  []Session       `json:"sessions"`
	RepoJobs  int             `json:"repoJobs"`
	ImageJobs int             `json:"imageJobs"`
	Limits    json.RawMessage `json:"limits,omitempty"`
	// QueueReport is the marker of an Agent that reports what would start a session again
	// (Session.Wakers, ADR 0137 section 6), and the version of that report. The rows of an
	// older Agent carry no wakers either, and an Agent omits them when there are none, so only
	// this number tells "nothing would start it" from "this Agent does not say".
	QueueReport int `json:"queueReport,omitempty"`
	// QueueRefs is the marker of an Agent that composes a queue delivery's items that carry a
	// reference (ADR 0137 section 4), and the version of that item. It is a number apart from
	// QueueReport, which is compared for equality and is not bumped for it. An older Agent sends
	// none, and would write a prompt with an empty item, so a delivery that holds a reference is
	// never sent to one.
	QueueRefs int `json:"queueRefs,omitempty"`
	// QueueTidy is the marker of an Agent that has POST /memos/tidy and takes a curator item on a
	// delivery (ADR 0137 section 8). Read with >=, as QueueRefs is: an older Agent sends none, and
	// would refuse the item.
	QueueTidy int `json:"queueTidy,omitempty"`
	// QueuePRs is the marker of an Agent that has POST /memos/pr-snapshot (ADR 0137, addendum
	// 2026-11-19, part A, step 2). Read with >=. An older Agent sends none and is never asked, so a
	// message that waits for a delivery's PRs keeps waiting: no answer is never "no PR".
	QueuePRs int `json:"queuePRs,omitempty"`
	// QueueDefer is the marker of an Agent that reports each session's last turn start
	// (Session.LastTurnStartAt) and relays defer_queue_item (ADR 0137, addendum 2026-11-19,
	// part B). Read with >=. A hand-back is applied only on a report that carries it: without the
	// turn starts a run that went on to do the work could be handed back.
	QueueDefer int `json:"queueDefer,omitempty"`
	// QueueSpace is the marker of an Agent that takes a queue create naming a space
	// (space: {folder}) and refuses a queue's dir that is not a repository (ADR 0137, addendum
	// 2026-11-26). Read with >=. An older Agent ignores the unknown space field and would start
	// the run in home, so a space bucket's delivery is never sent to one.
	QueueSpace int `json:"queueSpace,omitempty"`
	// ActMark orders this answer against the acts of a person that follow it (the Agent's
	// session act mark): a retire sent with it as ifNoActSince leaves a session a person started or
	// typed into after this read. 0 when the Agent sends none, and no condition is sent then.
	ActMark int64 `json:"actMark,omitempty"`
	// ActIncarnation names the run of the Agent's counter that handed ActMark out. The retire
	// echoes it, and the Agent compares a person's act against the list by it: an act recorded in
	// a later run is after the list whatever the numbers say. "" when the Agent sends none.
	ActIncarnation string `json:"actIncarnation,omitempty"`
}

// queueReportVersion is the one version of the report this Control Plane understands. Any other
// number is treated as no report: the delivery keeps the rule that needs none, and nothing is
// retired for it.
const queueReportVersion = 1

// ReportsQueue says the Agent that sent this envelope reports what would start a session.
func (e Envelope) ReportsQueue() bool { return e.QueueReport == queueReportVersion }

// QueueRefsVersion is the version of the reference item this Control Plane sends. An Agent that
// reports a later one still understands it.
const QueueRefsVersion = 1

// QueueForgeRefsVersion checks the working copy's origin against the reference's page.
const QueueForgeRefsVersion = 2

// ShowsReferences says the Agent that sent this envelope can show a queue item that carries a
// reference.
func (e Envelope) ShowsReferences() bool { return e.QueueRefs >= QueueRefsVersion }

// queueTidyVersion is the version of the tidy endpoint and the curator item this Control Plane
// speaks. An Agent that reports a later one still understands it.
const queueTidyVersion = 1

// ShowsTidy says the Agent that sent this envelope can tidy and takes a curator item.
func (e Envelope) ShowsTidy() bool { return e.QueueTidy >= queueTidyVersion }

// queuePRsVersion is the version of the PR snapshot endpoint this Control Plane speaks.
const queuePRsVersion = 1

// ReadsPRs says the Agent that sent this envelope answers the PR snapshot of a delivery.
func (e Envelope) ReadsPRs() bool { return e.QueuePRs >= queuePRsVersion }

// queueDeferVersion is the version of the turn starts and the defer relay this Control Plane
// reads.
const queueDeferVersion = 1

// ReadsDefers says the Agent that sent this envelope reports the turn starts a hand-back is
// checked against.
func (e Envelope) ReadsDefers() bool { return e.QueueDefer >= queueDeferVersion }

// queueSpaceVersion is the version of the queue create in a space this Control Plane speaks.
const queueSpaceVersion = 1

// RunsSpaces says the Agent that sent this envelope starts a queue's run in the space it names.
func (e Envelope) RunsSpaces() bool { return e.QueueSpace >= queueSpaceVersion }

// JobsRunning reports whether session-less work is in flight in the workspace.
func (e Envelope) JobsRunning() bool { return e.RepoJobs > 0 || e.ImageJobs > 0 }

// HoldsWorkspace reports whether anything in this read keeps the workspace from being
// idle-stopped: session-less work, or a session that HoldsWorkspace says must not be stopped.
func (e Envelope) HoldsWorkspace(bgMax time.Duration) bool {
	if e.JobsRunning() {
		return true
	}
	for _, s := range e.Sessions {
		if HoldsWorkspace(s, bgMax) {
			return true
		}
	}
	return false
}
