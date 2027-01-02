package sessionx

// The three levels of a project (ADR 0073 decision 5, note of 2027-01-02, #7626): its coordinator,
// a repository session that the coordinator started, and the workers of that one, which start
// nothing. The depth is read from what the Agent itself wrote (Meta.RepositorySessionOf and the
// lineage), never from what a caller sends, and a record that is missing or unreadable gives no
// right to start.

import (
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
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

// mayMergeNow is whether m is a repository session that may merge at this moment. When in doubt,
// it is not.
func mayMergeNow(m session.Meta) bool {
	project := repositorySessionOf(m)
	if project == "" {
		return false
	}
	p, err := projectx.Get(project)
	return err == nil && p.MayMerge()
}

// A project's starts are counted under the project, not under a session: the coordinator can be
// replaced while a create is in flight, and the count and that create's claim must not stay behind.
const projectStartsKey = "project:" // no session name has a colon

type projectStartCount struct {
	Count int `json:"count"`
}

var projectStarts = fstore.JSON[projectStartCount](paths.AgentStateDir, "project-starts", ".json")

// startsKey is where a start by parent is counted: its project for a coordinator, a former one
// included, and for a repository session; parent itself otherwise.
func startsKey(parent session.Meta) string {
	if parent.ProjectID != "" && (parent.CoordinatorKey != "" || repositorySessionOf(parent) != "") {
		return projectStartsKey + parent.ProjectID
	}
	return parent.Name
}

// startsOf is the count at key, beside spawnInflight's creates in flight.
func startsOf(key string) (int, error) {
	if project, ok := strings.CutPrefix(key, projectStartsKey); ok {
		v, _, err := projectStarts.Load(project)
		return v.Count, err
	}
	m, _ := session.ReadMeta(key)
	return m.ChildStarts, nil
}

// addStarts moves the count at key by delta, never below zero. counted is false when nothing was
// written. The caller holds spawnInflight.mu.
func addStarts(key string, delta int) (counted bool, err error) {
	if project, ok := strings.CutPrefix(key, projectStartsKey); ok {
		v, _, err := projectStarts.Load(project)
		if err != nil || v.Count+delta < 0 {
			return false, err
		}
		v.Count += delta
		if err := projectStarts.Write(project, v); err != nil {
			return false, err
		}
		return true, nil
	}
	_, counted, err = updateSessionMetaChecked(key, func(m *session.Meta) bool {
		if m.ChildStarts+delta < 0 {
			return false
		}
		m.ChildStarts += delta
		return true
	})
	return counted, err
}

// startsCounted is the count list_child_sessions shows m: the project's for a session of its tree.
func startsCounted(m session.Meta) int {
	if key := startsKey(m); key != m.Name {
		if n, err := startsOf(key); err == nil {
			return n
		}
		return session.SpawnStartsPerMember // unreadable: a create is refused too
	}
	return m.ChildStarts
}

// workerOf names the repository session a worker runs under, "" for any other session. It reads that
// session's record, so the name stays when it has left the list; a fork or a moved copy is no worker.
func workerOf(m session.Meta) string {
	if m.ProjectID == "" || m.OriginSession == "" || session.OriginOf(m) != session.OriginSession {
		return ""
	}
	over := parentMeta(m.OriginSession)
	if over.RepositorySessionOf != m.ProjectID {
		return ""
	}
	if over.Title != "" {
		return over.Title
	}
	return over.Name
}

// repositoryBlock is the text a repository session gets back after a compaction. It is kept apart
// from the first prompt: a session started without a task has none.
type repositoryBlock struct {
	Project string `json:"project"`
	Block   string `json:"block"`
}

var repositoryBlocks = fstore.JSON[repositoryBlock](paths.AgentStateDir, "session-project-role", ".json")
