package projectx

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// MaxRequest bounds a write. The instructions are at most 16 KiB, but JSON may take six bytes
// for one of them, and the list of repositories comes on top.
const MaxRequest = 256 << 10

// writeTimeout is when a write that is not stored yet gives up. It ends before the 30 s the
// Control Plane waits: a write stored after that would have no audit row.
const writeTimeout = 25 * time.Second

// View is a project as the routes answer it: what the member wrote and what is in the folders
// now. How a repository is recognised stays in the store.
type View struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Instructions string     `json:"instructions"`
	Repos        []RepoView `json:"repos"`
	Revision     int64      `json:"revision"`
	CreatedAt    string     `json:"createdAt"`
	UpdatedAt    string     `json:"updatedAt"`
	// Pause is the last pause, left out when there was none.
	Pause            *PauseView `json:"pause,omitempty"`
	SessionsMayMerge bool       `json:"sessionsMayMerge"`
}

// PauseView is a pause as the routes answer it.
type PauseView struct {
	At string `json:"at"`
	// Lifted is when it ended, "" while the project is paused.
	Lifted string `json:"lifted"`
	// Stopping says that some of its sessions may still run.
	Stopping bool     `json:"stopping"`
	Stopped  []string `json:"stopped"`
}

func pauseView(p *Pause) *PauseView {
	if p == nil {
		return nil
	}
	return &PauseView{At: p.At, Lifted: p.Lifted, Stopping: p.Stopping, Stopped: append([]string{}, p.Stopped...)}
}

// RepoView is one entry of the list.
type RepoView struct {
	Folder string    `json:"folder"`
	State  RepoState `json:"state"`
	// cut: the history could not be read to its end, so more time may give another state.
	cut bool
}

type listResponse struct {
	Projects []View `json:"projects"`
}

// writeResponse is the answer to every write. The id is what the Control Plane audits, and
// nothing in it takes time to find out: the write is done, and an answer that waited for git
// could be given up on.
type writeResponse struct {
	ID string `json:"id"`
	// Revision is the one stored now, 0 after a delete.
	Revision int64 `json:"revision"`
}

type createRequest struct {
	Name         string        `json:"name"`
	Instructions string        `json:"instructions"`
	Repos        []repoRequest `json:"repos"`
	// SessionsMayMerge may be left out, which is off.
	SessionsMayMerge *bool `json:"sessionsMayMerge,omitempty"`
}

// updateRequest replaces everything the member wrote, so each part has to be there: a part left
// out by mistake would otherwise be erased.
type updateRequest struct {
	ID           string         `json:"id"`
	Revision     int64          `json:"revision"`
	Name         *string        `json:"name"`
	Instructions *string        `json:"instructions"`
	Repos        *[]repoRequest `json:"repos"`
	// SessionsMayMerge left out keeps what is stored (Draft).
	SessionsMayMerge *bool `json:"sessionsMayMerge,omitempty"`
}

type repoRequest struct {
	Folder string `json:"folder"`
	Relink bool   `json:"relink,omitempty"`
}

type deleteRequest struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

func draft(name, instructions string, repos []repoRequest) Draft {
	d := Draft{Name: name, Instructions: instructions}
	for _, r := range repos {
		d.Repos = append(d.Repos, RepoRef(r))
	}
	return d
}

// views answers the projects with the state of their repositories. Entries that are the same in
// everything a verdict depends on are looked at once. Nothing more is looked at once the caller
// has gone.
func views(caller context.Context, ps []Project) []View {
	ctx, cancel := context.WithTimeout(caller, requestTimeout)
	defer cancel()
	index := map[string]int{}
	var entries []Repo
	at := func(r Repo) int {
		id := r.Identity
		key := strings.Join(append([]string{r.Folder, r.WorkingCopyID, id.VCS, id.Remote}, id.Roots...), "\x00")
		i, ok := index[key]
		if !ok {
			i = len(entries)
			index[key] = i
			entries = append(entries, r)
		}
		return i
	}
	out := make([]View, 0, len(ps))
	var where [][]int
	for _, p := range ps {
		v := View{ID: p.ID, Name: p.Name, Instructions: p.Instructions, Repos: []RepoView{},
			Revision: p.Revision, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Pause: pauseView(p.Pause),
			SessionsMayMerge: p.SessionsMayMerge}
		var is []int
		for _, r := range p.Repos {
			v.Repos = append(v.Repos, RepoView{Folder: r.Folder})
			is = append(is, at(r))
		}
		out, where = append(out, v), append(where, is)
	}
	states, cuts := make([]RepoState, len(entries)), make([]bool, len(entries))
	var todo []int
	for i, r := range entries {
		if caller.Err() != nil {
			return nil
		}
		state, known := r.quickState()
		if states[i] = state; !known {
			todo = append(todo, i)
		}
	}
	folders := make([]string, len(todo))
	for n, i := range todo {
		folders[n] = entries[i].Folder
	}
	eachWalk(folders, func(n int, walk time.Duration) (cut bool) {
		i := todo[n]
		states[i] = RepoUnconfirmed
		if ctx.Err() == nil {
			states[i], cut = entries[i].lookState(ctx, walk)
		}
		cuts[i] = cut
		return cut
	})
	for p, is := range where {
		for r, i := range is {
			out[p].Repos[r].State, out[p].Repos[r].cut = states[i], cuts[i]
		}
	}
	return out
}

// HandleList is GET /projects.
func HandleList(w http.ResponseWriter, r *http.Request) {
	ps, err := List()
	if err != nil {
		writeError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, listResponse{Projects: views(r.Context(), ps)})
}

// HandleCreate is POST /projects/create. Like the other two writes it is the member's own act:
// what a project says goes into the first prompt of every session started from it, so a session
// must not be able to write it. The route is registered behind memberorigin.Require, and the id
// is in the body because a signed path has to be literal.
func HandleCreate(w http.ResponseWriter, r *http.Request) {
	var q createRequest
	if !decode(w, r, &q) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), writeTimeout)
	defer cancel()
	d := draft(q.Name, q.Instructions, q.Repos)
	d.SessionsMayMerge = q.SessionsMayMerge
	p, err := Create(ctx, d)
	answer(w, http.StatusCreated, p, err)
}

// HandleUpdate is POST /projects/update.
func HandleUpdate(w http.ResponseWriter, r *http.Request) {
	var q updateRequest
	if !decode(w, r, &q) {
		return
	}
	if q.Name == nil || q.Instructions == nil || q.Repos == nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "name, instructions and repos are all required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), writeTimeout)
	defer cancel()
	d := draft(*q.Name, *q.Instructions, *q.Repos)
	d.SessionsMayMerge = q.SessionsMayMerge
	p, err := Update(ctx, q.ID, q.Revision, d)
	answer(w, http.StatusOK, p, err)
}

// HandleDelete is POST /projects/delete.
func HandleDelete(w http.ResponseWriter, r *http.Request) {
	var q deleteRequest
	if !decode(w, r, &q) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), writeTimeout)
	defer cancel()
	answer(w, http.StatusOK, Project{ID: q.ID}, Delete(ctx, q.ID, q.Revision))
}

// PauseResponse is the answer to a pause and to its end.
type PauseResponse struct {
	ID       string    `json:"id"`
	Revision int64     `json:"revision"`
	Pause    PauseView `json:"pause"`
}

// AnswerPause answers a request that paused the project or lifted its pause.
func AnswerPause(w http.ResponseWriter, p Project, err error) {
	if err != nil {
		writeError(w, err)
		return
	}
	out := PauseResponse{ID: p.ID, Revision: p.Revision}
	if v := pauseView(p.Pause); v != nil {
		out.Pause = *v
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func answer(w http.ResponseWriter, status int, p Project, err error) {
	if err != nil {
		writeError(w, err)
		return
	}
	httpx.WriteJSON(w, status, writeResponse{ID: p.ID, Revision: p.Revision})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if serr := httpx.DecodeStrictJSON(r, v, MaxRequest); serr != nil {
		httpx.WriteErr(w, serr.Status, serr.Code, serr.Message)
		return false
	}
	return true
}

type repoErrorResponse struct {
	Error repoErrorBody `json:"error"`
}

type repoErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Folder  string `json:"folder"`
}

func writeError(w http.ResponseWriter, err error) {
	var re *RepoError
	if errors.As(err, &re) {
		httpx.WriteJSON(w, http.StatusUnprocessableEntity, repoErrorResponse{Error: repoErrorBody{
			Code: "project_repo_" + string(re.Reason), Message: re.Error(), Folder: re.Folder,
		}})
		return
	}
	for _, e := range []struct {
		err    error
		status int
		code   string
	}{
		{ErrNotFound, http.StatusNotFound, "project_not_found"},
		{ErrChanged, http.StatusConflict, "project_changed"},
		{ErrBadName, http.StatusBadRequest, "project_bad_name"},
		{ErrBadInstructions, http.StatusBadRequest, "project_bad_instructions"},
		{ErrInstructionsTooLarge, http.StatusBadRequest, "project_instructions_too_large"},
		{ErrTooManyRepos, http.StatusBadRequest, "project_too_many_repos"},
		{ErrBusy, http.StatusServiceUnavailable, "projects_busy"},
		{ErrTooManyProjects, http.StatusConflict, "too_many_projects"},
	} {
		if errors.Is(err, e.err) {
			httpx.WriteErr(w, e.status, e.code, e.err.Error())
			return
		}
	}
	httpx.WriteErr(w, http.StatusInternalServerError, "projects_unavailable", err.Error())
}
