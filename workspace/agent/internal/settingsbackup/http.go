package settingsbackup

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

// What goes into a copy, as read by the two writes that make one and by the route an import calls
// first.

var errPrefsNotJSON = errors.New("the preferences are not JSON")

// BeforePrefs is the check of a preferences save that turns prev into next. The caller holds
// uiprefs.Lock and passes what ReadForWrite answered.
func BeforePrefs(prev map[string]any, broken []byte, next map[string]any) (done func()) {
	in, err := userinstr.Read()
	if broken != nil {
		err = errPrefsNotJSON
	}
	before := State{Prefs: prev, Instructions: in, Err: err}
	after := before
	after.Prefs = next
	return Change(before, after)
}

// BeforeInstructions is the same check for a save of the instructions, called by
// userinstr.Edit under its lock. The preferences are read without theirs: the file is replaced whole.
func BeforeInstructions(old, next userinstr.State) (done func()) {
	prefs, broken, err := uiprefs.ReadForWrite()
	if err == nil && broken != nil {
		err = errPrefsNotJSON
	}
	before := State{Prefs: prefs, Instructions: old, Err: err}
	after := before
	after.Instructions = next
	return Change(before, after)
}

// CopyBefore copies what the Agent holds ahead of a write that replaces much at once. An error
// refuses that write.
func CopyBefore(reason string) error {
	defer uiprefs.Lock()()
	prefs, broken, err := uiprefs.ReadForWrite()
	if err == nil && broken != nil {
		err = errPrefsNotJSON
	}
	in, ierr := userinstr.Read()
	return Before(reason, State{Prefs: prefs, Instructions: in, Err: errors.Join(err, ierr)})
}

// wire is the GET and POST /settings-backup response (the Console's `SettingsBackups`).
type wire struct {
	Dir    string   `json:"dir"`
	Copies []Copy   `json:"copies"`
	Failed *Failure `json:"failed,omitempty"`
}

func writeStatus(w http.ResponseWriter) {
	copies, failed, err := Status()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", "the copies could not be listed")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wire{Dir: Dir(), Copies: copies, Failed: failed})
}

func HandleGet(w http.ResponseWriter, r *http.Request) { writeStatus(w) }

// HandlePost makes the copy that comes before an import: the Console writes an import
// through the saves a member's own editing uses, so it asks for the copy first and stops when there
// is none. It is unsigned, as it changes no setting.
func HandlePost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&req) != nil || req.Reason != ReasonImport {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the reason must be import")
		return
	}
	if err := CopyBefore(req.Reason); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "backup_failed", "no copy of the settings could be made")
		return
	}
	writeStatus(w)
}
