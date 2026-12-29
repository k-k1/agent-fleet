package projectx

import (
	"errors"
	"net/http"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// MaxRequest bounds a write. The instructions are at most 16 KiB, but JSON may take six bytes
// for one of them, and the list of repositories comes on top.
const MaxRequest = 256 << 10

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
}

// RepoView is one entry of the list.
type RepoView struct {
	Folder string    `json:"folder"`
	State  RepoState `json:"state"`
}

type listResponse struct {
	Projects []View `json:"projects"`
}

type projectResponse struct {
	Project View `json:"project"`
}

type deleteResponse struct {
	Deleted string `json:"deleted"`
}

// writeRequest is the body of a create, and with id and revision of an update.
type writeRequest struct {
	ID           string        `json:"id,omitempty"`
	Revision     int64         `json:"revision,omitempty"`
	Name         string        `json:"name"`
	Instructions string        `json:"instructions"`
	Repos        []repoRequest `json:"repos"`
}

type repoRequest struct {
	Folder string `json:"folder"`
	Relink bool   `json:"relink,omitempty"`
}

type deleteRequest struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

func (q writeRequest) draft() Draft {
	d := Draft{Name: q.Name, Instructions: q.Instructions}
	for _, r := range q.Repos {
		d.Repos = append(d.Repos, RepoRef(r))
	}
	return d
}

// lookers is how many folders are looked at in parallel for one answer: each may run git.
const lookers = 4

// views answers the projects with the state of their repositories. An entry several projects
// share is looked at once.
func views(ps []Project) []View {
	type key struct{ folder, id, remote string }
	keyOf := func(r Repo) key { return key{r.Folder, r.WorkingCopyID, r.Identity.Remote} }
	states := map[key]*RepoState{}
	var wg sync.WaitGroup
	slots := make(chan struct{}, lookers)
	for _, p := range ps {
		for _, r := range p.Repos {
			if states[keyOf(r)] != nil {
				continue
			}
			state := new(RepoState)
			states[keyOf(r)] = state
			wg.Add(1)
			go func() {
				defer wg.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				*state = r.State()
			}()
		}
	}
	wg.Wait()
	out := make([]View, 0, len(ps))
	for _, p := range ps {
		v := View{ID: p.ID, Name: p.Name, Instructions: p.Instructions, Repos: []RepoView{},
			Revision: p.Revision, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt}
		for _, r := range p.Repos {
			v.Repos = append(v.Repos, RepoView{Folder: r.Folder, State: *states[keyOf(r)]})
		}
		out = append(out, v)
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
	httpx.WriteJSON(w, http.StatusOK, listResponse{Projects: views(ps)})
}

// HandleCreate is POST /projects/create. Like the other two writes it is the member's own act:
// what a project says goes into the first prompt of every session started from it, so a session
// must not be able to write it. The route is registered behind memberorigin.Require, and the id
// is in the body because a signed path has to be literal.
func HandleCreate(w http.ResponseWriter, r *http.Request) {
	var q writeRequest
	if !decode(w, r, &q) {
		return
	}
	if q.ID != "" || q.Revision != 0 {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "a new project has no id and no revision")
		return
	}
	answer(w, http.StatusCreated)(Create(q.draft()))
}

// HandleUpdate is POST /projects/update.
func HandleUpdate(w http.ResponseWriter, r *http.Request) {
	var q writeRequest
	if !decode(w, r, &q) {
		return
	}
	answer(w, http.StatusOK)(Update(q.ID, q.Revision, q.draft()))
}

// HandleDelete is POST /projects/delete.
func HandleDelete(w http.ResponseWriter, r *http.Request) {
	var q deleteRequest
	if !decode(w, r, &q) {
		return
	}
	if err := Delete(q.ID, q.Revision); err != nil {
		writeError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, deleteResponse{Deleted: q.ID})
}

func answer(w http.ResponseWriter, status int) func(Project, error) {
	return func(p Project, err error) {
		if err != nil {
			writeError(w, err)
			return
		}
		httpx.WriteJSON(w, status, projectResponse{Project: views([]Project{p})[0]})
	}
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
		{ErrTooManyProjects, http.StatusConflict, "too_many_projects"},
	} {
		if errors.Is(err, e.err) {
			httpx.WriteErr(w, e.status, e.code, e.err.Error())
			return
		}
	}
	httpx.WriteErr(w, http.StatusInternalServerError, "projects_unavailable", err.Error())
}
