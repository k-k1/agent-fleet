package codex

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// RememberLaunchDefaults reads the workspace preference through the Agent's settings layer.
var RememberLaunchDefaults = func() bool { return true }

func prepareFreshLaunch() error {
	if RememberLaunchDefaults() {
		return nil
	}
	paths.CodexConfigMu.Lock()
	defer paths.CodexConfigMu.Unlock()
	if err := clearSavedLaunchDefaults(codexConfigPath()); err != nil {
		return fmt.Errorf("Codex のモデルと推論レベルの保存設定を削除できませんでした (Could not clear saved Codex model and reasoning defaults): %w", err)
	}
	return nil
}

func clearSavedLaunchDefaults(path string) error {
	// Preserve the workspace's config symlink when replacing the file atomically.
	target, err := paths.ResolveFileWritePath(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("Codex の設定が通常のファイルではありません (Codex config is not a regular file)")
	}
	before, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	after, err := stripSavedLaunchDefaults(before)
	if err != nil || bytes.Equal(after, before) {
		return err
	}
	// A Codex process can save independently of the Agent Fleet lock. Check for
	// that as close to rename as possible, though the two ops cannot be atomic.
	return agents.WriteFileAtomicChecked(target, after, info.Mode().Perm(), func() error {
		currentTarget, err := paths.ResolveFileWritePath(path)
		if err != nil {
			return err
		}
		if currentTarget != target {
			return errCodexConfigChanged
		}
		current, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, before) {
			return errCodexConfigChanged
		}
		return nil
	})
}

var errCodexConfigChanged = errors.New("Codex の設定が変更されました。セッションをもう一度起動してください (Codex config changed. Try launching the session again.)")

// Only the two root assignments belong to this preference. Quoted keys and
// multiline strings require parsing so unrelated tables and their text survive.
func stripSavedLaunchDefaults(src []byte) ([]byte, error) {
	var out []byte
	var next uint32
	err := eachSavedLaunchDefault(src, func(_ string, keyStart uint32, value *unstable.Node) {
		out = append(out, src[next:keyStart]...)
		next = value.Raw.Offset + value.Raw.Length
	})
	if err != nil {
		return nil, err
	}
	if next == 0 {
		return src, nil
	}
	return append(out, src[next:]...), nil
}

// eachSavedLaunchDefault calls fn for every root `model` / `model_reasoning_effort` assignment in
// src, in file order. A profile's or project's own keys sit in a table and are never reported:
// they are not what a Terminal model picker saves, and clearing them is not this preference's to do.
func eachSavedLaunchDefault(src []byte, fn func(name string, keyStart uint32, value *unstable.Node)) error {
	var parser unstable.Parser
	parser.Reset(src)
	root := true
	for parser.NextExpression() {
		expr := parser.Expression()
		if expr.Kind == unstable.Table || expr.Kind == unstable.ArrayTable {
			root = false
		}
		if !root || expr.Kind != unstable.KeyValue {
			continue
		}
		keys := expr.Key()
		keys.Next()
		key := keys.Node()
		name := string(key.Data)
		if keys.Next() || (name != "model" && name != "model_reasoning_effort") {
			continue
		}
		value := expr.Value()
		if value.Kind != unstable.String {
			return errors.New("Codex のモデル設定が文字列ではありません (Codex model defaults must be strings)")
		}
		fn(name, key.Raw.Offset, value)
	}
	if parser.Error() != nil {
		return errors.New("Codex の設定を TOML として読み取れませんでした (Could not parse Codex config as TOML)")
	}
	return nil
}

// SavedLaunchDefaults is what a fresh launch left on Default inherits from Codex's user config:
// with no model in thread/start or -m, Codex takes these root keys before its catalog
// recommendation, unless a project layer pins its own (projectPins). Both are "" when the file or
// the key is absent.
//
// The whole document is decoded, not walked like stripSavedLaunchDefaults does: the streaming
// parser accepts a repeated key or a value redefined as a table, which Codex refuses, and naming
// a model from such a file would describe a launch that cannot happen.
func SavedLaunchDefaults() (model, effort string, err error) {
	_, model, effort, _, err = readUserDefaults()
	return model, effort, err
}

// readUserDefaults also returns when the file it read was last written, taken from the same open
// file after reading it, so the date always covers the content. The date is zero when it cannot be
// read; only the catalog verdict needs it.
func readUserDefaults() (doc map[string]any, model, effort string, written time.Time, err error) {
	f, err := os.Open(codexConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", "", time.Time{}, nil
	}
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	if fi, err := statConfig(f); err == nil {
		written = fi.ModTime()
	}
	if toml.Unmarshal(b, &doc) != nil {
		return nil, "", "", time.Time{}, errors.New("Codex の設定を TOML として読み取れませんでした (Could not parse Codex config as TOML)")
	}
	str := func(key string) (string, error) {
		v, ok := doc[key]
		if !ok {
			return "", nil
		}
		s, isString := v.(string)
		if !isString {
			return "", errors.New("Codex のモデル設定が文字列ではありません (Codex model defaults must be strings)")
		}
		return s, nil
	}
	if model, err = str("model"); err != nil {
		return nil, "", "", time.Time{}, err
	}
	if effort, err = str("model_reasoning_effort"); err != nil {
		return nil, "", "", time.Time{}, err
	}
	return doc, model, effort, written, nil
}

// statConfig is the date lookup readUserDefaults makes on the file it read. A test hook.
var statConfig = func(f *os.File) (os.FileInfo, error) { return f.Stat() }

// launchDefaultsBody is GET /codex/launch-defaults: what Codex's config holds for a new session
// left on Default, so the launch dialog can name it before the launch rather than the first reply
// revealing it. Model and Effort are the user layer; Remembered is the saved preference, and when
// false the next fresh launch clears those two first (prepareFreshLaunch). They are reported
// either way: the Console decides with its own current setting, which its debounced save may not
// have delivered yet. ProjectModel and ProjectEffort are what the launch directory's project
// layers pin, which wins over the user layer and is never cleared. ProjectAsFetched marks pins of
// a new worktree that a failed pull would leave behind. Unknown ("profile" or
// "project") says the model that would start cannot be told from the files. ModelCatalog and
// ProjectModelCatalog, asked for with check=1, judge Model and ProjectModel against the catalog as
// Codex last fetched it (FreshCatalog), beside the value they judge; they are absent when Codex
// has no fetch recent enough.
type launchDefaultsBody struct {
	Model               string          `json:"model"`
	Effort              string          `json:"effort"`
	Remembered          bool            `json:"remembered"`
	ProjectModel        string          `json:"projectModel"`
	ProjectEffort       string          `json:"projectEffort"`
	ProjectAsFetched    bool            `json:"projectAsFetched"`
	Unknown             string          `json:"unknown"`
	ModelCatalog        *catalogVerdict `json:"modelCatalog,omitempty"`
	ProjectModelCatalog *catalogVerdict `json:"projectModelCatalog,omitempty"`
}

// catalogVerdict is what one catalog read says about a named model. Retiring follows the picker's
// "retiring" mark: the catalog's `upgrade` notice or models.dev's deprecated status.
type catalogVerdict struct {
	Listed   bool `json:"listed"`
	Retiring bool `json:"retiring"`
}

// ModelDeprecated reports models.dev's deprecated status for a codex model id, the half of the
// picker's "retiring" mark the CLI catalog does not carry. Main wires it to the model-info lookup.
var ModelDeprecated = func(id string) bool { return false }

func judgeModel(id string, snap CatalogSnapshot) *catalogVerdict {
	if id == "" {
		return nil
	}
	_, upgrade := snap.Retiring[id]
	return &catalogVerdict{
		Listed:   slices.ContainsFunc(snap.List, func(m agents.ModelChoice) bool { return m.ID == id }),
		Retiring: upgrade || ModelDeprecated(id),
	}
}

// HandleLaunchDefaultsGet answers GET /codex/launch-defaults. The query names where the session
// would start: repo, subdir, space or new_space=1, and worktree=1 with ref and existing=1 (or, for a
// new branch that was named, branch) for a new worktree.
// It reads the files on every call: a Terminal model picker can save a new choice at any moment,
// and the reads are a few KB. check=1 adds the catalog verdicts, which wait on a CLI run (about
// 2 s when Codex's cache is stale) and only when a model is named.
func HandleLaunchDefaultsGet(w http.ResponseWriter, r *http.Request) {
	doc, model, effort, written, err := readUserDefaults()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	body := launchDefaultsBody{Model: model, Effort: effort, Remembered: RememberLaunchDefaults()}
	if _, legacy := doc["profile"]; legacy {
		// Measured on 0.177.4: config/read and thread/start both fail on the key; only
		// `--profile`, which no launch here passes, selects a profile now.
		body.Unknown = unknownProfile
	} else {
		q := r.URL.Query()
		project, asFetched, unknown := projectPins(launchPlace{
			repo:     q.Get("repo"),
			subdir:   q.Get("subdir"),
			space:    q.Get("space"),
			worktree: q.Get("worktree") == "1",
			existing: q.Get("existing") == "1",
			ref:      q.Get("ref"),
			newSpace: q.Get("new_space") == "1",
			branch:   q.Get("branch"),
		}, doc)
		body.ProjectModel, body.ProjectEffort, body.Unknown = project.model, project.effort, unknown
		body.ProjectAsFetched = asFetched
	}
	if r.URL.Query().Get("check") == "1" && body.Unknown == "" && (body.Model != "" || body.ProjectModel != "") {
		if snap, ok := FreshCatalog(r.Context()); ok {
			// A model saved after the fetch may be one the fetch could not know yet; the user
			// layer's file dates that save. A project's pin has no such date here: #6284.
			if !written.IsZero() && !written.After(snap.FetchedAt) {
				body.ModelCatalog = judgeModel(body.Model, snap)
			}
			body.ProjectModelCatalog = judgeModel(body.ProjectModel, snap)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, body)
}
