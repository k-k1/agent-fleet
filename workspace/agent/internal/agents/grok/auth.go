package grok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Grok uses the Cursor subscription route, with its own local login and binding.
const loginBindingSlot = "grok-login"

// Grok returns the account ID in string and numeric forms. Keep numeric IDs
// as text so the credential binding preserves every digit.
type signInUserID string

func (id *signInUserID) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*id = signInUserID(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	*id = signInUserID(number.String())
	return nil
}

type signInStatus struct {
	Authenticated   bool `json:"isAuthenticated"`
	HasAccessToken  bool `json:"hasAccessToken"`
	HasRefreshToken bool `json:"hasRefreshToken"`
	UserInfo        struct {
		Email  string       `json:"email"`
		UserID signInUserID `json:"userId"`
	} `json:"userInfo"`
}

var statusProbe = &agents.SWRProbe[signInStatus]{
	TTL: 30 * time.Second, ColdBudget: 12 * time.Second,
	Probe: func() (signInStatus, bool) { return probeSignIn("") },
}

func (agentImpl) FixedRoutes() []string { return []string{routes.RouteCursorLogin} }

func (agentImpl) ResolveLaunch(session.Meta) routes.Launch {
	launch := routes.Launch{Route: routes.RouteCursorLogin}
	if st, ok := statusProbe.Peek(); ok && st.Authenticated {
		launch.Binding = credbind.AccountOrGeneration(loginBindingSlot, string(st.UserInfo.UserID))
	}
	return launch
}

func (agentImpl) ResolvesOneRoute() {}

func (agentImpl) UsableRoutes() []string {
	if installed() && statusProbe.Get().Authenticated {
		return []string{routes.RouteCursorLogin}
	}
	return nil
}

func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any {
	if !installed() {
		return map[string]any{"supported": false, "connected": false, "reason": "not_installed"}
	}
	st := statusProbe.Get()
	out := map[string]any{"supported": true, "connected": st.Authenticated}
	if st.Authenticated && st.UserInfo.Email != "" {
		out["email"] = st.UserInfo.Email
	}
	return out
}

func probeSignIn(stage string) (signInStatus, bool) {
	status, err := readSignInStatus(stage)
	return status, err == nil
}

func readSignInStatus(stage string) (signInStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin(), disableAutoUpdate, "whoami", "--format", "json")
	cmd.Env = slices.DeleteFunc(cliEnv(Home()), func(entry string) bool {
		return strings.HasPrefix(entry, "XAI_API_KEY=") || strings.HasPrefix(entry, "CURSOR_API_KEY=")
	})
	if stage != "" {
		cmd.Env = stageEnv(stage)
	}
	raw, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return signInStatus{}, errors.New("Grok whoami timed out")
		}
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			// CLI output can contain account details. Report only a fixed category and sizes.
			return signInStatus{}, fmt.Errorf("Grok whoami exited with status %d (stdout bytes=%d, stderr bytes=%d, %s)",
				exited.ExitCode(), len(raw), len(exited.Stderr), signInStatusErrorHint(raw, exited.Stderr))
		}
		return signInStatus{}, errors.New("Grok whoami could not start")
	}
	var st signInStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		var mismatch *json.UnmarshalTypeError
		if errors.As(err, &mismatch) {
			// The decoder's Value can include a numeric account ID, so keep only the JSON type.
			valueType, _, _ := strings.Cut(mismatch.Value, " ")
			return signInStatus{}, fmt.Errorf("Grok whoami status field %q has JSON type %s, expected %s", mismatch.Field, valueType, mismatch.Type.Kind())
		}
		return signInStatus{}, fmt.Errorf("Grok whoami returned invalid JSON (%d stdout bytes)", len(raw))
	}
	return st, nil
}

func signInStatusErrorHint(stdout, stderr []byte) string {
	output := strings.ToLower(string(stdout) + "\n" + string(stderr))
	for _, marker := range []string{
		"not logged in", "invalid credentials", "unauthorized", "forbidden", "rate limit",
		"certificate", "failed to resolve", "network", "timed out", "permission denied", "panic",
	} {
		if strings.Contains(output, marker) {
			return "output mentions " + marker
		}
	}
	if json.Valid(stdout) {
		return "stdout contains JSON"
	}
	return "no recognized error category"
}

func cliEnv(home string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == routeEnv || key == "GROK_HOME" || key == "GROK_DISABLE_AUTOUPDATER"
	})
	return append(env, "GROK_HOME="+home, "GROK_DISABLE_AUTOUPDATER=1")
}

func stageEnv(stage string) []string {
	env := agents.WithHome(cliEnv(filepath.Join(stage, ".grok")), stage)
	env = slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "CURSOR_CONFIG_DIR" || key == "NO_OPEN_BROWSER" || key == "XAI_API_KEY" || key == "CURSOR_API_KEY"
	})
	return append(env, "NO_OPEN_BROWSER=1", "CURSOR_CONFIG_DIR="+filepath.Join(stage, ".config", "cursor"))
}

var (
	approvalURLPattern = regexp.MustCompile(`https://cursor\.com/api/auth/login\?[^\s"<>]+`)
	errNoApprovalURL   = errors.New("Grok did not return an approval URL")
)

func deviceApprovalURL(raw string) string {
	u, err := url.Parse(strings.TrimSuffix(raw, "]8;;"))
	if err != nil || u.Scheme != "https" || u.Host != "cursor.com" || u.User != nil ||
		u.Path != "/api/auth/login" {
		return ""
	}
	redirect, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil || redirect.IsAbs() || redirect.Host != "" || redirect.Path != "/loginDeepControl" {
		return ""
	}
	return u.String()
}

func startDeviceFlow() (*agents.Flow, string, error) {
	stage, err := agents.NewStagingHome(Kind)
	if err != nil {
		return nil, "", err
	}
	cmd := exec.Command(bin(), disableAutoUpdate, "login", "--device-auth")
	cmd.Env = stageEnv(stage)
	// Device auth prints the approval URL and polls on a pipe. On Actions the
	// PTY flow timed out waiting for the URL on both tested CLI versions.
	flow, err := agents.StartPipeFlow(cmd)
	if err != nil {
		_ = os.RemoveAll(stage)
		return nil, "", err
	}
	agents.Stage(flow, stage)
	approvalURL := deviceApprovalURL(flow.WaitForURL(approvalURLPattern, 20*time.Second))
	if approvalURL == "" {
		flow.Close()
		return nil, "", errNoApprovalURL
	}
	return flow, approvalURL, nil
}

func installLogin(stage string) error {
	verification, err := agents.NewStagingHome("grok-verify")
	if err != nil {
		return err
	}
	defer os.RemoveAll(verification)
	dst := filepath.Join(verification, ".grok", "auth.json")
	if err := agents.InstallFile(filepath.Join(stage, ".grok", "auth.json"), dst, 0o600); err != nil {
		return err
	}
	if st, ok := probeSignIn(verification); !ok || !st.Authenticated {
		return errors.New("Grok が保存前の認証情報を確認できませんでした")
	}
	return agents.InstallFile(dst, filepath.Join(Home(), "auth.json"), 0o600)
}

var (
	loginFlows = agents.NewFlowStore(10 * time.Minute).GuardLogins(routes.RouteCursorLogin)
	// Serializes live credential changes and protects the generation that invalidates
	// starts still waiting for a URL when the member disconnects.
	loginMutation        sync.Mutex
	disconnectGeneration uint64
)

var loginPoll = agents.StagedPoll{
	Flows:  loginFlows,
	Logins: []string{loginBindingSlot},
	SignedInAt: func(home string) bool {
		st, ok := probeSignIn(home)
		return ok && st.Authenticated
	},
	Install: installLogin,
	LiveSignedIn: func() bool {
		st, ok := probeSignIn("")
		return ok && st.Authenticated
	},
	Detail:    func(*agents.Flow) string { return "Grok のサインインが完了しませんでした" },
	Installed: invalidateLoginStatus,
}

func invalidateLoginStatus() {
	statusProbe.Invalidate()
	modelCatalog.Invalidate()
}

// HandleStart opens a staged Grok device sign-in.
func HandleStart(w http.ResponseWriter, _ *http.Request) {
	if ref := agents.CredentialEntryRefusal(routes.RouteCursorLogin); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	if !installed() {
		httpx.WriteErr(w, http.StatusConflict, "grok_unsupported", "Grok Build がインストールされていません")
		return
	}
	loginMutation.Lock()
	generation := disconnectGeneration
	loginMutation.Unlock()
	loginFlows.Reap()
	flow, approval, err := startDeviceFlow()
	if errors.Is(err, errNoApprovalURL) {
		httpx.WriteErr(w, http.StatusBadGateway, "grok_login_no_url", "Grok がサインイン URL を返しませんでした")
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "grok_login_start_failed", "Grok のサインインを開始できませんでした")
		return
	}
	loginMutation.Lock()
	defer loginMutation.Unlock()
	if generation != disconnectGeneration {
		flow.Close()
		httpx.WriteErr(w, http.StatusConflict, "grok_login_interrupted", "切断操作で Grok のサインインが取り消されました")
		return
	}
	// A policy change may have closed every registered flow while the CLI was starting.
	id := loginFlows.Put(flow)
	if ref := agents.CredentialEntryRefusal(routes.RouteCursorLogin); ref != nil {
		if f := loginFlows.Take(id); f != nil {
			f.Close()
		}
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"flow_id": id, "url": approval})
}

// HandlePoll checks approval and installs the verified staged login.
func HandlePoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FlowID string `json:"flow_id"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	loginMutation.Lock()
	defer loginMutation.Unlock()
	loginFlows.Reap()
	loginPoll.Serve(w, req.FlowID)
}

// HandleDisconnect clears the Grok login through the CLI.
func HandleDisconnect(w http.ResponseWriter, r *http.Request) {
	loginMutation.Lock()
	defer loginMutation.Unlock()
	loginOp, ok := agents.BeginLoginChange(w, loginBindingSlot)
	if !ok {
		return
	}
	defer loginOp.Finish()
	disconnectGeneration++
	loginFlows.CloseAll()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin(), disableAutoUpdate, "logout")
	cmd.Env = cliEnv(Home())
	err := cmd.Run()
	invalidateLoginStatus()
	if err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "grok_logout_failed", "Grok からサインアウトできませんでした")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"disconnected": Kind})
}
