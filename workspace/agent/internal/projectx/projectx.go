// Package projectx keeps the member's projects (ADR 0158): one piece of work across
// repositories, with a name, instructions and a list of repositories.
//
// It owns the definition, which is what the member wrote, and the record of a pause. Which session belongs to which
// project goes with the session's state (decision 8), and nothing here starts, stops or touches
// a session. The list of repositories is not an access limit (decision 1).
//
// "Project" already names two other things in this module: a repository's own configuration
// (internal/projcfg, internal/mcpproj) and a scope of memory (internal/memoryx). Neither is
// related to this one.
package projectx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxInstructions caps the instructions in bytes: every session that gets the block pays for
	// them in tokens.
	MaxInstructions = 16 * 1024
	// MaxName caps the name in characters.
	MaxName = 80
	// MaxRepos caps one project's list, and MaxProjects the member's projects. Both only bound
	// the work of a listing.
	MaxRepos    = 50
	MaxProjects = 200
)

var (
	ErrNotFound = errors.New("no such project")
	// ErrChanged means the project was saved by somebody else since the caller read it.
	ErrChanged              = errors.New("the project was changed since it was read")
	ErrBadName              = errors.New("the name must be one line of 1 to 80 characters")
	ErrBadInstructions      = errors.New("the instructions must be plain text")
	ErrInstructionsTooLarge = errors.New("the instructions are over 16 KiB")
	ErrTooManyRepos         = errors.New("a project lists at most 50 repositories")
	ErrTooManyProjects      = errors.New("there are too many projects")
	// ErrBusy means the save did not get its turn in time. Nothing was stored.
	ErrBusy = errors.New("another save took too long; nothing was stored")
)

// RepoError is a repository of the list that cannot be linked.
type RepoError struct {
	Folder string
	Reason RepoReason
}

// RepoReason says why a repository cannot be linked.
type RepoReason string

const (
	ReasonBadFolder RepoReason = "bad_folder" // not a folder name under ~/repos
	ReasonTwice     RepoReason = "twice"      // listed twice
	ReasonMissing   RepoReason = "missing"    // no working copy there
	ReasonWorktree  RepoReason = "worktree"   // a linked worktree, not a base working copy
	ReasonNoAnswer  RepoReason = "no_answer"  // git or svn could not read it, or took too long
	ReasonNoID      RepoReason = "no_id"      // nothing to recognise it by later
)

func (e *RepoError) Error() string { return fmt.Sprintf("repository %q: %s", e.Folder, e.Reason) }

// Project is what the member wrote, and whether it is paused.
type Project struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Instructions string `json:"instructions,omitempty"`
	Repos        []Repo `json:"repos,omitempty"`
	// Revision goes up by one with every save. An edit names the one it was made from.
	Revision  int64  `json:"revision"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	// Pause is the last pause of the project, nil when it never had one.
	Pause *Pause `json:"pause,omitempty"`
	// SessionsMayMerge is the member's permission for the repository sessions to merge. Written only
	// by the member's signed routes; absent is off.
	SessionsMayMerge bool `json:"sessionsMayMerge,omitempty"`
}

// Repo is one entry of the list: a base working copy and what it was when the member linked it.
type Repo struct {
	// Folder is the working copy's folder name under ~/repos.
	Folder string `json:"folder"`
	// WorkingCopyID is gitx.WorkingCopyID of the folder that was linked. It is new for every
	// clone, so the same id means the same folder without asking git.
	WorkingCopyID string   `json:"workingCopyId,omitempty"`
	Identity      Identity `json:"identity"`
}

// Draft is what a create or an edit writes.
type Draft struct {
	Name         string
	Instructions string
	Repos        []RepoRef
	// SessionsMayMerge is left as it is stored when nil: a writer that does not know of it must
	// neither give the permission nor take it back.
	SessionsMayMerge *bool
}

// RepoRef names a repository of a draft. An entry the project already has keeps its link unless
// Relink is set, so saving a new name does not accept a repository that was replaced meanwhile.
type RepoRef struct {
	Folder string
	Relink bool
}

// clean returns the draft as it is stored, or the first rule it breaks.
func (d Draft) clean() (Draft, error) {
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" || !utf8.ValidString(d.Name) || utf8.RuneCountInString(d.Name) > MaxName ||
		strings.ContainsFunc(d.Name, notInName) {
		return d, ErrBadName
	}
	d.Instructions = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(d.Instructions)
	if !utf8.ValidString(d.Instructions) || strings.ContainsFunc(d.Instructions, notInText) {
		return d, ErrBadInstructions
	}
	if strings.TrimSpace(d.Instructions) == "" {
		d.Instructions = ""
	}
	if len(d.Instructions) > MaxInstructions {
		return d, ErrInstructionsTooLarge
	}
	if len(d.Repos) > MaxRepos {
		return d, ErrTooManyRepos
	}
	seen := map[string]bool{}
	for _, r := range d.Repos {
		if seen[r.Folder] {
			return d, &RepoError{r.Folder, ReasonTwice}
		}
		seen[r.Folder] = true
	}
	return d, nil
}

// notInName reports the characters that would break the name out of its one line, or reorder the
// text around it: the name is put into a session's first prompt.
func notInName(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control)
}

// notInText reports the control characters that are not layout. The instructions are typed into a
// session's terminal, where an escape sequence would be a key press.
func notInText(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }

// link resolves the draft's repositories against the entries the project has. It asks git, so it
// runs outside the store's lock.
func (d Draft) link(ctx context.Context, have []Repo) ([]Repo, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	out := make([]Repo, len(d.Repos))
	errs := make([]error, len(d.Repos))
	old := make([]Repo, len(d.Repos))
	var todo []int
	for i, ref := range d.Repos {
		if at := slices.IndexFunc(have, func(r Repo) bool { return r.Folder == ref.Folder }); at >= 0 {
			old[i] = have[at]
			if !ref.Relink {
				out[i] = have[at]
				continue
			}
		}
		todo = append(todo, i)
	}
	folders := make([]string, len(todo))
	for n, i := range todo {
		folders[n] = d.Repos[i].Folder
	}
	looked := make([]bool, len(todo))
	eachWalk(folders, func(n int, walk time.Duration) (cut bool) {
		i := todo[n]
		r, cut, err := linkRepo(ctx, folders[n], old[i], walk)
		// A second look is for the history only. When it brings none, the first answer stands: the
		// time may have run out for what that had already found.
		if !looked[n] || err == nil && !cut {
			out[i], errs[i] = r, err
		}
		looked[n] = true
		return cut
	})
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

const (
	// requestTimeout bounds what one request asks git and svn, however many repositories it is
	// about. The Control Plane waits 30 s for the answer to a write.
	requestTimeout = 20 * time.Second
	// lookers is how many folders one request looks at in parallel: each may run git.
	lookers = 4
)

// each runs f for 0 to n-1, at most lookers at a time, and returns when all are done.
func each(n int, f func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, lookers)
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			f(i)
		}()
	}
	wg.Wait()
}

// List returns every project, in the order they were created.
func List() ([]Project, error) {
	f, err := load()
	return f.Projects, err
}

// Get returns one project.
func Get(id string) (Project, error) {
	f, err := load()
	if err != nil {
		return Project{}, err
	}
	i := f.index(id)
	if i < 0 {
		return Project{}, ErrNotFound
	}
	return f.Projects[i], nil
}

// Create stores a new project. Every repository of the draft has to be there.
func Create(ctx context.Context, d Draft) (Project, error) {
	d, err := d.clean()
	if err != nil {
		return Project{}, err
	}
	repos, err := d.link(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	id, err := newID()
	if err != nil {
		return Project{}, err
	}
	at := now().UTC().Format(time.RFC3339)
	p := Project{ID: id, Name: d.Name, Instructions: d.Instructions, Repos: repos, Revision: 1, CreatedAt: at, UpdatedAt: at}
	p.SessionsMayMerge = d.SessionsMayMerge != nil && *d.SessionsMayMerge
	err = change(ctx, func(f *file) error {
		if len(f.Projects) >= MaxProjects {
			return ErrTooManyProjects
		}
		f.Projects = append(f.Projects, p)
		return nil
	})
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

// Update replaces what the member wrote in the project that is at revision. Any other revision
// is ErrChanged: a Console tab opened before somebody else's edit must not undo it.
func Update(ctx context.Context, id string, revision int64, d Draft) (Project, error) {
	d, err := d.clean()
	if err != nil {
		return Project{}, err
	}
	old, err := Get(id)
	if err != nil {
		return Project{}, err
	}
	if old.Revision != revision {
		return Project{}, ErrChanged
	}
	repos, err := d.link(ctx, old.Repos)
	if err != nil {
		return Project{}, err
	}
	var p Project
	err = change(ctx, func(f *file) error {
		i := f.index(id)
		if i < 0 {
			return ErrNotFound
		}
		// Checked again under the lock: the entries kept above are those of this revision.
		if f.Projects[i].Revision != revision {
			return ErrChanged
		}
		p = f.Projects[i]
		p.Name, p.Instructions, p.Repos = d.Name, d.Instructions, repos
		if d.SessionsMayMerge != nil {
			p.SessionsMayMerge = *d.SessionsMayMerge
		}
		p.Revision++
		p.UpdatedAt = now().UTC().Format(time.RFC3339)
		f.Projects[i] = p
		return nil
	})
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

// Delete removes the project that is at revision. It touches no session and no working copy.
func Delete(ctx context.Context, id string, revision int64) error {
	return change(ctx, func(f *file) error {
		i := f.index(id)
		if i < 0 {
			return ErrNotFound
		}
		if f.Projects[i].Revision != revision {
			return ErrChanged
		}
		if p := f.Projects[i].Pause; p != nil {
			if p.InForce() {
				p.lift()
			}
			if f.Ended == nil {
				f.Ended = map[string]*Pause{}
			}
			f.Ended[id] = p
		}
		f.Projects = slices.Delete(f.Projects, i, i+1)
		return nil
	})
}

func newID() (string, error) { return randomID("prj_") }

func randomID(prefix string) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

// now is the clock; tests replace it.
var now = time.Now
