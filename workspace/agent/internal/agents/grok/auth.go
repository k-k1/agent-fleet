package grok

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

type signInStatus struct {
	Authenticated bool `json:"isAuthenticated"`
	UserInfo      struct {
		Email  string `json:"email"`
		UserID string `json:"userId"`
	} `json:"userInfo"`
}

var statusProbe = &agents.SWRProbe[signInStatus]{
	TTL: 30 * time.Second, ColdBudget: 12 * time.Second,
	Probe: func() (signInStatus, bool) { return probeSignIn("") },
}

func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any {
	if _, err := exec.LookPath(bin()); err != nil {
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
		return signInStatus{}, false
	}
	var st signInStatus
	if json.Unmarshal(raw, &st) != nil {
		return signInStatus{}, false
	}
	return st, true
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

var approvalURLPattern = regexp.MustCompile(`https://cursor\.com/api/auth/login\?[^\s"<>]+`)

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
	flow, err := agents.StartFlow(cmd)
	if err != nil {
		_ = os.RemoveAll(stage)
		return nil, "", err
	}
	agents.Stage(flow, stage)
	approvalURL := deviceApprovalURL(flow.WaitForURL(approvalURLPattern, 20*time.Second))
	if approvalURL == "" {
		flow.Close()
		return nil, "", errors.New("Grok がサインイン URL を返しませんでした")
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
