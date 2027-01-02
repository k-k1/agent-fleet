package notice

import "github.com/k-k1/agent-fleet/workspace/agent/internal/session"

// Origin roots: which group a notification belongs to, by who is at the top of the chain that
// started the session. The Control Plane's push preferences switch on these exact strings; one it
// does not know reads there as own, so a newer Agent never silences an older Control Plane.
const (
	OriginRootOwn      = "own"
	OriginRootAutorun  = "autorun"
	OriginRootSchedule = "schedule"
	// OriginRootProject is a project's coordinator (child false) and the sessions below it.
	OriginRootProject = "project"
	// OriginRootAssistant is what the Assistant itself says. Its threads are ordinary sessions.
	OriginRootAssistant = "assistant"
)

// ProjectName answers the name of a project that still exists. projectx sets it: importing that
// package here would be a cycle. Unset or false, no session counts as a project's.
var ProjectName func(id string) (string, bool)

// Origin is where a session's notifications belong.
type Origin struct {
	Root string
	// Child is true for a session started by another session; for a project's, for every session
	// below its coordinator.
	Child bool
	// Project is the project's name, under Root project only.
	Project string
}

// OriginOf answers the origin of the session name. It follows origin=session edges only, like the
// Console's sessionAutoKind: a handoff the member launched keeps origin "user" and ends the walk as
// the member's own. A missing parent or a cycle ends the walk as own with child true, never a guess
// at an unattended root.
func OriginOf(name string) Origin {
	return originWalk(name, func(n string) (session.Meta, bool) { return session.ReadMeta(n) }, ProjectName)
}

func originWalk(name string, read func(string) (session.Meta, bool), project func(string) (string, bool)) Origin {
	m, ok := read(name)
	if !ok {
		return Origin{Root: OriginRootOwn}
	}
	child := m.Origin == session.OriginSession
	seen := map[string]bool{name: true}
	self := true
	for {
		// A coordinator stays one here after it is replaced: it still collects what it started.
		// RepositorySessionOf is only ever written by a coordinator and outlives its archive.
		coordinator := m.CoordinatorKey != ""
		if m.ProjectID != "" && (coordinator || m.RepositorySessionOf == m.ProjectID) && project != nil {
			if title, ok := project(m.ProjectID); ok {
				return Origin{Root: OriginRootProject, Child: !(self && coordinator), Project: title}
			}
		}
		// A recreated repository session, seen from a worker: see Meta.NoticeProject.
		if !self && m.NoticeProject != "" && project != nil {
			if title, ok := project(m.NoticeProject); ok {
				return Origin{Root: OriginRootProject, Child: true, Project: title}
			}
		}
		self = false
		switch m.Origin {
		case session.OriginQueue:
			return Origin{Root: OriginRootAutorun, Child: child}
		case session.OriginSchedule:
			return Origin{Root: OriginRootSchedule, Child: child}
		case session.OriginSession:
		default:
			return Origin{Root: OriginRootOwn, Child: child}
		}
		parent := m.OriginSession
		if parent == "" || seen[parent] {
			return Origin{Root: OriginRootOwn, Child: child}
		}
		seen[parent] = true
		pm, ok := read(parent)
		if !ok {
			return Origin{Root: OriginRootOwn, Child: child}
		}
		m = pm
	}
}
