package mcpx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
)

// cpMemoDo calls the CP's /internal/memos bridge (cpurl.Request: the public hairpin, or the
// CP's workspace listener where AF_CP_INTERNAL_URL is set) authenticated by the
// per-membership AF_MEMO_TOKEN — the queue lives in the CP store,
// not the local Agent. Both env vars are injected by the CP only when PUBLIC_BASE_URL is
// set; absent them the memo feature is unavailable and we say so in-band.
func cpMemoDo(method, path string, body []byte) (string, error) {
	base := cpurl.Request()
	if base == "" || os.Getenv("AF_MEMO_TOKEN") == "" {
		return "", fmt.Errorf("メモ機能はこの環境では利用できません（CP の公開URL/トークンが未設定）")
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		return "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("AF_MEMO_TOKEN"))
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, cpMemoMaxBody+1))
	if err != nil {
		return "", fmt.Errorf("CP メモAPI の応答を最後まで読めませんでした: %w", err)
	}
	// A body cut at the cap is not an answer: a truncated JSON list shown as a success would hide
	// the queues after the cut, or hand the operator an instruction that ends mid-sentence.
	if len(b) > cpMemoMaxBody && resp.StatusCode < 400 {
		return "", fmt.Errorf("CP メモAPI の応答が上限（%d バイト）を超えたため、途中までしか読めません。切れた内容は使わないでください", cpMemoMaxBody)
	}
	if len(b) > cpMemoMaxBody {
		b = b[:cpMemoMaxBody]
	}
	if resp.StatusCode >= 400 {
		return "", &cpMemoError{Status: resp.StatusCode, Body: string(b)}
	}
	return string(b), nil
}

// cpMemoMaxBody bounds what cpMemoDo reads of one answer.
const cpMemoMaxBody = 1 << 20

// cpMemoError is a CP memo API answer of 4xx/5xx. It is typed so a tool can turn the CP's error
// code into a sentence; Error() is the text every caller has always shown.
type cpMemoError struct {
	Status int
	Body   string
}

func (e *cpMemoError) Error() string {
	return fmt.Sprintf("CP メモAPI エラー (%d): %s", e.Status, e.Body)
}

// CPSchedulesConfigured says whether this deployment has the bridge at all.
func CPSchedulesConfigured() bool {
	return cpurl.Request() != "" && os.Getenv("AF_SCHEDULE_TOKEN") != ""
}

// CPScheduleDo calls the CP's /internal/schedules bridge (cpurl.Request, like cpMemoDo)
// authenticated by the per-membership AF_SCHEDULE_TOKEN — schedules
// live in the CP store (docs/log/38), not the local Agent. Mirrors cpMemoDo; both env vars
// are injected by the CP only when PUBLIC_BASE_URL is set.
func CPScheduleDo(method, path string, body []byte) (string, error) {
	status, b, _, err := cpScheduleRequest(method, path, body, 20*time.Second, false)
	if err != nil {
		return "", err
	}
	if status >= 400 {
		return "", &CPScheduleError{Status: status, Body: b}
	}
	return b, nil
}

// CPScheduleGet is a GET on the same bridge that hands back the status code itself, for a caller
// whose contract admits only some answers (a 2xx other than 200 is not one of them), bounded by
// timeout. err is set when no whole answer arrived: no response, or a body cut off or past the
// 1 MiB cap, which a caller acting on the answer must not read as one.
func CPScheduleGet(path string, timeout time.Duration) (int, string, error) {
	status, b, readErr, err := cpScheduleRequest(http.MethodGet, path, nil, timeout, true)
	if err == nil {
		err = readErr
	}
	return status, b, err
}

// cpScheduleRequest makes the call. readErr is the body read's failure, kept apart so CPScheduleDo
// answers as it always has. overCap reads one byte past the cap to tell a body over it: only a
// caller that refuses such a body asks, because the extra read waits for a byte (or the end) a CP
// that stopped sending exactly at the cap never sends.
func cpScheduleRequest(method, path string, body []byte, timeout time.Duration, overCap bool) (status int, b string, readErr, err error) {
	base := cpurl.Request()
	if !CPSchedulesConfigured() {
		return 0, "", nil, fmt.Errorf("定時実行機能はこの環境では利用できません（CP の公開URL/トークンが未設定）")
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		return 0, "", nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("AF_SCHEDULE_TOKEN"))
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	const limit = 1 << 20
	read := int64(limit)
	if overCap {
		read++
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, read))
	if readErr == nil && len(raw) > limit {
		raw, readErr = raw[:limit], fmt.Errorf("CP answer over %d bytes", limit)
	}
	return resp.StatusCode, string(raw), readErr, nil
}

// CPScheduleError is a CP schedule API answer of 4xx/5xx. It is typed so a caller can tell
// "the schedule is gone" (404) from a failure that may still have left it in place.
type CPScheduleError struct {
	Status int
	Body   string
}

func (e *CPScheduleError) Error() string {
	return fmt.Sprintf("CP 定時実行API エラー (%d): %s", e.Status, e.Body)
}

// WithOwnerConv stamps owner_conv onto a create_schedule body so the schedule's
// completion reports (docs/log/30) land in the operator's own conversation. A client-
// supplied owner_conv is overridden — the operator only ever reports to itself. On a
// parse failure the original body is returned unchanged (the CP then validates it).
func WithOwnerConv(args json.RawMessage, conv string) []byte {
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil || m == nil {
		return []byte(args)
	}
	m["owner_conv"] = conv
	b, err := json.Marshal(m)
	if err != nil {
		return []byte(args)
	}
	return b
}

// agentGET calls the local Agent REST with the shared AGENT_TOKEN.
func agentGET(path string) (string, error) { return agentDo(http.MethodGet, path, nil) }

// AgentPOST calls the local Agent REST with a JSON body and the shared AGENT_TOKEN.
func AgentPOST(path string, body []byte) (string, error) {
	return agentDo(http.MethodPost, path, body)
}

func agentPOSTHeaders(path string, body []byte, headers map[string]string) (string, error) {
	return agentDoTimeoutHeaders(http.MethodPost, path, body, 15*time.Second, headers)
}

func agentDo(method, path string, body []byte) (string, error) {
	return agentDoTimeout(method, path, body, 15*time.Second)
}

func agentDoTimeout(method, path string, body []byte, timeout time.Duration) (string, error) {
	return agentDoTimeoutHeaders(method, path, body, timeout, nil)
}

func agentDoTimeoutHeaders(method, path string, body []byte, timeout time.Duration, headers map[string]string) (string, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, agentBaseURL()+path, rdr)
	if err != nil {
		return "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := os.Getenv("AGENT_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", &agentHTTPError{StatusCode: resp.StatusCode, Body: string(b)}
	}
	return string(b), nil
}

// CreateSessionKey derives a STABLE idempotency key from the launch intent so the LLM
// re-issuing create_session with the same arguments reproduces it — that is what lets a
// timed-out-then-retried create collapse onto the first session (see session_idempotency.go).
// Scoped by the CALLER so two unrelated callers never collide: the operator passes its
// conversation id, a session its own name (ADR 0073 decision 2). The scope is not optional —
// an empty one would fold two sessions' identical launches into a single child, and the second
// caller would be handed the first's session as if it were the one it asked for.
func CreateSessionKey(scope, dir, subdir, kind, model, effort, prompt string, worktree bool, branch, newBranch string, allowShared bool) string {
	if scope == "" {
		return ""
	}
	h := sha256.New()
	for _, f := range []string{scope, dir, subdir, kind, model, effort, prompt, strconv.FormatBool(worktree), branch, newBranch, strconv.FormatBool(allowShared)} {
		h.Write([]byte(f))
		h.Write([]byte{0})
	}
	return "cs_" + hex.EncodeToString(h.Sum(nil))
}

// effortPrecheck is the part of checkCreateEffort that needs no catalog: the kind's own
// agents.EffortPolicy. decided is false when the effort still has to be checked against the
// model's catalog row (a kind without the capability, an unknown kind, or EffortByCatalog).
// decided with a nil error allows the effort without consulting the catalog (opencode, kiro).
func effortPrecheck(kind, model string) (decided bool, err error) {
	a, _ := agentreg.Lookup(kind)
	p, ok := a.(agents.EffortPolicy)
	if !ok {
		return false, nil
	}
	t := p.EffortTraits()
	switch t.Rule {
	case agents.EffortInModelID:
		return true, fmt.Errorf("%s は effort を別に指定できません。effort はモデル id に含まれているので、list_models から目的の effort の id を選んでください", kind)
	case agents.EffortNever:
		if t.Reason != "" {
			return true, fmt.Errorf("%s は effort を指定できません（%s）", kind, t.Reason)
		}
		return true, fmt.Errorf("%s は effort を指定できません", kind)
	case agents.EffortCLIJudges:
		return true, nil
	}
	if t.AutoRejectsEffort && (model == "" || strings.EqualFold(model, "auto")) {
		// The launch drops effort for auto, because the CLI refuses it there.
		return true, fmt.Errorf("%s の auto は effort を指定できません。effort を使うなら list_models から model も指定してください", kind)
	}
	return false, nil
}

// checkCreateEffort refuses an effort the child would not run at, naming the ones it would, so
// the caller can correct itself in the same turn. It reads the catalog list_models answers
// from and resolves the model with the launch's own rule (agents.MatchModel): validating
// against any other row than the one that starts lets a value through that the model lacks.
//
// When the catalog cannot be read, or does not name the model unambiguously, the effort is let
// through: the Agent keeps launching on a degraded catalog and refuses unknown models itself,
// and blocking here would also block the retry that replays a create which already went through.
func checkCreateEffort(kind, model, effort string) error {
	if kind == "" {
		kind = "claude"
	}
	if decided, err := effortPrecheck(kind, model); decided {
		return err
	}
	if model == "" {
		// The default is the CLI's own choice (the user's Claude Code settings, codex's
		// config), which no catalog row identifies and which may be a hidden or no-effort
		// model, so no value is known to hold for it.
		return fmt.Errorf("effort を指定するときは model も list_models から指定してください（デフォルトモデルは CLI 側の設定で決まり、その effort を確かめられないため）")
	}
	out, err := agentGET("/agents/" + url.PathEscape(kind) + "/models")
	if err != nil {
		return nil
	}
	var cat struct {
		Models []agents.ModelChoice `json:"models"`
	}
	if json.Unmarshal([]byte(out), &cat) != nil {
		return nil
	}
	matched := agents.MatchModel(model, cat.Models)
	if len(matched) != 1 {
		return nil
	}
	m := matched[0]
	if slices.Contains(m.Efforts, effort) {
		return nil
	}
	if len(m.Efforts) == 0 {
		return fmt.Errorf("%s は effort を指定できません（effort を省略してください）", m.ID)
	}
	return fmt.Errorf("effort %q は %s では使えません。使える値: %s（省略するとモデルのデフォルト）", effort, m.ID, strings.Join(m.Efforts, ", "))
}

// agentCreateSession POSTs /sessions and, crucially, does NOT let a client-side timeout
// turn a successful backend launch into a "failed" tool result the model would retry into
// a duplicate. It waits longer than the shared 15s client (launch does real work), and on
// a timeout OR a create_in_progress conflict it reconciles via the idempotency ledger:
// poll GET /sessions-idempotency/{key} until the session materializes, then return it. If
// the create genuinely failed the ledger clears and the original error is surfaced.
func agentCreateSession(body []byte, key string) (string, error) {
	out, err := agentDoTimeout(http.MethodPost, "/sessions", body, 40*time.Second)
	if err == nil {
		return out, nil
	}
	if key != "" && (isTimeoutErr(err) || isCreateInProgress(err)) {
		if out, ok := agentAwaitCreated(key, 45*time.Second); ok {
			return out, nil
		}
	}
	return "", err
}

func isTimeoutErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isCreateInProgress(err error) bool {
	var he *agentHTTPError
	return errors.As(err, &he) && he.hasCode("create_in_progress")
}

// agentAwaitCreated polls the idempotency lookup until the create resolves. Because the
// lookup returns 202 while still launching (which agentDo would treat as success), it
// inspects the raw status itself: 200 => the session, 202 => keep waiting, a short run of
// 404s => the create failed (or never registered) so give up, transport errors => retry.
func agentAwaitCreated(key string, deadline time.Duration) (string, bool) {
	url_ := agentBaseURL() + "/sessions-idempotency/" + url.PathEscape(key)
	end := time.Now().Add(deadline)
	notFound := 0
	for time.Now().Before(end) {
		status, body := agentRawGET(url_)
		switch {
		case status == http.StatusOK:
			return body, true
		case status == http.StatusAccepted:
			notFound = 0 // still launching
		case status == http.StatusNotFound:
			if notFound++; notFound >= 3 {
				return "", false
			}
		case status == 0:
			// transient transport error (agent momentarily unreachable) — retry
		default:
			return "", false
		}
		time.Sleep(1500 * time.Millisecond)
	}
	return "", false
}

func agentRawGET(fullURL string) (int, string) {
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return 0, ""
	}
	if tok := os.Getenv("AGENT_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(b)
}

type agentHTTPError struct {
	StatusCode int
	Body       string
}

func (e *agentHTTPError) Error() string {
	return fmt.Sprintf("Agent API エラー (%d): %s", e.StatusCode, e.Body)
}

func (e *agentHTTPError) code() string {
	var body struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(e.Body), &body) != nil {
		return ""
	}
	if body.Error.Code != "" {
		return body.Error.Code
	}
	return body.Code
}

func (e *agentHTTPError) hasCode(code string) bool {
	return e.code() == code
}

// AgentSendToSession makes the orchestration contract atomic from the model's point
// of view: try delivery, resume only on the explicit stopped-state response, then
// retry delivery. Other conflicts (for example question_pending) remain errors and
// can never be reported as successful sends.
func AgentSendToSession(name string, body []byte) (out string, resumed bool, err error) {
	inputPath := byAssistant("/sessions/" + url.PathEscape(name) + "/input")
	if peerFrom(body) != "" {
		inputPath = "/sessions/" + url.PathEscape(name) + "/input"
	}
	state, err := agentSessionStatus(name)
	if err != nil {
		return "", false, fmt.Errorf("送信前の状態確認に失敗しました: %w", err)
	}
	if !state.Alive {
		return agentResumeAndSend(name, inputPath, body)
	}
	// /input with confirm (delivery verification) blocks until the turn provably started — up to two
	// evidence windows plus one self-heal — so the client budget must exceed the
	// server-side worst case (AgentPOST's default 15s does not).
	out, err = agentDoTimeout(http.MethodPost, inputPath, body, 45*time.Second)
	if err == nil {
		return out, false, nil
	}
	var httpErr *agentHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict ||
		!(httpErr.hasCode("not_running") || httpErr.hasCode("session_retired")) {
		return "", false, err
	}
	// The session stopped between the status read and input POST (session_retired: auto-run
	// stopped it). Apply the same resume path as an initially stopped session, whose /start
	// decides from the sender's origin whether a retired session may be started.
	return agentResumeAndSend(name, inputPath, body)
}

func agentResumeAndSend(name, inputPath string, body []byte) (out string, resumed bool, err error) {
	startPath := "/sessions/" + url.PathEscape(name) + "/start?" + StartByToolQuery + "=1"
	// A peer message says who sends it, so the Agent can refuse a start that only an automatic
	// sender (a plan review's reviewer) asks for on a retired session. Anything else is deliberate.
	if from := peerFrom(body); from != "" {
		startPath += "&peer_from=" + url.QueryEscape(from)
	}
	if _, err = AgentPOST(startPath, nil); err != nil {
		// Older messages wait there for the member: this one queues behind them, and starts nothing.
		var httpErr *agentHTTPError
		if errors.As(err, &httpErr) && httpErr.hasCode(CodeHeldBack) {
			out, err = agentDoTimeout(http.MethodPost, inputPath, body, 45*time.Second)
			return out, false, err
		}
		return "", false, fmt.Errorf("停止中セッションの再開に失敗しました: %w", err)
	}
	if err = agentWaitSessionReady(name, 30*time.Second, 500*time.Millisecond); err != nil {
		return "", true, err
	}
	// 45s for the same reason as the alive path: /input with confirm blocks until the
	// prompt provably became a turn (delivery verification), beyond AgentPOST's default 15s.
	out, err = agentDoTimeout(http.MethodPost, inputPath, body, 45*time.Second)
	if err != nil {
		return "", true, fmt.Errorf("再開後の送信に失敗しました: %w", err)
	}
	return out, true, nil
}

// StartByToolQuery says on POST /sessions/{name}/start that a tool call asks for the start, not a
// person: the member's session limit applies to it. An older Agent ignores it.
const StartByToolQuery = "by_tool"

// CodeHeldBack is the Agent's refusal to start a session for another one's message.
const CodeHeldBack = "held_back"

func peerFrom(body []byte) string {
	var peer struct {
		PeerFrom string `json:"peer_from"`
	}
	_ = json.Unmarshal(body, &peer)
	return peer.PeerFrom
}

// ByQuery and ByAssistant are how an assistant's tool says on an input or an answer that it is not
// the member's own, which a session of a paused project does not take.
const (
	ByQuery     = "by"
	ByAssistant = "assistant"
)

func byAssistant(path string) string { return path + "?" + ByQuery + "=" + ByAssistant }

type agentSessionState struct {
	Alive bool `json:"alive"`
	Ready bool `json:"ready"`
}

// agentPeerSessionState returns the live state string for list_peer_sessions: the
// Agent's own drive state ("working" / "idle" / "question" / …) or "stopped" when the
// session isn't running. Separate from agentSessionStatus because that one intentionally
// decodes only the two fields the delivery path needs (alive/ready).
func agentPeerSessionState(name string) (string, error) {
	out, err := agentGET("/sessions/" + url.PathEscape(name) + "/status")
	if err != nil {
		return "", err
	}
	var st struct {
		Alive  bool   `json:"alive"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return "", err
	}
	if !st.Alive {
		return "stopped", nil
	}
	return st.Status, nil
}

func agentSessionStatus(name string) (agentSessionState, error) {
	var state agentSessionState
	out, err := agentGET("/sessions/" + url.PathEscape(name) + "/status")
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal([]byte(out), &state); err != nil {
		return state, err
	}
	return state, nil
}

func agentWaitSessionReady(name string, timeout, interval time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		state, err := agentSessionStatus(name)
		if err != nil {
			return fmt.Errorf("再開後の状態確認に失敗しました: %w", err)
		}
		if state.Alive && state.Ready {
			return nil
		}
		if time.Now().Add(interval).After(deadline) {
			return errors.New("セッションを再開しましたが、入力可能になる前にタイムアウトしました")
		}
		time.Sleep(interval)
	}
}

// agentBaseURL derives the loopback URL of the in-container Agent from AGENT_ADDR.
func agentBaseURL() string {
	addr := envOr("AGENT_ADDR", ":7700")
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		port = "7700"
	}
	return "http://127.0.0.1:" + port
}
