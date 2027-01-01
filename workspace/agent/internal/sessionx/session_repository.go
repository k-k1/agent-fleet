package sessionx

// The three levels of a project (ADR 0073 decision 5, note of 2027-01-02, #7626): its coordinator,
// a repository session that the coordinator started, and the workers of that one, which start
// nothing. The depth is read from what the Agent itself wrote (Meta.RepositorySessionOf and the
// lineage), never from what a caller sends, and a record that is missing or unreadable gives no
// right to start.

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// repositorySessionOf is the project in which m may start workers although a session started it,
// "" for none. The mark alone is not enough: the session has to belong to that project still, and
// the record of the coordinator that started it has to be there. A replaced or archived coordinator
// is such a record; a deleted one is not.
func repositorySessionOf(m session.Meta) string {
	project := m.RepositorySessionOf
	if project == "" || project != m.ProjectID || session.OriginOf(m) != session.OriginSession || m.OriginSession == m.Name {
		return ""
	}
	above, st := session.ReadMetaState(m.OriginSession)
	if st != session.MetaOK || above.ProjectID != project || session.InUnattendedChain(above) {
		return ""
	}
	if _, err := projectx.Get(project); err != nil {
		return ""
	}
	return project
}

// parentMeta is name's record, the zero Meta when it cannot be read.
func parentMeta(name string) session.Meta {
	m, st := session.ReadMetaState(name)
	if st != session.MetaOK {
		return session.Meta{}
	}
	return m
}

// startsRoot is the session whose count of starts (Meta.ChildStarts) a start by parent goes on: the
// root of its tree. For a repository session that is the project's coordinator now, as that is the
// one its member writes to, and the one that started it while there is no other.
func startsRoot(parent session.Meta) string {
	project := repositorySessionOf(parent)
	if project == "" {
		return parent.Name
	}
	// The last one appointed, current or not: its count has those before it (carryStarts).
	if ref, err := readCoordinatorRef(project); err == nil && ref.Session != "" {
		if _, ok := session.ReadMeta(ref.Session); ok {
			return ref.Session
		}
	}
	return parent.OriginSession
}

// startsCounted is the count a session's own starts go against, for its row in the session list.
func startsCounted(m session.Meta) int {
	if m.RepositorySessionOf != "" {
		if root := startsRoot(m); root != m.Name {
			above, _ := session.ReadMeta(root)
			return above.ChildStarts
		}
	}
	return m.ChildStarts
}
