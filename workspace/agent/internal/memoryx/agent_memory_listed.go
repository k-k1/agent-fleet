package memoryx

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Memory across the repositories a project lists (ADR 0158 decision 14). A session of a project
// can use the memory of each of them, addressed by its id. What the list adds is about relevance,
// not protection: a session's shell can read the whole store.

// ListedRepo is a base working copy that a project lists. Still says whether its folder holds the
// same one yet.
type ListedRepo struct {
	Dir   string
	Still func() bool
}

// Wired by main; nil: this Agent has no projects. ListedRepos answers the copies that the project
// lists and that can be used now. ProjectExists tells a project from the id of a deleted one,
// which its sessions keep.
var (
	ListedRepos   func(ctx context.Context, projectID string) []ListedRepo
	ProjectExists func(projectID string) bool
)

// agentMemListedRepo is a repository that the caller's project adds.
type agentMemListedRepo struct {
	agentMemProject
	still func() bool
}

// agentMemListedTimeout ends the look at the listed folders before the tool that asked gives up
// (15 s), so that it still gets the answer without the slow ones.
const agentMemListedTimeout = 10 * time.Second

// agentMemRepoRef names a repository whose memory a session can use.
type agentMemRepoRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (p agentMemProject) ref() *agentMemRepoRef { return &agentMemRepoRef{ID: p.ID, Name: p.Display} }

func (c agentMemCaller) context() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// listed are the repositories the caller's project adds to its own one, in the project's order.
// It looks at each folder, so only what needs them asks. Not under agentMemMu.
func (c agentMemCaller) listed() []agentMemListedRepo {
	if c.memberProject == "" || ListedRepos == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(c.context(), agentMemListedTimeout)
	defer cancel()
	var out []agentMemListedRepo
	for _, r := range ListedRepos(ctx, c.memberProject) {
		p := agentMemProjectFor(r.Dir)
		if p == nil || c.Project != nil && p.ID == c.Project.ID ||
			slices.ContainsFunc(out, func(o agentMemListedRepo) bool { return o.ID == p.ID }) {
			continue
		}
		out = append(out, agentMemListedRepo{agentMemProject: *p, still: r.Still})
	}
	// Asked after every id was read from its folder, which can wait for git: a copy put there
	// meanwhile, or taken off the list, is not listed.
	return agentMemDropGone(out, func(p agentMemListedRepo) bool { return !p.still() })
}

// agentMemDropGone drops the repositories that are gone from the project, as it is at one moment.
// They are asked one by one, and an edit in between could keep one of two that it removes. A pass
// that finds nothing gone proves that all that are left were listed when it began.
func agentMemDropGone[T any](all []T, gone func(T) bool) []T {
	for {
		n := len(all)
		if all = slices.DeleteFunc(all, gone); len(all) == n {
			return all
		}
	}
}

func agentMemRefs(ps []agentMemListedRepo) []agentMemRepoRef {
	out := make([]agentMemRepoRef, len(ps))
	for i, p := range ps {
		out[i] = *p.ref()
	}
	return out
}

func agentMemRefText(ps []agentMemListedRepo) string {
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
	if scope != "" && scope != agentMemScopeProject {
		_, err := agentMemScopeDir(scope, c)
		return c, scope, err
	}
	if c.Project != nil && c.Project.ID == repo {
		return c, agentMemScopeProject, nil
	}
	listed := c.listed()
	if err := c.context().Err(); err != nil {
		return c, scope, err // the tool gave up and may ask again: nothing may be written for it now
	}
	for _, p := range listed {
		if p.ID == repo {
			return c.in(p), agentMemScopeProject, nil
		}
	}
	return c, scope, agentMemNotListed()
}

func agentMemNotListed() error {
	return memoryErrf(http.StatusBadRequest, errCodeMemoryBadRequest,
		"repository is not the id of one this session can use; memory_index and memory_search show them")
}

// stillListed fails once the repository that c was put on is no longer one of its project.
func (c agentMemCaller) stillListed() error {
	if c.still != nil && !c.still() {
		return agentMemNotListed()
	}
	return nil
}

// lockForWrite takes the locks of a write. Waiting for them can take long, so what let the write
// through is asked again under them: a request that is gone, or a repository that is no longer
// listed, writes nothing.
func (c agentMemCaller) lockForWrite() (unlock func(), err error) {
	agentMemMu.Lock()
	memorySnapshotMu.Lock()
	unlock = func() {
		memorySnapshotMu.Unlock()
		agentMemMu.Unlock()
	}
	if err = c.stillListed(); err == nil {
		err = c.context().Err() // last: the check before it reads files, which can take long too
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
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
	var in []agentMemListedRepo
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

func (c agentMemCaller) in(p agentMemListedRepo) agentMemCaller {
	c.Project, c.still = &p.agentMemProject, p.still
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
	if c.stillListed() != nil {
		return false
	}
	_, ok, err := agentMemLoadOne(c, agentMemScopeProject, name)
	return ok || err != nil // a file that cannot be read is said by the read, not passed over
}

func agentMemIsNotFound(err error) bool {
	var ue *memoryUserErr
	return errors.As(err, &ue) && ue.Status == http.StatusNotFound
}
