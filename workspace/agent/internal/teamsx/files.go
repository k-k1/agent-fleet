package teamsx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Files attached to a post (ADR 0154 decision 9). Teams attaches a file by reference, so it is put
// into the channel's own folder first, and only after the member approved the post.

const (
	// filesScope reaches every file the member can open. Microsoft refuses a channel's folder with
	// less (seen 2026-12-23), so nothing here reads, lists, replaces or deletes a file.
	filesScope = "Files.ReadWrite.All"

	maxFiles     = 5
	maxFileBytes = 20 << 20 // of one post together
	maxFileName  = 200
	// uploadBudget is for all files of a post; the CLI's own limit for the call has to be above it.
	uploadBudget = 90 * time.Second
	// workFolder is where sessions keep throwaway files, reports among them: the one hidden folder
	// files are taken from.
	workFolder = ".af-work"
)

// OpenFile opens a file the way the Console's file view does, with its refusals, and names it as that
// view does. The Agent sets it at start: the file view's package imports this one.
var OpenFile = func(string) (*os.File, string, error) { return nil, "", errors.New("not available") }

var uploadClient = &http.Client{
	Timeout:       uploadBudget,
	Transport:     postTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var (
	errFilesOff     = postError{http.StatusForbidden, "teams_files_off", "attaching files is switched off for this tenant. Only a tenant administrator can allow it. Nothing was posted. You can post without files"}
	errNoFiles      = postError{http.StatusForbidden, "teams_files_not_granted", "the member's Teams sign-in does not include attaching files. The member has to connect Teams again in Settings. Nothing was posted. You can post without files"}
	errFilesRun     = postError{http.StatusForbidden, "teams_files_need_card", "a scheduled run that posts without a confirmation cannot attach files. Nothing was posted"}
	errFilesChanged = postError{http.StatusConflict, "teams_file_changed", "an attached file changed after the member was asked. Nothing was uploaded or posted. Leave the file alone and ask again"}
	errFilesFolder  = postError{http.StatusBadGateway, "teams_files_no_folder", "the channel's folder for files could not be opened with this account. Nothing was posted. You can post without files"}
)

// attachment is one file as it was when the member was asked.
type attachment struct {
	mcpreg.HeldFile
	sum [sha256.Size]byte
}

// folder is where a channel keeps its files.
type folder struct{ drive, item string }

// uploaded is a file in that folder, as a message refers to it.
type uploaded struct{ id, name, url string }

// mayAttach checks what mayPost does not: the grant and the tenant's switch for files.
func mayAttach(ctx context.Context, g secrets.TeamsGrant) error {
	if !hasScope(g.Scope, filesScope) {
		return errNoFiles
	}
	app, err := readApp(ctx)
	if err != nil {
		return postError{http.StatusBadGateway, "teams_post_not_checked", "Agent Fleet could not check whether attaching files is allowed. Nothing was posted"}
	}
	if !app.Files {
		return errFilesOff
	}
	return nil
}

// readFiles reads what the paths name, for the card.
func readFiles(paths []string) ([]attachment, error) {
	if len(paths) > maxFiles {
		return nil, inputError(fmt.Sprintf("at most %d files fit in one post", maxFiles))
	}
	var out []attachment
	left, names := int64(maxFileBytes), map[string]bool{}
	for _, p := range paths {
		b, shown, err := readFile(p, left)
		if err != nil {
			return nil, err
		}
		name := path.Base(shown)
		if err := checkFileName(name); err != nil {
			return nil, err
		}
		if fold := strings.ToLower(name); names[fold] {
			return nil, inputError(fmt.Sprintf("two files are named %q; rename one", name))
		} else {
			names[fold] = true
		}
		left -= int64(len(b))
		out = append(out, attachment{mcpreg.HeldFile{Name: name, Path: shown, Size: int64(len(b))}, sha256.Sum256(b)})
	}
	return out, nil
}

func readFile(p string, max int64) (_ []byte, shown string, _ error) {
	f, shown, err := OpenFile(p)
	if err != nil {
		return nil, "", inputError(fmt.Sprintf("%q cannot be attached: %v", p, err))
	}
	defer f.Close()
	if hidden(shown) {
		return nil, "", inputError(fmt.Sprintf("%q cannot be attached: hidden files and folders are left out, because settings and credentials are kept there. Copy the file to a normal folder if the member wants it in Teams", p))
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	switch {
	case err != nil:
		return nil, "", inputError(fmt.Sprintf("%q cannot be read", p))
	case int64(len(b)) > max:
		return nil, "", inputError(fmt.Sprintf("the files of one post may have %d MB together", maxFileBytes>>20))
	case len(b) == 0:
		return nil, "", inputError(fmt.Sprintf("%q is empty", p))
	}
	return b, shown, nil
}

// hidden reports a file under a name that starts with a dot. shown is relative to home, or absolute.
func hidden(shown string) bool {
	for i, seg := range strings.Split(strings.TrimPrefix(shown, "/"), "/") {
		if strings.HasPrefix(seg, ".") && !(i == 0 && seg == workFolder && !strings.HasPrefix(shown, "/")) {
			return true
		}
	}
	return false
}

// checkFileName refuses what SharePoint does not take, before the member is asked, and characters that
// would make the name on the card read as another.
func checkFileName(name string) error {
	if !utf8.ValidString(name) || len(name) > maxFileName || strings.ContainsAny(name, `"*:<>?/\|`) ||
		strings.HasPrefix(name, "~$") || strings.HasSuffix(name, ".") || strings.TrimSpace(name) != name ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return inputError(fmt.Sprintf("the file name %q cannot be used in the channel's files; rename the file", name))
	}
	return nil
}

func held(files []attachment) []mcpreg.HeldFile {
	var out []mcpreg.HeldFile
	for _, f := range files {
		out = append(out, f.HeldFile)
	}
	return out
}

// filesFolder finds the channel's folder. A private or shared channel has it in a site of its own.
func filesFolder(ctx context.Context, g *graph, ref messageRef) (folder, error) {
	var it struct {
		ID     string `json:"id"`
		Parent struct {
			Drive string `json:"driveId"`
		} `json:"parentReference"`
	}
	err := g.get(ctx, channelPath(ref.Team, ref.Channel)+"/filesFolder", &it)
	var ge *GraphError
	switch {
	case errors.As(err, &ge) && ge.Status < 500 && ge.Status != http.StatusTooManyRequests:
		return folder{}, errFilesFolder
	case err != nil:
		return folder{}, err
	case it.ID == "" || it.Parent.Drive == "":
		return folder{}, errFilesFolder
	}
	return folder{it.Parent.Drive, it.ID}, nil
}

// upload puts the approved files into the channel's folder. All are read and compared before the first
// leaves, so a file changed meanwhile stops them all. What it returns is there, also with an error.
func upload(ctx context.Context, g secrets.TeamsGrant, to folder, files []attachment) ([]uploaded, error) {
	bodies := make([][]byte, len(files))
	for i, f := range files {
		// The path as the card shows it opens the same file, whatever the caller wrote.
		b, _, err := readFile(f.Path, maxFileBytes)
		if err != nil || sha256.Sum256(b) != f.sum {
			return nil, errFilesChanged
		}
		bodies[i] = b
	}
	ctx, cancel := context.WithTimeout(ctx, uploadBudget)
	defer cancel()
	var out []uploaded
	for i, f := range files {
		up, err := uploadOne(ctx, &graph{g}, to, f.Name, bodies[i])
		if up.name != "" {
			out = append(out, up)
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

var etagRE = regexp.MustCompile(`\{([0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})\}`)

func uploadOne(ctx context.Context, g *graph, to folder, name string, body []byte) (uploaded, error) {
	// rename: a file that is there already is never replaced.
	u := graphBase + "/drives/" + url.PathEscape(to.drive) + "/items/" + url.PathEscape(to.item) + ":/" + url.PathEscape(name) +
		":/content?@microsoft.graph.conflictBehavior=rename"
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(body))
	if err != nil {
		return uploaded{}, err
	}
	// Sent once: a second try would leave a second file.
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+g.grant.AccessToken)
	req.Header.Set("Content-Type", "application/octet-stream")
	unknown := postError{http.StatusBadGateway, "teams_upload_unknown", fmt.Sprintf("it is not known whether the file %q arrived in the channel's files, perhaps under a name with a number added. Nothing was posted. Do NOT try again: each try can leave another copy. Tell the member to look in the channel's files first", name)}
	resp, err := uploadClient.Do(req)
	if err != nil {
		return uploaded{}, unknown
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var it struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &it)
	switch {
	case resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK:
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout:
		return uploaded{}, postError{http.StatusBadGateway, "teams_upload_refused",
			fmt.Sprintf("Microsoft refused the file %q (%d %s). Nothing was posted", name, resp.StatusCode, clip(it.Error.Code, 100))}
	default:
		return uploaded{}, unknown
	}
	if it.ID == "" || it.Name == "" {
		return uploaded{}, unknown
	}
	out := uploaded{name: it.Name}
	var ref struct {
		ETag string `json:"eTag"`
		URL  string `json:"webDavUrl"`
	}
	// webDavUrl is given only when asked for by name.
	err = g.get(ctx, "/drives/"+url.PathEscape(to.drive)+"/items/"+url.PathEscape(it.ID)+"?$select=id,eTag,webDavUrl", &ref)
	id := etagRE.FindStringSubmatch(ref.ETag)
	if err != nil || id == nil || !strings.HasPrefix(ref.URL, "https://") {
		log.Printf("teams post: an uploaded file could not be read back: %v", err)
		return out, postError{http.StatusBadGateway, "teams_upload_not_attached", "the uploaded file could not be attached. Nothing was posted"}
	}
	out.id, out.url = strings.ToLower(id[1]), ref.URL
	return out, nil
}

// leftBehind adds to err which files are in the channel although no post shows them, so that somebody
// can remove them: Agent Fleet deletes nothing at Microsoft.
func leftBehind(err error, files []uploaded) error {
	if err == nil || len(files) == 0 {
		return err
	}
	var names []string
	for _, f := range files {
		names = append(names, fmt.Sprintf("%q", f.name))
	}
	e := describe(err)
	return postError{e.status, e.code, e.msg + ". Already uploaded, and still in the channel's files: " + strings.Join(names, ", ") + ". Tell the member. Another try would upload them again under other names, so do not try again unless the member tells you to"}
}
