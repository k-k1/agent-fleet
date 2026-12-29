package memoryx

import (
	"errors"
	"net/http"
	"slices"
	"strings"
)

// Memory across the repositories a project lists (ADR 0158 decision 14). A session of a project
// can use the memory of each of them, addressed by its id. What the list adds is about relevance,
// not protection: a session's shell can read the whole store.

// ListedRepos answers the base working copies that the project lists and that can be used now,
// wired by main. nil: this Agent has no projects.
var ListedRepos func(projectID string) []string

// agentMemRepoRef names a repository whose memory a session can use.
type agentMemRepoRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (p agentMemProject) ref() *agentMemRepoRef { return &agentMemRepoRef{ID: p.ID, Name: p.Display} }

// listed are the repositories the caller's project adds to its own one, in the project's order.
// It looks at each folder, so only what needs them asks. Not under agentMemMu.
func (c agentMemCaller) listed() []agentMemProject {
	if c.memberProject == "" || ListedRepos == nil {
		return nil
	}
	var out []agentMemProject
	for _, dir := range ListedRepos(c.memberProject) {
		p := agentMemProjectFor(dir)
		if p == nil || c.Project != nil && p.ID == c.Project.ID ||
			slices.ContainsFunc(out, func(o agentMemProject) bool { return o.ID == p.ID }) {
			continue
		}
		out = append(out, *p)
	}
	return out
}

func agentMemRefs(ps []agentMemProject) []agentMemRepoRef {
	out := make([]agentMemRepoRef, len(ps))
	for i, p := range ps {
		out[i] = *p.ref()
	}
	return out
}

func agentMemRefText(ps []agentMemProject) string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.ID + " (" + p.Display + ")"
	}
	return strings.Join(names, ", ")
}

// at is the caller as it acts on the repository with this id: that repository's scope is its
// project scope. An empty id leaves the caller as it is.
func (c agentMemCaller) at(scope, repo string) (agentMemCaller, string, error) {
	if repo == "" {
		return c, scope, nil
	}
	if scope == agentMemScopeUser {
		return c, scope, memoryErrf(http.StatusBadRequest, errCodeMemoryBadRequest,
			"scope \"user\" and a repository disagree: pass one of them")
	}
	if c.Project != nil && c.Project.ID == repo {
		return c, agentMemScopeProject, nil
	}
	for _, p := range c.listed() {
		if p.ID == repo {
			c.Project = &p
			return c, agentMemScopeProject, nil
		}
	}
	return c, scope, memoryErrf(http.StatusBadRequest, errCodeMemoryBadRequest,
		"repository is not the id of one this session can use; memory_index and memory_search show them")
}

// atWrite is at for a write. A session of a project that works in no repository has no scope a
// write could mean by itself.
func (c agentMemCaller) atWrite(scope, repo string) (agentMemCaller, string, error) {
	if repo == "" && scope != agentMemScopeUser && c.Project == nil && c.memberProject != "" {
		return c, scope, memoryErrf(http.StatusBadRequest, errCodeMemoryNoProject,
			"this session works in no repository: pass scope \"user\", or repository, one of: %s", agentMemRefText(c.listed()))
	}
	return c.at(scope, repo)
}

// agentMemReadListed reads name for a session: in its own scopes first, then, with neither a
// scope nor an id, in the repositories its project lists. A name that several of those hold is
// refused, so that a reader never gets one of them by chance.
func agentMemReadListed(c agentMemCaller, scope, repo, name string) (agentMemEntry, *agentMemRepoRef, error) {
	c, scope, err := c.at(scope, repo)
	if err != nil {
		return agentMemEntry{}, nil, err
	}
	e, err := agentMemRead(c, scope, name)
	if err == nil {
		return e, c.refFor(e.Scope), nil
	}
	if scope != "" || !agentMemIsNotFound(err) {
		return e, nil, err
	}
	var in []agentMemProject
	for _, p := range c.listed() {
		if agentMemHolds(c.in(p), name) {
			in = append(in, p)
		}
	}
	switch len(in) {
	case 0:
		return e, nil, err
	case 1:
		c = c.in(in[0])
		e, err = agentMemRead(c, agentMemScopeProject, name)
		return e, c.refFor(agentMemScopeProject), err
	}
	return e, nil, memoryErrf(http.StatusConflict, errCodeMemoryConflict,
		"several repositories of the project have a memory by that name; pass repository, one of: %s", agentMemRefText(in))
}

func (c agentMemCaller) in(p agentMemProject) agentMemCaller {
	c.Project = &p
	return c
}

// refFor names the repository of an answer in this scope. Only a session of a project needs it:
// for any other there is one repository it can mean.
func (c agentMemCaller) refFor(scope string) *agentMemRepoRef {
	if scope != agentMemScopeProject || c.Project == nil || c.memberProject == "" {
		return nil
	}
	return c.Project.ref()
}

func agentMemHolds(c agentMemCaller, name string) bool {
	agentMemMu.RLock()
	defer agentMemMu.RUnlock()
	_, ok, err := agentMemLoadOne(c, agentMemScopeProject, name)
	return ok || err != nil // a file that cannot be read is said by the read, not passed over
}

func agentMemIsNotFound(err error) bool {
	var ue *memoryUserErr
	return errors.As(err, &ue) && ue.Status == http.StatusNotFound
}
