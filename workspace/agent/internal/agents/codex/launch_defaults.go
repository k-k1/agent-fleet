package codex

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"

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
// recommendation. Both are "" when the file or the key is absent. Only the user layer is read: a
// trusted project's .codex/config.toml can pin a model too, but which one applies depends on the
// launch directory, which the launch dialog does not know yet.
//
// The whole document is decoded, not walked like stripSavedLaunchDefaults does: the streaming
// parser accepts a repeated key or a value redefined as a table, which Codex refuses, and naming
// a model from such a file would describe a launch that cannot happen.
func SavedLaunchDefaults() (model, effort string, err error) {
	b, err := os.ReadFile(codexConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	var doc map[string]any
	if toml.Unmarshal(b, &doc) != nil {
		return "", "", errors.New("Codex の設定を TOML として読み取れませんでした (Could not parse Codex config as TOML)")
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
		return "", "", err
	}
	if effort, err = str("model_reasoning_effort"); err != nil {
		return "", "", err
	}
	return model, effort, nil
}

// launchDefaultsBody is GET /codex/launch-defaults: what Codex's user config holds for a new
// session left on Default, so the launch dialog can name it before the launch rather than the
// first reply revealing it. Remembered is the saved preference; when false the next fresh launch
// clears both keys first (prepareFreshLaunch). The values are reported either way: the Console
// decides with its own current setting, which its debounced save may not have delivered yet.
//
// Listed and Retiring answer ?check=1 for a saved model, from a catalog read made for this
// request (CatalogVerdict). They are absent without the check, without a model, and when that
// read could not be made: then nothing is known about the model.
type launchDefaultsBody struct {
	Model      string `json:"model"`
	Effort     string `json:"effort"`
	Remembered bool   `json:"remembered"`
	Listed     *bool  `json:"listed,omitempty"`
	Retiring   *bool  `json:"retiring,omitempty"`
}

// catalogVerdict is CatalogVerdict, swappable so a handler test needs no codex binary.
var catalogVerdict = CatalogVerdict

// HandleLaunchDefaultsGet answers GET /codex/launch-defaults. It reads the file on every call: a
// Terminal model picker can save a new choice at any moment, and the read is a few KB. The
// catalog check spawns the CLI (about 2 s), so it runs only when asked for.
func HandleLaunchDefaultsGet(w http.ResponseWriter, r *http.Request) {
	model, effort, err := SavedLaunchDefaults()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	body := launchDefaultsBody{Model: model, Effort: effort, Remembered: RememberLaunchDefaults()}
	if model != "" && r.URL.Query().Get("check") == "1" {
		if listed, retiring, ok := catalogVerdict(model); ok {
			body.Listed, body.Retiring = &listed, &retiring
		}
	}
	httpx.WriteJSON(w, http.StatusOK, body)
}
