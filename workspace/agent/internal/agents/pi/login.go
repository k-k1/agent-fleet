package pi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

const (
	chatGPTPreviewEnv  = "AF_PI_CHATGPT_PREVIEW"
	chatGPTLoginSlot   = "pi-chatgpt"
	loginTTL           = 10 * time.Minute
	registrationPrefix = "registration-"
)

var (
	loginClaims     sync.Mutex
	completingLogin string
	publishedLogin  struct {
		id      string
		event   string
		expires time.Time
	}
	// Pi's pinned OAuth callback port is shared by all login attempts in the Workspace.
	loginPTY   sync.Mutex
	loginStore sync.Mutex
	loginFlows = agents.NewFlowStore(loginTTL).GuardLogins(routes.RouteChatGPTSubscription)
	loginURL   = regexp.MustCompile(`https://auth\.openai\.com/api/accounts/authorize\?[^\s]+`)
)

func chatGPTPreviewEnabled() bool { return os.Getenv(chatGPTPreviewEnv) == "1" }

func loginRoot() string { return filepath.Join(paths.AgentConfigDir(), "pi-login") }

// activePiRegistrationDir resolves the active pointer to the directory for
// the current registration. A legacy regular auth.json stays readable.
func activePiRegistrationDir(root string) (string, error) {
	auth := filepath.Join(root, "auth.json")
	link, err := os.Readlink(auth)
	if errors.Is(err, syscall.EINVAL) {
		info, err := os.Lstat(auth)
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("invalid Pi login pointer")
		}
		return root, nil
	}
	if err != nil {
		return "", err
	}
	dir, file := filepath.Split(link)
	name := strings.TrimSuffix(dir, string(os.PathSeparator))
	if file != "auth.json" || !isPiRegistrationName(name) {
		return "", errors.New("invalid Pi login pointer")
	}
	target := filepath.Join(root, name)
	info, err := os.Lstat(target)
	if err != nil {
		return target, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("invalid Pi registration directory")
	}
	return target, nil
}

func isPiRegistrationName(name string) bool {
	id, ok := strings.CutPrefix(name, registrationPrefix)
	return ok && paths.ValidIDSegment(id)
}

func readRegistration(dir string) (string, error) {
	const maxRegistrationBytes = 64 << 10
	f, err := os.OpenFile(filepath.Join(dir, "auth.json"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > maxRegistrationBytes {
		return "", errors.New("invalid Pi credential file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRegistrationBytes+1))
	if err != nil || len(data) > maxRegistrationBytes {
		return "", errors.New("could not read Pi credential file")
	}
	var record struct {
		OpenAI struct {
			Type     string   `json:"type"`
			ClientID string   `json:"clientId"`
			Access   string   `json:"access"`
			Refresh  string   `json:"refresh"`
			Expires  int64    `json:"expires"`
			Scopes   []string `json:"scopes"`
		} `json:"openai"`
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return "", errors.New("invalid Pi credential format")
	}
	c := record.OpenAI
	if c.Type != "oauth" || strings.TrimSpace(c.ClientID) == "" || strings.TrimSpace(c.Access) == "" ||
		strings.TrimSpace(c.Refresh) == "" || c.Expires <= 0 || !hasChatGPTPlanScope(c.Scopes) {
		return "", errors.New("Pi did not store a ChatGPT registration")
	}
	return c.ClientID, nil
}

func hasChatGPTPlanScope(scopes []string) bool {
	for _, scope := range scopes {
		if scope == "chatgpt.tokens.use.direct" {
			return true
		}
	}
	return false
}

func prepareLogin() (stage string, err error) {
	loginStore.Lock()
	defer loginStore.Unlock()
	root := loginRoot()
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	// Keep the active generation when reaping work interrupted by an Agent restart.
	active, activeErr := activePiRegistrationDir(root)
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		dir := filepath.Join(root, name)
		staleRegistration := isPiRegistrationName(name) && dir != active &&
			(activeErr == nil || errors.Is(activeErr, os.ErrNotExist))
		retiredName, retired := strings.CutPrefix(name, piDisconnectPrefix)
		staleRetirement := retired && isPiRegistrationName(retiredName) && filepath.Join(root, retiredName) != active &&
			(activeErr == nil || errors.Is(activeErr, os.ErrNotExist))
		if !entry.IsDir() || (!strings.HasPrefix(name, "attempt-") && !staleRegistration && !staleRetirement) {
			continue
		}
		info, err := entry.Info()
		if err == nil && time.Since(info.ModTime()) >= loginTTL {
			if err := os.RemoveAll(dir); err != nil {
				return "", err
			}
		}
	}
	devices := fstore.JSON[string](paths.AgentConfigDir, "pi-login", ".json")
	deviceID, found, err := devices.Load("device")
	if err != nil {
		return "", err
	}
	if !found {
		device, err := uuid.NewRandom()
		if err != nil {
			return "", err
		}
		deviceID = device.String()
		if err := devices.Write("device", deviceID); err != nil {
			return "", err
		}
	}
	device, err := uuid.Parse(deviceID)
	if err != nil {
		return "", errors.New("invalid Pi device identifier")
	}
	stage, err = os.MkdirTemp(root, "attempt-")
	if err != nil {
		return "", err
	}
	settings, _ := json.Marshal(map[string]any{
		"deviceId": device.String(), "defaultProjectTrust": "never", "enableInstallTelemetry": false,
	})
	if err := os.WriteFile(filepath.Join(stage, "settings.json"), settings, 0600); err != nil {
		_ = os.RemoveAll(stage)
		return "", err
	}
	return stage, nil
}

func piLoginRefusal() *agents.RouteRefusal {
	if !chatGPTPreviewEnabled() || !uiprefs.AgentEnabled(session.KindPi) {
		return &agents.RouteRefusal{Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: "Pi ChatGPT sign-in preview is disabled"}
	}
	return agents.CredentialEntryRefusal(routes.RouteChatGPTSubscription)
}

func loginAllowed(w http.ResponseWriter) bool {
	if refusal := piLoginRefusal(); refusal != nil {
		httpx.WriteErr(w, refusal.Status, refusal.Code, refusal.Message)
		return false
	}
	return true
}

// HandleLoginStatus reports the Pi login independently of the Gemini route.
func HandleLoginStatus(w http.ResponseWriter, r *http.Request) {
	_, binErr := os.Stat(executable)
	supported := chatGPTPreviewEnabled() && uiprefs.AgentEnabled(session.KindPi) && binErr == nil &&
		agents.CredentialEntryRefusal(routes.RouteChatGPTSubscription) == nil
	connected := supported && checkChatGPTLogin(r.Context(), executable)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"supported": supported, "connected": connected})
}

func checkChatGPTLogin(ctx context.Context, bin string) bool {
	root, err := activePiRegistrationDir(loginRoot())
	if err != nil {
		return false
	}
	if _, err := readRegistration(root); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "auth", "check", "--provider", "openai", "--json", "--no-refresh")
	cmd.Dir = root
	cmd.Env = piLoginEnvironment(root)
	return cmd.Run() == nil
}

func piLoginEnvironment(dir string) []string {
	return append(piSystemEnv(os.Environ()), "PI_CODING_AGENT_DIR="+dir,
		"PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0")
}

// HandleLoginStart opens a staged Pi browser sign-in.
func HandleLoginStart(w http.ResponseWriter, r *http.Request) {
	handleLoginStart(w, r, executable)
}

func handleLoginStart(w http.ResponseWriter, r *http.Request, bin string) {
	if !loginAllowed(w) {
		return
	}
	loginFlows.Reap()
	if !loginPTY.TryLock() {
		httpx.WriteErr(w, http.StatusConflict, "login_in_progress", "A Pi sign-in is already running")
		return
	}
	ctx, track := routepolicy.Track(r.Context(), routes.RouteChatGPTSubscription)
	defer track.Done()
	stage, err := prepareLogin()
	if err != nil {
		loginPTY.Unlock()
		httpx.WriteErr(w, http.StatusInternalServerError, "login_prepare_failed", "Pi could not prepare its sign-in directory")
		return
	}
	cleanup := sync.OnceFunc(func() {
		_ = os.RemoveAll(stage)
		loginPTY.Unlock()
	})
	cmd := exec.Command(bin, "auth", "login", "openai", "--no-browser")
	cmd.Dir = stage
	cmd.Env = piLoginEnvironment(stage)
	// Starting Pi can wait on its working directory or executable. The child stays
	// staged until its URL is accepted under the current policy below.
	if err := routepolicy.Dispatch(ctx, routes.RouteChatGPTSubscription, nil); err != nil {
		cleanup()
		httpx.WriteErr(w, http.StatusConflict, routes.CodePolicyForbidden, "The ChatGPT route is no longer available")
		return
	}
	f, err := agents.StartFlow(cmd)
	if err != nil {
		cleanup()
		httpx.WriteErr(w, http.StatusBadGateway, "login_start_failed", "Pi could not start ChatGPT sign-in")
		return
	}
	f.Dir, f.OnClose = stage, cleanup
	stopOnRevocation := context.AfterFunc(ctx, f.Close)
	defer stopOnRevocation()
	link := f.WaitForURL(loginURL, 15*time.Second)
	if authState(link) == "" {
		f.Close()
		httpx.WriteErr(w, http.StatusBadGateway, "login_start_failed", "Pi did not return a ChatGPT sign-in URL")
		return
	}
	if !loginAllowed(w) {
		f.Close()
		return
	}
	var id string
	if err := routepolicy.Dispatch(ctx, routes.RouteChatGPTSubscription, func() error {
		id = loginFlows.Put(f)
		return nil
	}); err != nil {
		f.Close()
		httpx.WriteErr(w, http.StatusConflict, routes.CodePolicyForbidden, "The ChatGPT route is no longer available")
		return
	}
	time.AfterFunc(loginTTL, func() {
		if expired := loginFlows.Take(id); expired != nil {
			expired.Close()
		}
	})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"flow_id": id, "url": link})
}

func authState(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || u.User != nil ||
		u.Path != "/api/accounts/authorize" || u.Fragment != "" {
		return ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query["state"]) != 1 {
		return ""
	}
	return query.Get("state")
}

func validCallback(raw, state string) bool {
	if len(raw) > 8192 || strings.ContainsAny(raw, "\r\n\x00\x1b") || state == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host != "127.0.0.1:1455" || u.User != nil ||
		u.Path != "/auth/callback" || u.Fragment != "" {
		return false
	}
	query, err := url.ParseQuery(u.RawQuery)
	return err == nil && len(query["state"]) == 1 && query.Get("state") == state &&
		len(query["code"]) == 1 && query.Get("code") != "" &&
		len(query["client_id"]) == 1 && query.Get("client_id") != "" && !query.Has("error")
}

// HandleLoginComplete gives Pi the validated redirect and publishes the staged registration.
func HandleLoginComplete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FlowID string `json:"flow_id"`
		Code   string `json:"code"`
	}
	if err := httpx.DecodeStrictJSON(r, &req, 12<<10); err != nil {
		httpx.WriteErr(w, err.Status, err.Code, err.Message)
		return
	}
	refusal := piLoginRefusal()
	loginFlows.Reap()
	loginClaims.Lock()
	if publishedLogin.id != "" && publishedLogin.id == req.FlowID && time.Now().Before(publishedLogin.expires) {
		event := publishedLogin.event
		loginClaims.Unlock()
		// A historical receipt records the completed action even when the
		// member can no longer use its route.
		writePiLoginReceipt(w, event, refusal == nil)
		return
	}
	if refusal != nil {
		loginClaims.Unlock()
		httpx.WriteErr(w, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.FlowID != "" && completingLogin == req.FlowID {
		loginClaims.Unlock()
		httpx.WriteErr(w, http.StatusConflict, "login_in_progress", "This Pi sign-in is completing")
		return
	}
	f := loginFlows.Get(req.FlowID)
	if f == nil {
		loginClaims.Unlock()
		httpx.WriteErr(w, http.StatusNotFound, "no_flow", "Unknown or expired Pi sign-in")
		return
	}
	if (req.Code != "" || !f.Ended()) && !validCallback(req.Code, authState(loginURL.FindString(f.Clean()))) {
		loginClaims.Unlock()
		httpx.WriteErr(w, http.StatusBadRequest, "bad_callback", "Paste the full redirect URL for this Pi sign-in")
		return
	}
	f = loginFlows.Take(req.FlowID)
	if f == nil {
		loginClaims.Unlock()
		httpx.WriteErr(w, http.StatusNotFound, "no_flow", "Unknown or expired Pi sign-in")
		return
	}
	completingLogin = req.FlowID
	loginClaims.Unlock()
	defer f.Close()
	defer func() {
		loginClaims.Lock()
		completingLogin = ""
		loginClaims.Unlock()
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	ctx, call := routepolicy.Track(ctx, routes.RouteChatGPTSubscription)
	defer call.Done()
	if ctx.Err() != nil {
		httpx.WriteErr(w, http.StatusConflict, routes.CodePolicyForbidden, "The ChatGPT route is no longer available")
		return
	}
	if !f.Ended() {
		err := routepolicy.Dispatch(ctx, routes.RouteChatGPTSubscription, func() error {
			if err := f.Ptmx.SetWriteDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
				return err
			}
			defer f.Ptmx.SetWriteDeadline(time.Time{})
			_, err := f.Ptmx.WriteString(req.Code + "\n")
			return err
		})
		if err != nil && (!f.Ended() || ctx.Err() != nil) {
			httpx.WriteErr(w, http.StatusBadGateway, "login_failed", "Pi could not read the redirect URL")
			return
		}
	}
	select {
	case <-ctx.Done():
		httpx.WriteErr(w, http.StatusBadGateway, "login_failed", "Pi ChatGPT sign-in was interrupted")
		return
	case <-f.WaitEnded():
	}
	if !f.ExitedOK() {
		httpx.WriteErr(w, http.StatusBadGateway, "login_failed", "Pi did not complete ChatGPT sign-in")
		return
	}
	if _, err := readRegistration(f.Dir); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "login_failed", "Pi did not store an issued ChatGPT registration")
		return
	}
	if !loginAllowed(w) {
		return
	}
	op, ok := agents.BeginLoginChange(w, chatGPTLoginSlot)
	if !ok {
		return
	}
	defer op.Finish()
	event, err := uuid.NewRandom()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "login_store_failed", "Pi could not prepare a sign-in receipt")
		return
	}
	if err := publishPiLogin(ctx, f.Dir, os.Rename); err != nil {
		if errors.Is(err, routepolicy.ErrUnconfirmed) || errors.Is(err, routepolicy.ErrUnrecorded) ||
			errors.Is(err, routepolicy.ErrCancelled) || errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) {
			httpx.WriteErr(w, http.StatusConflict, routes.CodePolicyForbidden, "The ChatGPT route is no longer available")
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "login_store_failed", "Pi could not save the ChatGPT registration")
		return
	}
	loginClaims.Lock()
	publishedLogin.id = req.FlowID
	publishedLogin.event = event.String()
	publishedLogin.expires = time.Now().Add(loginTTL)
	loginClaims.Unlock()
	writePiLoginReceipt(w, event.String(), piLoginRefusal() == nil)
}

// Admission orders the commit against policy changes without taking the policy
// lock across EFS. Once admitted, an atomic rename may complete after the
// request ends. D12 keeps credentials written by an admitted sign-in inactive
// while the route is forbidden.
func publishPiLogin(ctx context.Context, stage string, rename func(string, string) error) error {
	loginStore.Lock()
	defer loginStore.Unlock()
	root := loginRoot()
	old, _ := activePiRegistrationDir(root)
	clientID, err := readRegistration(stage)
	if err != nil {
		return err
	}
	binding := credbind.Account(chatGPTLoginSlot, clientID)
	if binding == "" {
		return errors.New("Pi could not bind the ChatGPT registration")
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, registrationPrefix+id.String())
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()

	const credential = "auth.json"
	if err := os.Rename(filepath.Join(stage, credential), filepath.Join(dir, credential)); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, registrationBindingFile), []byte(binding), 0600); err != nil {
		return err
	}
	pointer := filepath.Join(stage, "active")
	target := filepath.Join(filepath.Base(dir), credential)
	if err := os.Symlink(target, pointer); err != nil {
		return err
	}
	if err := routepolicy.Dispatch(ctx, routes.RouteChatGPTSubscription, nil); err != nil {
		return err
	}
	finish := beginChatGPTChange(root)
	path := filepath.Join(root, credential)
	if err := rename(pointer, path); err != nil {
		// A remote rename can commit and still lose its acknowledgment.
		actual, readErr := os.Readlink(path)
		if actual != target {
			keep = readErr != nil && !errors.Is(readErr, os.ErrNotExist) && !errors.Is(readErr, syscall.EINVAL)
			finish(readChatGPTRegistration(root))
			return err
		}
	}
	keep = true
	finish(chatGPTRegistration{authFile: filepath.Join(dir, credential), bound: agents.RouteSelection{
		Route: routes.RouteChatGPTSubscription, Connection: binding,
	}}, nil)
	if old != "" && old != root {
		for _, retired := range []string{old, retiringPiLoginPath(old)} {
			if err := os.RemoveAll(retired); err != nil {
				log.Print("pi: could not remove retired ChatGPT registration")
			}
		}
	}
	return nil
}

func writePiLoginReceipt(w http.ResponseWriter, event string, connected bool) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"connected": connected, "stored": true, "audit_receipt": event})
}

// HandleLoginCancel cleans up a sign-in attempt without changing the saved login.
func HandleLoginCancel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FlowID string `json:"flow_id"`
	}
	if err := httpx.DecodeStrictJSON(r, &req, 1024); err != nil {
		httpx.WriteErr(w, err.Status, err.Code, err.Message)
		return
	}
	loginClaims.Lock()
	if req.FlowID != "" && (completingLogin == req.FlowID ||
		publishedLogin.id == req.FlowID && time.Now().Before(publishedLogin.expires)) {
		loginClaims.Unlock()
		httpx.WriteErr(w, http.StatusConflict, "login_in_progress", "This Pi sign-in has already reached completion")
		return
	}
	f := loginFlows.Take(req.FlowID)
	loginClaims.Unlock()
	if f != nil {
		f.Close()
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}

// HandleLoginDisconnect removes only the Pi connection and leaves its host ID stable.
func HandleLoginDisconnect(w http.ResponseWriter, _ *http.Request) {
	loginFlows.CloseAll()
	if !loginPTY.TryLock() {
		httpx.WriteErr(w, http.StatusConflict, "login_in_progress", "A Pi sign-in is completing")
		return
	}
	defer loginPTY.Unlock()
	op, ok := agents.BeginLoginChange(w, chatGPTLoginSlot)
	if !ok {
		return
	}
	defer op.Finish()
	if err := clearPiLogin(nil); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "logout_failed", "Pi could not remove the ChatGPT connection")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "pi"})
}
