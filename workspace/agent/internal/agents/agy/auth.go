package agy

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/hostcaps"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

// agy auth is WebUI-driven like claude's: the interactive TUI login (Google
// OAuth, PKCE, redirect_uri=antigravity.google/oauth-callback) prints an
// authorize URL and waits for a pasted code — there is no headless login
// subcommand, so we drive the real TUI through the shared agents.Flow PTY,
// scrape the URL, submit the code, then walk the first-run onboarding screens.
// The measured screen sequence (docs/log/32 Track A, v1.1.4):
//
//	login-method selector (1 = Google OAuth, the default / 2 = GCP project)
//	→ authorize URL + code paste field
//	→ plan (agy 1.6.4; loginplan.go)
//	→ color scheme (default "terminal")
//	→ ToS + Interactions data-collection box (tosbox.go; always left unchecked)
//	→ workspace trust (skipped when the dir is trusted already)
//	→ main screen ("? for shortcuts" footer)
//
// On a re-login (onboarding already done) the selector, URL and code steps are followed by none
// of those screens — it goes straight to the main screen, and driveOnboarding only answers the
// screens that appear. agy writes the credential itself under
// ~/.gemini/antigravity-cli in plaintext (token_files.go): outside the encrypted store,
// and on the denylist (internal/fsx/fs.go).

// trustRe (the workspace-trust screen), readyRe (the main-screen footer) and planRe (the
// account line's email+plan) are shared with usage.go (Track C).
var (
	selectorRe = regexp.MustCompile(`Select login method:`)
	urlRe      = regexp.MustCompile(`https://accounts\.google\.com/o/oauth2/auth\?\S+`)
	colorRe    = regexp.MustCompile(`Choose your color scheme:`)
	tosRe      = regexp.MustCompile(`Terms of Service & Data Use`)
	// signInErrRe is the line agy prints when it rejects the code. Measured on 1.6.4:
	// `Got an error: token exchange failed: oauth2: "invalid_grant" "Bad Request"`, followed by
	// "Press any key to go back." That prompt is required: the output is read mid-draw, and half
	// a line would lose the reason. A line end alone does not show the line is whole, because
	// Flow.Clean turns a bare CR into one too. The reason may span lines.
	signInErrRe = regexp.MustCompile(`(?s)Got an error: (.+?)Press any key`)
)

// signingInMark is what agy prints once it has taken the whole code.
const signingInMark = "Signing in..."

// Both count from the start of the completion request. The answer must leave inside the 60 s
// idle timeout of the ingress ALB (deploy/aws/ecs/cfn/30-ingress.yaml); past it the member sees
// a bare 504 page, not our reason. The account capture is best effort, so it gets what is left.
const (
	onboardingBudget = 50 * time.Second
	accountBudget    = 54 * time.Second
)

// accountWait is the longest a sign-in waits for the account line. A var so a test can hold one
// sign-in there while another completes.
var accountWait = 8 * time.Second

// agyStatus is whether this host can run agy. A var so a handler test does not depend on the host.
var agyStatus = hostcaps.AgyStatus

// Key sequences for the TUI (bubbletea-style): plain ANSI arrows + CR.
const (
	keyEnter = "\r"
	keyDown  = "\x1b[B"
	keyRight = "\x1b[C"
)

// The pasted OAuth code is short-lived; don't keep orphan PTYs around.
const flowTTL = 10 * time.Minute

var flows = agents.NewFlowStore(flowTTL).GuardLogins(routes.RouteAgyLogin)

// hostcapsOK rejects an auth request on hosts where agy can't run (binary
// absent / no usable RDRAND) — the same gate as the Console's kind selector and
// BuildLaunch (docs/log/32 Track B contract).
func hostcapsOK(w http.ResponseWriter) bool {
	supported, reason := agyStatus()
	if !supported {
		httpx.WriteErr(w, http.StatusConflict, "agy_unsupported", reason)
	}
	return supported
}

type startReq struct {
	// Method selects the login route: "oauth" (default) or "gcp-project"
	// (M2 — the field is part of the API contract now, the route comes later).
	Method    string `json:"method"`
	ProjectID string `json:"project_id"`
}

// loginCmd is the agy TUI process HandleStart launches in loginDir under a staging HOME. The CLI
// contract test starts the same command.
func loginCmd(loginDir, stage string) *exec.Cmd {
	cmd := exec.Command("agy")
	cmd.Dir = loginDir
	cmd.Env = Env(agents.WithHome(append(os.Environ(), "TERM=xterm-256color"), stage))
	return cmd
}

// HandleStart launches the agy TUI, picks Google OAuth on the method selector,
// waits for the authorize URL, and returns it with a flow_id the client uses to
// submit the code. POST /connections/agy/start.
func HandleStart(w http.ResponseWriter, r *http.Request) {
	if ref := agents.CredentialEntryRefusal(routes.RouteAgyLogin); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	if !hostcapsOK(w) {
		return
	}
	var req startReq
	// The body is optional ({} / absent ⇒ oauth); tolerate an empty body rather
	// than requiring the Console to always send one.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	switch req.Method {
	case "", "oauth":
	case "gcp-project":
		httpx.WriteErr(w, http.StatusNotImplemented, "method_unsupported", "the gcp-project path is planned for M2 (docs/log/32)")
		return
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_method", "method must be oauth or gcp-project")
		return
	}
	flows.Reap()

	// agy signs in under a staging HOME and HandleComplete installs only the login's files: a
	// signed-in agy shows no login selector, so this is what lets a connected card sign in
	// again, and the current login stays in use until the new one completes. A fresh home runs
	// the whole onboarding, which driveOnboarding answers.
	stage, err := agents.NewStagingHome("agy")
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "stage_failed", err.Error())
		return
	}
	// Launch in a dedicated empty dir, pre-trusted in the staging settings so the onboarding's
	// final workspace-trust prompt targets a harmless path (never the whole home) and is
	// skipped outright.
	loginDir := filepath.Join(stateDir(), "login-flow")
	_ = os.MkdirAll(loginDir, 0o700)
	if err := seedStagingSettings(stage, loginDir); err != nil {
		_ = os.RemoveAll(stage)
		httpx.WriteErr(w, http.StatusInternalServerError, "stage_failed", err.Error())
		return
	}

	f, err := agents.StartFlow(loginCmd(loginDir, stage))
	if err != nil {
		_ = os.RemoveAll(stage)
		httpx.WriteErr(w, http.StatusInternalServerError, "pty_failed", err.Error())
		return
	}
	agents.Stage(f, stage)

	// "Select login method:" — option 1 (Google OAuth) is pre-selected; Enter picks it.
	if f.WaitFor(selectorRe, 20*time.Second) == "" {
		f.Close()
		httpx.WriteErr(w, http.StatusBadGateway, "no_selector", "agy did not show the sign-in method selector")
		return
	}
	if _, err := f.Ptmx.Write([]byte(keyEnter)); err != nil {
		f.Close()
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}
	url := sanitizeAuthURL(f.WaitForURL(urlRe, 20*time.Second))
	if url == "" {
		f.Close()
		httpx.WriteErr(w, http.StatusBadGateway, "no_url", "agy did not print an authorization URL")
		return
	}
	id := flows.Put(f)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"flow_id": id, "url": url})
}

// sanitizeAuthURL undoes the TUI's OSC-8 hyperlink rendering of the authorize
// URL: the escape stream carries the URI twice (once as the link target, once
// as the visible text) with no separator, so after ANSI stripping the buffer
// reads "<url><url>]8;;" and urlRe's \S+ swallows it all — a mangled state
// param the OAuth server rejects (measured in the integration E2E). Keep the first copy and drop
// any trailing OSC remnant.
func sanitizeAuthURL(u string) string {
	const scheme = "https://"
	if rest := strings.TrimPrefix(u, scheme); rest != u {
		if i := strings.Index(rest, scheme); i >= 0 {
			u = u[:len(scheme)+i]
		}
	}
	return strings.TrimSuffix(u, "]8;;")
}

type completeReq struct {
	FlowID string `json:"flow_id"`
	Code   string `json:"code"`
}

// HandleComplete submits the pasted authorization code and walks the remaining
// onboarding screens to the main screen (data-collection toggle forced OFF).
// The flow's PTY/process is always cleaned up. POST /connections/agy/complete.
func HandleComplete(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	if !hostcapsOK(w) {
		return
	}
	var req completeReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_code", "code is required")
		return
	}
	f := flows.Take(req.FlowID)
	if f == nil {
		httpx.WriteErr(w, http.StatusNotFound, "no_flow", "unknown or expired flow_id")
		return
	}
	defer f.Close()

	// Submit the code, then Enter as a separate keystroke after a short delay
	// (the same rut as claude: a CR in the same write can be eaten by the input field).
	if _, err := f.Ptmx.Write([]byte(code)); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := f.Ptmx.Write([]byte(keyEnter)); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}

	if err := driveOnboarding(f, code, time.Until(started.Add(onboardingBudget)), func() bool { return fileExists(TokenPathIn(f.Dir)) }); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "login_failed", "login did not complete ("+err.Error()+")")
		return
	}
	loginOp, began := agents.BeginLoginChange(w, routes.RouteAgyLogin)
	if !began {
		return
	}
	defer loginOp.Finish()
	login, err := replaceLogin(f.Dir, paths.HomeDir())
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "install_failed", "the sign-in completed, but its login could not be installed: "+err.Error())
		return
	}
	// The main-screen header shows "email (plan)" — capture it for Status()'s
	// email/plan fields (AgyCard). Best-effort: the plan suffix can render a few
	// seconds late, and Status degrades fine without it.
	captureAccount(f, login, min(accountWait, time.Until(started.Add(accountBudget))))
	// Belt and braces on top of the ToS-screen toggle: pin the Interactions
	// data-collection opt-out in settings.json (agy is closed by then).
	enforceTelemetryOff()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"connected": true, "stored": true})
}

// driveOnboarding answers the post-code onboarding screens as they appear, each
// exactly once, until the main screen is reached with the token on disk (signedIn, which
// looks where this flow's agy writes it). A
// re-login (already onboarded) shows none of them. Returns nil on success. A rejected code
// fails at once with agy's own error line; a timeout means a screen this does not know, so its
// error carries what agy last showed. code is the submitted authorization code, which no error
// may contain.
func driveOnboarding(f *agents.Flow, code string, timeout time.Duration, signedIn func() bool) error {
	deadline := time.Now().Add(timeout)
	done := map[string]bool{}
	hideCode := codeHider(code)
	var plan planScreen
	// step answers screen `name` (matched by re on the accumulated output) once,
	// sending keys with small gaps so the TUI processes them as separate events.
	step := func(out, name string, re *regexp.Regexp, keys ...string) {
		if done[name] || !re.MatchString(out) {
			return
		}
		done[name] = true
		for _, k := range keys {
			_, _ = f.Ptmx.Write([]byte(k))
			time.Sleep(250 * time.Millisecond)
		}
	}
	for {
		// Both are read before the output, so the last chunk is always matched against.
		expired := !time.Now().Before(deadline)
		ended := f.Ended()
		out := f.Clean()
		if readyRe.MatchString(out) && signedIn() {
			return nil
		}
		if m := signInErrRe.FindStringSubmatch(afterCode(hideCode(out))); m != nil {
			return errString("agy could not sign in: " + signInReason(m[1]) + ". Start again and paste a new code")
		}
		if ended {
			return errString("agy exited before the sign-in completed" + lastScreen(hideCode(out)))
		}
		if expired {
			return errString("timed out waiting for agy" + lastScreen(hideCode(out)))
		}
		if !done["plan"] {
			pressed, err := answerPlan(f, &plan, afterCode(hideCode(out)))
			if err != nil {
				return err
			}
			done["plan"] = pressed
		}
		// Color scheme: Enter confirms the default "terminal".
		step(out, "color", colorRe, keyEnter)
		// ToS: focus starts on the box. It is read before any key, because Enter toggles it: an
		// unchecked box gets none, and Done is not pressed while it still shows checked (a toggle
		// that did not take ends as a timeout, not as an opt-in). Down reaches [Previous], Right
		// [Done], Enter confirms.
		if checked, drawn := tosBox(out); drawn && !done["tos"] {
			switch {
			case !checked:
				step(out, "tos", tosRe, keyDown, keyRight, keyEnter)
			case !done["uncheck"]:
				step(out, "uncheck", tosRe, keyEnter)
			}
		}
		// workspace trust: the login-flow dir is trusted in advance so this normally does not
		// appear, but answer it if it does. Never press Enter blind — upstream reorders the
		// choices, and from that day on "approve" becomes "exit" (it happened with claude
		// 2.1.248). Land on the "Yes, I trust" row first (trustprompt.go).
		// Only a prompt after the code was taken counts, and the error leaves out
		// answerTrustPrompt's own text: that quotes the raw output, code included.
		if !done["trust"] && trustRe.MatchString(afterCode(hideCode(out))) {
			done["trust"] = true
			if err := answerTrustPrompt(f); err != nil {
				return errString("agy's workspace trust prompt could not be answered" + lastScreen(hideCode(f.Clean())))
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// signInReason tidies the text between signInErrRe's two anchors: a redraw may have started the
// line more than once, so the last start counts, and the "M" that Flow.Clean leaves of ESC M (the
// cursor moving up before the prompt is drawn) is dropped.
func signInReason(text string) string {
	const maxRunes = 300
	if i := strings.LastIndex(text, "Got an error: "); i >= 0 {
		text = text[i+len("Got an error: "):]
	}
	reason := []rune(strings.TrimSuffix(strings.Join(strings.Fields(text), " "), " M"))
	return string(reason[:min(len(reason), maxRunes)])
}

// afterCode returns what agy printed from signingInMark on, or "" before it. Everything earlier
// holds the echoed authorization code, so neither an error match nor a message may read it.
func afterCode(out string) string {
	if i := strings.LastIndex(out, signingInMark); i >= 0 {
		return out[i:]
	}
	return ""
}

// codeHider returns a function that replaces the authorization code in agy's output, plain or
// URL-encoded. It runs before anything is cut out of the output: a cut through the code would
// leave a piece that no longer matches. Gaps are allowed between the characters, because agy's
// redraw puts them there. A paste too short to be a code hides nothing, since replacing it would
// only damage the reason.
func codeHider(code string) func(string) string {
	const minRunes = 8
	if len([]rune(code)) < minRunes {
		return func(out string) string { return out }
	}
	spaced := func(text string) string {
		var parts []string
		for _, c := range strings.Join(strings.Fields(text), "") {
			parts = append(parts, regexp.QuoteMeta(string(c)))
		}
		return strings.Join(parts, `\s*`)
	}
	forms := []string{`(?i:` + spaced(url.QueryEscape(code)) + `)`, spaced(code)}
	// A code pasted still encoded, which agy may print decoded.
	if plain, err := url.QueryUnescape(code); err == nil && strings.TrimSpace(plain) != "" {
		forms = append(forms, spaced(plain))
	}
	re, err := regexp.Compile(strings.Join(forms, "|"))
	if err != nil {
		// A paste too long for a pattern is no code; show nothing of the output.
		return func(string) string { return "" }
	}
	return func(out string) string { return re.ReplaceAllLiteralString(out, "[code]") }
}

// lastScreen returns the end of what agy printed after it took the code, for an error message.
func lastScreen(out string) string {
	const maxRunes = 300
	screen := afterCode(out)
	if screen == "" {
		return "; it never started signing in"
	}
	tail := []rune(strings.Join(strings.Fields(screen), " "))
	if len(tail) > maxRunes {
		tail = tail[len(tail)-maxRunes:]
	}
	return "; last screen: " + string(tail)
}

// HandleDisconnect logs agy out. v1.1.4 has no logout subcommand (TUI /logout
// only), and in a keyring-less container /logout amounts to deleting the login's
// files (measured on 1.6.4: all three of token_files.go) — so that's what we do.
// DELETE /connections/agy.
func HandleDisconnect(w http.ResponseWriter, r *http.Request) {
	switch err := logout(); {
	case errors.Is(err, errLogoutFailed):
		httpx.WriteErr(w, http.StatusInternalServerError, "logout_failed", err.Error())
	case err != nil:
		agents.WriteLoginChangeUnrecorded(w, err)
	default:
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "agy"})
	}
}

// errLogoutFailed wraps a token file that could not be removed.
var errLogoutFailed = errors.New("agy logout failed")

// logout is the disconnect itself, for the handler and for RemoveCredential: an error wrapping
// errLogoutFailed when the token file could not be removed, any other error a login change that
// could not be recorded (nothing changed).
func logout() error {
	loginOp, err := credbind.Begin(routes.RouteAgyLogin)
	if err != nil {
		return err
	}
	defer loginOp.Finish()
	return clearLogin()
}

// clearLogin is the logout itself, with no login change recorded: an error wrapping
// errLogoutFailed when a token file could not be removed. The unified choice goes last: without it
// a unified token that could not be removed would no longer show as connected. The account goes
// with the token in use: a failure before that leaves the login and its account, a failure after it
// has still ended the login. A stored account that cannot be removed does not stop a logout.
func clearLogin() error {
	loginMu.Lock()
	defer loginMu.Unlock()
	home := paths.HomeDir()
	inUse := TokenPathIn(home)
	for _, name := range []string{legacyTokenName, unifiedTokenName, unifiedSessionName} {
		p := filepath.Join(cliDirIn(home), name)
		if err := removeIfThere(p); err != nil {
			return fmt.Errorf("%w: %w", errLogoutFailed, err)
		}
		if p == inUse {
			currentLogin++
			_ = removeAccount()
		}
	}
	return nil
}

// Status reports the agy connection state for GET /connections, plus the host
// capability gate the Console uses to hide the kind (supported/reason — docs/log/32
// Track B contract) plus rdrand_masked, the disclosure that agy runs here with its
// hardware RNG masked out. Login state is the token file's existence (`agy models` is the
// authoritative probe but hits the network — not for this polled path). method
// is the token's auth_method ("consumer" = Starter OAuth; the GCP route lands in M2);
// email/plan come from the auth-time main-screen capture (for AgyCard, best-effort —
// the Console degrades gracefully without them).
func Status() map[string]any {
	m := map[string]any{"connected": false}
	supported, reason := agyStatus()
	m["supported"] = supported
	if !supported {
		m["reason"] = reason
	}
	// Say when agy is only running because its FIPS build's hardware RNG was masked out
	// (fips.go). The substitution is legitimate but it is not the shipped configuration,
	// so the card states it rather than leaving the user to find it in a log.
	if supported && RDRANDMasked() {
		m["rdrand_masked"] = true
	}
	b, err := os.ReadFile(TokenPath())
	if err != nil {
		return m
	}
	m["connected"] = true
	var tok struct {
		AuthMethod string `json:"auth_method"`
	}
	if json.Unmarshal(b, &tok) == nil && tok.AuthMethod != "" {
		m["method"] = tok.AuthMethod
	}
	if email, plan := loadAccount(); email != "" {
		m["email"] = email
		if plan != "" {
			m["plan"] = plan
		}
	}
	return m
}
