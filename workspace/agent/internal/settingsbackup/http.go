package settingsbackup

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"syscall"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

// What goes into a copy, as read by the two writes that make one and by the route an import calls
// first.

var (
	errPrefsNotJSON = errors.New("the preferences are not JSON")
	errPrefsBlank   = errors.New("the preferences file is blank")
)

// prefsProblem says why what ReadForWrite answered is not what the member saved, if it is not. A
// save reads a blank file as empty and writes over it; a copy of it would say there was nothing.
func prefsProblem(prefs map[string]any, broken []byte) error {
	if broken != nil {
		return errPrefsNotJSON
	}
	if len(prefs) > 0 {
		return nil
	}
	b, err := os.ReadFile(uiprefs.Path())
	if errors.Is(err, os.ErrNotExist) { // nothing was ever saved
		return nil
	}
	if err == nil && len(bytes.TrimSpace(b)) == 0 {
		return errPrefsBlank
	}
	return err
}

// BeforePrefs is the check of a preferences save that turns prev into next. The caller holds
// uiprefs.Lock and passes what ReadForWrite answered.
func BeforePrefs(prev map[string]any, broken []byte, next map[string]any) (done func()) {
	in, err := userinstr.Read()
	err = errors.Join(err, prefsProblem(prev, broken))
	before := State{Prefs: prev, Instructions: in, Err: err}
	after := before
	after.Prefs = next
	return Change(before, after)
}

// BeforeInstructions is the same check for a save of the instructions, called by
// userinstr.Edit under its lock. The preferences are read without theirs: the file is replaced whole.
func BeforeInstructions(old, next userinstr.State) (done func()) {
	prefs, broken, err := uiprefs.ReadForWrite()
	if err == nil {
		err = prefsProblem(prefs, broken)
	}
	before := State{Prefs: prefs, Instructions: old, Err: err}
	after := before
	after.Instructions = next
	return Change(before, after)
}

// ReadStored is the preferences as they were saved. Unlike uiprefs.Read, a file that cannot be read
// is an error: a comparison or a download must not take it for an empty one.
func ReadStored() (map[string]any, error) {
	defer uiprefs.Lock()()
	prefs, broken, err := uiprefs.ReadForWrite()
	if err == nil {
		err = prefsProblem(prefs, broken)
	}
	return prefs, err
}

// CopyBefore copies what the Agent holds ahead of a write that replaces much at once. An error
// refuses that write.
func CopyBefore(reason string) (name string, err error) {
	defer Serialize()()
	defer uiprefs.Lock()()
	prefs, broken, err := uiprefs.ReadForWrite()
	if err == nil {
		err = prefsProblem(prefs, broken)
	}
	in, ierr := userinstr.Read()
	return Before(reason, State{Prefs: prefs, Instructions: in, Err: errors.Join(err, ierr)})
}

// wire is the GET and POST /settings-backup response (the Console's `SettingsBackups`).
type wire struct {
	Dir    string   `json:"dir"`
	Copies []Copy   `json:"copies"`
	Failed *Failure `json:"failed,omitempty"`
	// Made names the copy a POST made: what an import waits for before it writes.
	Made string `json:"made,omitempty"`
}

func writeStatus(w http.ResponseWriter, made string) {
	copies, failed, err := Status()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", "the copies could not be listed")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wire{Dir: Dir(), Copies: copies, Failed: failed, Made: made})
}

func HandleGet(w http.ResponseWriter, r *http.Request) { writeStatus(w, "") }

// HandlePost makes the copy that comes before an import: the Console writes an import
// through the saves a member's own editing uses, so it asks for the copy first and stops when there
// is none. The route is behind memberorigin.Require: each call can push an older copy out.
func HandlePost(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&req) != nil || req.Reason != ReasonImport {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the reason must be import")
		return
	}
	made, err := CopyBefore(req.Reason)
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "backup_failed", "no copy of the settings could be made")
		return
	}
	writeStatus(w, made)
}

// maxScanBytes bounds what one download asks to have scanned, and maxCopyBytes what a copy is read
// up to: a copy is the preferences and the instructions, each far smaller.
const (
	maxScanBytes = 1 << 20
	maxCopyBytes = 1 << 20
)

// HandleScan answers which of the named values the secret scan flags, for the download a member
// makes by hand: the same rules as the copies, over what the Control Plane holds too. It reads
// nothing and writes nothing.
func HandleScan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Values map[string]any `json:"values"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxScanBytes)).Decode(&req) != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the values could not be read")
		return
	}
	out := []string{}
	for k, v := range req.Values {
		if flagged(k, v) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	httpx.WriteJSON(w, http.StatusOK, scanWire{Flagged: out})
}

// scanWire is the POST /settings-scan response.
type scanWire struct {
	Flagged []string `json:"flagged"`
}

// HandleCopy answers one copy as it is on disk, for the restore screen. A session can write the
// folder, so the content is untrusted, and only a name list() would show is read.
func HandleCopy(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if _, ok := parseName(name); !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "that is not a copy")
		return
	}
	b, err := readCopy(Dir(), name)
	if errors.Is(err, os.ErrNotExist) {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "the copy is gone")
		return
	}
	if err != nil || !json.Valid(b) {
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", "the copy could not be read")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, copyWire{Text: string(b)})
}

// copyWire is the GET /settings-backup/copy response. The file goes as text: it is parsed by the
// screen the way a file the member picks is.
type copyWire struct {
	Text string `json:"text"`
}

// readCopy reads a plain file of a copy's size in the copies' own folder: not through a link or a
// pipe put under the folder's name or a copy's.
func readCopy(dir, name string) ([]byte, error) {
	root, err := openPlainDir(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	at, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !at.Mode().IsRegular() || at.Size() > maxCopyBytes {
		return nil, errors.New("not a copy")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(at, fi) {
		return nil, errors.Join(err, errors.New("not a copy"))
	}
	return io.ReadAll(io.LimitReader(f, maxCopyBytes))
}

// openPlainDir opens dir itself: a link in its place is refused, also one swapped in between the
// look and the open.
func openPlainDir(dir string) (*os.Root, error) {
	at, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !at.IsDir() {
		return nil, errors.New("not the copies' folder")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if fi, err := root.Stat("."); err != nil || !os.SameFile(at, fi) {
		root.Close()
		return nil, errors.Join(err, errors.New("not the copies' folder"))
	}
	return root, nil
}
