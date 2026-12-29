package sessionx

// createSession is being cut into named stages (issue #2930, ADR 0124 Phase 4a). These tests pin
// what the cut must not move: every early return's status, headers and body, byte for byte, and
// the ordering rules the handler's comments spell out. They drive the handler itself, so they
// hold whatever the stages end up being called.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var updateCreateGolden = flag.Bool("update-create-golden", false, "rewrite testdata/create_refusals.golden")

const createGoldenPath = "testdata/create_refusals.golden"

// createProbe is one isolated create endpoint. Nothing in it launches: the tmux launch is a seam
// that fails, so the last early return (tmux_failed) is reachable and no pane is ever started.
type createProbe struct {
	t    *testing.T
	home string
	repo string // a git repository with branches main (checked out) and feature
}

func newCreateProbe(t *testing.T) *createProbe {
	t.Helper()
	isolateAgentState(t)
	useCreateOutcomeDir(t)
	prevLaunch, prevDeliver, prevAlive := launchTmuxFn, deliverInitialPromptFn, sessionAliveFn
	prevStart, prevLcpp := KindStartRefusal, LcppLiveModels
	prevCodex, prevCopilot, prevOpencode, prevRetired := codexModelsFn, copilotModelsFn, opencodeModelsFn, opencodeRetiredFn
	// No CLI is asked for a catalog: an empty one passes any id through (resolveLiveModel), and a
	// case that needs one plants it.
	codexModelsFn = func() []agents.ModelChoice { return nil }
	copilotModelsFn = func() []agents.ModelChoice { return nil }
	opencodeModelsFn = func() []string { return nil }
	opencodeRetiredFn = func(string) bool { return false }
	launchTmuxFn = func(session.Meta, bool) error { return errors.New("probe: launch refused") }
	deliverInitialPromptFn = func(string, string, initialRaise) {}
	sessionAliveFn = func(session.Meta) bool { return false }
	KindStartRefusal, LcppLiveModels = nil, nil
	t.Cleanup(func() {
		launchTmuxFn, deliverInitialPromptFn, sessionAliveFn = prevLaunch, prevDeliver, prevAlive
		KindStartRefusal, LcppLiveModels = prevStart, prevLcpp
		codexModelsFn, copilotModelsFn, opencodeModelsFn, opencodeRetiredFn = prevCodex, prevCopilot, prevOpencode, prevRetired
	})
	p := &createProbe{t: t, home: homeDir()}
	p.repo = filepath.Join(p.home, "repos", "app")
	gitInit(t, p.repo)
	p.meta(session.Meta{Name: "parent1", Kind: session.KindClaude, Origin: session.OriginUser})
	p.meta(session.Meta{Name: "kid", Kind: session.KindClaude, Dir: p.repo,
		Origin: session.OriginSession, OriginSession: "parent1"})
	return p
}

func (p *createProbe) meta(m session.Meta) {
	if m.CreatedAt == "" {
		m.CreatedAt = "2026-10-29T10:00:00+09:00"
	}
	session.WriteMeta(m)
}

// post sends one create through the real handler. name, when set, is the booked name a move's
// in-process create carries (CreateReq.name), which no HTTP body can set.
func (p *createProbe) post(body map[string]any, name string) *httptest.ResponseRecorder {
	p.t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/sessions", bytes.NewReader(b))
	if name == "" {
		HandleCreateSession(rec, r)
		return rec
	}
	var req CreateReq
	if err := json.Unmarshal(b, &req); err != nil {
		p.t.Fatal(err)
	}
	req.name = name
	createSession(rec, r, req)
	return rec
}

// sideEffects is what a refused create must leave as it found it.
type sideEffects struct {
	metas     []string
	repos     []string
	worktrees string
	inflight  string
}

func (p *createProbe) sideEffects() sideEffects {
	p.t.Helper()
	var s sideEffects
	for _, m := range session.ListMetas() {
		s.metas = append(s.metas, m.Name)
	}
	sort.Strings(s.metas)
	ents, _ := os.ReadDir(filepath.Join(p.home, "repos"))
	for _, e := range ents {
		s.repos = append(s.repos, e.Name())
	}
	out, err := exec.Command("git", "-C", p.repo, "worktree", "list", "--porcelain").CombinedOutput()
	if err != nil {
		p.t.Fatalf("git worktree list: %v: %s", err, out)
	}
	s.worktrees = string(out)
	spawnInflight.mu.Lock()
	s.inflight = fmt.Sprint(spawnInflight.n)
	spawnInflight.mu.Unlock()
	return s
}

func (s sideEffects) diff(o sideEffects) string {
	var d []string
	if fmt.Sprint(s.metas) != fmt.Sprint(o.metas) {
		d = append(d, fmt.Sprintf("metas %v -> %v", s.metas, o.metas))
	}
	if fmt.Sprint(s.repos) != fmt.Sprint(o.repos) {
		d = append(d, fmt.Sprintf("repos %v -> %v", s.repos, o.repos))
	}
	if s.worktrees != o.worktrees {
		d = append(d, fmt.Sprintf("worktrees %q -> %q", s.worktrees, o.worktrees))
	}
	if s.inflight != o.inflight {
		d = append(d, fmt.Sprintf("spawn slots %s -> %s", s.inflight, o.inflight))
	}
	return strings.Join(d, "; ")
}

// render is a response as the golden file holds it. The isolated home differs per run, so it
// is spelled $HOME; everything else is verbatim. Headers come from Result(), the snapshot taken
// at WriteHeader: rec.Header() stays writable afterwards and would show a header set too late
// to reach a real client.
func (p *createProbe) render(name string, rec *httptest.ResponseRecorder) string {
	res := rec.Result()
	var b strings.Builder
	fmt.Fprintf(&b, "== %s\nstatus %d\n", name, res.StatusCode)
	keys := make([]string, 0, len(res.Header))
	for k := range res.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range res.Header[k] {
			fmt.Fprintf(&b, "header %s: %s\n", k, strings.ReplaceAll(v, p.home, "$HOME"))
		}
	}
	body, _ := io.ReadAll(res.Body)
	fmt.Fprintf(&b, "body %q\n", strings.ReplaceAll(string(body), p.home, "$HOME"))
	return b.String()
}

// createRefusalCase is one early return of createSession.
type createRefusalCase struct {
	name   string
	setup  func(p *createProbe) // optional: plant state the refusal answers from
	body   func(p *createProbe) map[string]any
	booked string // CreateReq.name (a move's in-process create)
	code   string // the error code the body must carry; "" for a replay
	// leaves is set for the refusals that come after the create's own side effect (a fresh
	// worktree), where "nothing changed" does not hold by design.
	leaves bool
}

// spawn is a create raised by session parent (ADR 0073).
func spawn(parent string, extra map[string]any) map[string]any {
	b := map[string]any{"kind": "claude", "origin": "session", "origin_session": parent}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func reserveDurable(p *createProbe, key string) {
	if err := createLedger.reserve(key); err != nil {
		p.t.Fatal(err)
	}
}

func createRefusalCases() []createRefusalCase {
	inRepo := func(extra map[string]any) func(p *createProbe) map[string]any {
		return func(p *createProbe) map[string]any {
			b := map[string]any{"kind": "claude", "dir": p.repo}
			for k, v := range extra {
				b[k] = v
			}
			return b
		}
	}
	spawnInRepo := func(parent string, extra map[string]any) func(p *createProbe) map[string]any {
		return func(p *createProbe) map[string]any {
			b := spawn(parent, map[string]any{"dir": p.repo})
			for k, v := range extra {
				b[k] = v
			}
			return b
		}
	}
	done := func(key string) func(p *createProbe) {
		return func(p *createProbe) {
			if _, dup := createLedger.begin(key, false); dup {
				p.t.Fatal("begin")
			}
			createLedger.complete(key, []byte(`{"name":"already"}`))
		}
	}
	return []createRefusalCase{
		// Stage 1: kind validation.
		{name: "bad_kind", body: inRepo(map[string]any{"kind": "Codex"}), code: "bad_kind"},
		{name: "bad_kind_under_done_key", setup: done("k-done"),
			body: inRepo(map[string]any{"kind": "Codex", "idempotency_key": "k-done"}), code: "bad_kind"},
		{name: "bad_kind_under_reserved_durable_key", setup: func(p *createProbe) { reserveDurable(p, "k-dur") },
			body: inRepo(map[string]any{"kind": "Codex", "idempotency_key": "k-dur", "idempotency_durable": true}), code: "bad_kind"},

		// Stage 2: the idempotency claim.
		{name: "replay_done", setup: done("k-done"), body: inRepo(map[string]any{"idempotency_key": "k-done"})},
		{name: "in_progress", setup: func(p *createProbe) { createLedger.begin("k-run", false) },
			body: inRepo(map[string]any{"idempotency_key": "k-run"}), code: "create_in_progress"},
		{name: "abandoned", setup: func(p *createProbe) { reserveDurable(p, "k-ab"); createLedger.abandon("k-ab") },
			body: inRepo(map[string]any{"idempotency_key": "k-ab", "idempotency_durable": true}), code: "create_abandoned"},
		{name: "refused_durable", setup: func(p *createProbe) { createLedger.begin("k-ref", true); createLedger.fail("k-ref", nil) },
			body: inRepo(map[string]any{"idempotency_key": "k-ref", "idempotency_durable": true}), code: "create_refused"},
		{name: "outcome_unknown", setup: func(p *createProbe) {
			if err := writeCreateOutcome("k-unk", createOutcomeRecord{State: "bogus"}); err != nil {
				p.t.Fatal(err)
			}
		}, body: inRepo(map[string]any{"idempotency_key": "k-unk", "idempotency_durable": true}), code: "create_outcome_unknown"},
		// A key derived from report_to, not sent: the same claim.
		{name: "in_progress_fingerprint", setup: func(p *createProbe) {
			createLedger.begin(createIdempotencyKey(&CreateReq{Kind: "claude", Dir: p.repo, ReportTo: "conv1"}), false)
		}, body: inRepo(map[string]any{"report_to": "conv1"}), code: "create_in_progress"},

		// Stage 3: refusals that answer from changing state, after the claim.
		{name: "start_refused", setup: func(p *createProbe) { refuseKind(p.t, "codex") },
			body: inRepo(map[string]any{"kind": "codex"}), code: "cli_install_no_space"},
		{name: "start_refused_durable", setup: func(p *createProbe) { refuseKind(p.t, "codex"); reserveDurable(p, "k-sd") },
			body: inRepo(map[string]any{"kind": "codex", "idempotency_key": "k-sd", "idempotency_durable": true}), code: "cli_install_no_space"},
		{name: "start_refused_retry_of_done", setup: func(p *createProbe) { refuseKind(p.t, "codex"); done("k-done")(p) },
			body: inRepo(map[string]any{"kind": "codex", "idempotency_key": "k-done"})},
		{name: "spawn_depth", body: spawnInRepo("kid", nil), code: "spawn_depth"},
		{name: "spawn_depth_retry_of_done", setup: done("k-done"),
			body: spawnInRepo("kid", map[string]any{"idempotency_key": "k-done"})},
		{name: "spawn_depth_retry_in_progress", setup: func(p *createProbe) { createLedger.begin("k-run", false) },
			body: spawnInRepo("kid", map[string]any{"idempotency_key": "k-run"}), code: "create_in_progress"},
		{name: "spawn_unknown_parent", body: spawnInRepo("ghost", nil), code: "spawn_unknown_parent"},
		{name: "spawn_kind_refused", body: spawnInRepo("parent1", map[string]any{"kind": "shell"}), code: "spawn_kind_refused"},
		{name: "spawn_budget", setup: func(p *createProbe) {
			p.meta(session.Meta{Name: "full", Kind: session.KindClaude, Origin: session.OriginUser})
			for i := 0; i < session.SpawnChildLimit(); i++ {
				p.meta(session.Meta{Name: fmt.Sprintf("fullkid%d", i), Kind: session.KindClaude, Dir: p.repo,
					Origin: session.OriginSession, OriginSession: "full"})
			}
		}, body: spawnInRepo("full", nil), code: "spawn_budget"},

		// Stage 4: request and driver validation.
		{name: "bad_title", body: inRepo(map[string]any{"title": "a\x01b"}), code: "bad_title"},
		{name: "bad_mode", body: inRepo(map[string]any{"mode": "fast"}), code: "bad_mode"},
		{name: "bad_spend_cap", body: inRepo(map[string]any{"spend_cap_usd": -1}), code: "bad_spend_cap"},
		{name: "permission_choice_unsupported", body: inRepo(map[string]any{"kind": "shell", "skip_permissions": false}),
			code: "permission_choice_unsupported"},
		{name: "driver_unsupported", body: inRepo(map[string]any{"driver": "managed"}), code: "driver_unsupported"},
		{name: "bad_driver", body: inRepo(map[string]any{"driver": "warp"}), code: "bad_driver"},

		// The order between and inside stages 3 and 4: with two refusals due, the earlier one
		// answers. A spawn refused in stage 4 has already reserved its slot, and the side-effect
		// check sees it handed back.
		{name: "order_start_before_spawn", setup: func(p *createProbe) { refuseKind(p.t, "codex") },
			body: spawnInRepo("kid", map[string]any{"kind": "codex"}), code: "cli_install_no_space"},
		{name: "order_spawn_depth_before_kind", body: spawnInRepo("kid", map[string]any{"kind": "shell"}), code: "spawn_depth"},
		{name: "order_spawn_before_title", body: spawnInRepo("kid", map[string]any{"title": "a\x01b"}), code: "spawn_depth"},
		{name: "order_title_before_mode", body: inRepo(map[string]any{"title": "a\x01b", "mode": "fast"}), code: "bad_title"},
		{name: "order_mode_before_spend_cap", body: inRepo(map[string]any{"mode": "fast", "spend_cap_usd": -1}), code: "bad_mode"},
		{name: "order_spend_cap_before_permission", body: inRepo(map[string]any{"kind": "shell", "spend_cap_usd": -1,
			"skip_permissions": false}), code: "bad_spend_cap"},
		{name: "order_permission_before_driver", body: inRepo(map[string]any{"kind": "shell", "skip_permissions": false,
			"driver": "warp"}), code: "permission_choice_unsupported"},
		{name: "order_driver_before_model", body: inRepo(map[string]any{"kind": "lcpp", "driver": "warp"}), code: "bad_driver"},
		{name: "spawn_slot_released_on_bad_title", body: spawnInRepo("parent1", map[string]any{"title": "a\x01b"}), code: "bad_title"},
		{name: "spawn_slot_released_on_bad_driver", body: spawnInRepo("parent1", map[string]any{"driver": "warp"}), code: "bad_driver"},

		// Stage 5: model checks.
		{name: "lcpp_disabled", setup: func(p *createProbe) { writeLcppEnabledPref(p.t, false) },
			body: inRepo(map[string]any{"kind": "lcpp", "model": "m1"}), code: "lcpp_disabled"},
		{name: "lcpp_no_model", body: inRepo(map[string]any{"kind": "lcpp"}), code: "bad_model"},
		{name: "model_hidden", setup: func(p *createProbe) { writeHiddenModelsPref(p.t, `{"claude":["opus"]}`) },
			body: inRepo(map[string]any{"model": "opus"}), code: "model_hidden"},
		{name: "lcpp_model_not_in_catalog", setup: func(p *createProbe) {
			LcppLiveModels = func(context.Context) []agents.ModelChoice {
				return []agents.ModelChoice{{ID: "qwen3-8b", Label: "qwen3-8b"}}
			}
		}, body: inRepo(map[string]any{"kind": "lcpp", "model": "llama-zz"}), code: "bad_model"},

		// Stage 6: working copy and subdir.
		{name: "worktree_without_dir", body: inRepo(map[string]any{"dir": "", "worktree": true}), code: "bad_dir"},
		{name: "worktree_branch_in_use", setup: func(p *createProbe) {
			runIntegrationGit(p.t, p.repo, "worktree", "add", filepath.Join(p.home, "repos", "app@feature"), "feature")
		}, body: inRepo(map[string]any{"worktree": true, "use_existing": true, "branch": "feature"}),
			code: "sessionx-stub:ErrCodeBranchInUse"}, // the package tests' gitx stub spells the code
		{name: "worktree_branch_exists", body: inRepo(map[string]any{"worktree": true, "new_branch": "feature"}),
			code: "branch_exists"},
		{name: "clone_failed", body: inRepo(map[string]any{"dir": "", "remote_url": "-x"}), code: "clone_failed"},
		{name: "dir_missing", body: func(p *createProbe) map[string]any {
			return map[string]any{"kind": "claude", "dir": filepath.Join(p.home, "absent")}
		}, code: "bad_dir"},
		{name: "spawn_working_copy_busy", setup: func(p *createProbe) {
			p.meta(session.Meta{Name: "busy", Kind: session.KindShell, Dir: p.repo, Origin: session.OriginUser})
			sessionAliveFn = func(m session.Meta) bool { return m.Name == "busy" }
		}, body: spawnInRepo("parent1", nil), code: "spawn_working_copy_busy"},
		// An empty dir is home by the time the check runs.
		{name: "spawn_working_copy_busy_home", setup: func(p *createProbe) {
			p.meta(session.Meta{Name: "athome", Kind: session.KindShell, Dir: p.home, Origin: session.OriginUser})
			sessionAliveFn = func(m session.Meta) bool { return m.Name == "athome" }
		}, body: func(p *createProbe) map[string]any { return spawn("parent1", nil) }, code: "spawn_working_copy_busy"},
		{name: "subdir_outside", body: inRepo(map[string]any{"subdir": "../x"}), code: "bad_subdir"},
		{name: "subdir_missing", body: inRepo(map[string]any{"subdir": "nope"}), code: "bad_subdir"},

		// Stage 7: identity and title.
		{name: "name_taken", booked: "kid", body: inRepo(nil), code: "name_taken"},
		{name: "ssm_without_target", body: inRepo(map[string]any{"kind": "ssm"}), code: "bad_ssm"},
		{name: "studio_from_spawn", body: spawnInRepo("parent1", map[string]any{"studio": "st1"}), code: "bad_studio"},
		{name: "studio_bad_id", body: inRepo(map[string]any{"studio": "a/b"}), code: "bad_studio"},

		// Stages 8-9: prompt arming, publish and launch.
		{name: "launch_failed", body: inRepo(map[string]any{"initial_prompt": "hi"}), code: "tmux_failed"},
		{name: "studio_unbindable", body: inRepo(map[string]any{"studio": "0123abcd-0000-4000-8000-00000000abcd"}), code: "studio_unavailable"},
		{name: "managed_launch_failed", setup: func(p *createProbe) {
			useLockingDriver(p.t, session.KindCodex, &lockingDriver{resumeErr: errors.New("probe: runtime down")})
		}, body: inRepo(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "hi"})},
		{name: "launch_failed_durable", setup: func(p *createProbe) { reserveDurable(p, "k-lf") },
			body: inRepo(map[string]any{"idempotency_key": "k-lf", "idempotency_durable": true}), code: "tmux_failed"},

		// Stage 5 again: the live catalogs, through their seams, and the order inside the stage.
		{name: "codex_model_not_in_catalog", setup: plantCatalogs,
			body: inRepo(map[string]any{"kind": "codex", "model": "gpt-9"}), code: "bad_model"},
		{name: "codex_hidden_model_dropped_from_catalog", setup: func(p *createProbe) {
			plantCatalogs(p)
			writeHiddenModelsPref(p.t, `{"codex":["gpt-5.6-sol"]}`)
		}, body: inRepo(map[string]any{"kind": "codex", "model": "sol"}), code: "bad_model"},
		{name: "copilot_model_not_in_catalog", setup: plantCatalogs,
			body: inRepo(map[string]any{"kind": "copilot", "model": "gpt-9"}), code: "bad_model"},
		{name: "opencode_model_not_in_catalog", setup: plantCatalogs,
			body: inRepo(map[string]any{"kind": "opencode", "model": "opencode/zz"}), code: "bad_model"},
		{name: "opencode_model_retired", setup: plantCatalogs,
			body: inRepo(map[string]any{"kind": "opencode", "model": "opencode/old-free"}), code: "bad_model"},
		{name: "order_lcpp_disabled_before_no_model", setup: func(p *createProbe) { writeLcppEnabledPref(p.t, false) },
			body: inRepo(map[string]any{"kind": "lcpp"}), code: "lcpp_disabled"},
		{name: "order_hidden_before_catalog", setup: func(p *createProbe) {
			plantCatalogs(p)
			writeHiddenModelsPref(p.t, `{"codex":["gpt-9"]}`)
		}, body: inRepo(map[string]any{"kind": "codex", "model": "gpt-9"}), code: "model_hidden"},
		{name: "order_model_before_dir", setup: plantCatalogs, body: func(p *createProbe) map[string]any {
			return map[string]any{"kind": "codex", "model": "gpt-9", "dir": filepath.Join(p.home, "absent")}
		}, code: "bad_model"},

		// Stage 6 again: the rest of its refusals and the order inside the stage.
		{name: "svn_no_worktree", setup: func(p *createProbe) {
			if err := os.MkdirAll(filepath.Join(p.home, "repos", "svnwc", ".svn"), 0o755); err != nil {
				p.t.Fatal(err)
			}
		}, body: func(p *createProbe) map[string]any {
			return map[string]any{"kind": "claude", "dir": "repos/svnwc", "worktree": true}
		}, code: "svn_no_worktree"},
		{name: "worktree_branch_exists_remote", setup: plantRemoteBranch,
			body: inRepo(map[string]any{"worktree": true, "new_branch": "remote-only"}), code: "branch_exists_remote"},
		{name: "dir_missing_relative", body: func(p *createProbe) map[string]any {
			return map[string]any{"kind": "claude", "dir": "nope"}
		}, code: "bad_dir"},
		{name: "order_dir_before_working_copy", body: func(p *createProbe) map[string]any {
			return spawn("parent1", map[string]any{"dir": filepath.Join(p.home, "absent")})
		}, code: "bad_dir"},
		{name: "order_working_copy_before_subdir", setup: func(p *createProbe) {
			p.meta(session.Meta{Name: "busy", Kind: session.KindShell, Dir: p.repo, Origin: session.OriginUser})
			sessionAliveFn = func(m session.Meta) bool { return m.Name == "busy" }
		}, body: spawnInRepo("parent1", map[string]any{"subdir": "../x"}), code: "spawn_working_copy_busy"},
		// The subdir is checked inside the fresh worktree, where an untracked folder of the
		// parent does not exist. The worktree is made first, by design.
		{name: "subdir_checked_in_the_worktree", setup: func(p *createProbe) {
			if err := os.MkdirAll(filepath.Join(p.repo, "untracked"), 0o755); err != nil {
				p.t.Fatal(err)
			}
		}, body: inRepo(map[string]any{"worktree": true, "new_branch": "wt-sub", "subdir": "untracked"}),
			code: "bad_subdir", leaves: true},

		{name: "space_not_found", body: func(p *createProbe) map[string]any {
			return map[string]any{"kind": "claude", "space": map[string]any{"folder": "absent"}}
		}, code: "space_not_found"},
		// ~/spaces is a file, so no space can be made in it.
		{name: "space_create_failed", setup: func(p *createProbe) {
			if err := os.WriteFile(filepath.Join(p.home, "spaces"), nil, 0o644); err != nil {
				p.t.Fatal(err)
			}
		}, body: func(p *createProbe) map[string]any {
			return map[string]any{"kind": "claude", "space": map[string]any{"name": "Notes"}}
		}, code: "space_create_failed"},

		// Stages 7-9 again: the identity and studio refusals, their order, and the move target's
		// meta write.
		{name: "order_name_before_ssm", booked: "kid", body: inRepo(map[string]any{"kind": "ssm"}), code: "name_taken"},
		{name: "order_ssm_before_studio", body: inRepo(map[string]any{"kind": "ssm", "studio": "a/b"}), code: "bad_ssm"},
		{name: "order_studio_spawn_before_id", body: spawnInRepo("parent1", map[string]any{"studio": "a/b"}), code: "bad_studio"},
		{name: "studio_kind_unsupported", body: inRepo(map[string]any{"kind": "opencode", "driver": "managed",
			"studio": probeStudio}), code: "studio_kind_unsupported"},
		{name: "studio_not_found", setup: func(p *createProbe) { stubStudio(p, imagegen.ErrStudioNotFound, nil) },
			body: inRepo(map[string]any{"studio": probeStudio}), code: "no_studio"},
		{name: "studio_bound_elsewhere", setup: func(p *createProbe) { stubStudio(p, imagegen.ErrStudioBound, nil) },
			body: inRepo(map[string]any{"studio": probeStudio}), code: "studio_bound"},
		{name: "studio_bind_failed", setup: func(p *createProbe) { stubStudio(p, errors.New("probe: disk"), nil) },
			body: inRepo(map[string]any{"studio": probeStudio}), code: "studio_bind_failed"},
		{name: "studio_launch_failed", setup: func(p *createProbe) { stubStudio(p, nil, nil) },
			body: inRepo(map[string]any{"studio": probeStudio}), code: "tmux_failed"},
		{name: "move_target_meta_write_failed", setup: func(p *createProbe) {
			launchTmuxFn = func(session.Meta, bool) error { return nil }
			prev, prevStop := writeMoveTargetMeta, stopUnpublishedLaunch
			writeMoveTargetMeta = func(session.Meta) error { return errors.New("no space left on device") }
			stopUnpublishedLaunch = func(session.Meta) error { return nil }
			p.t.Cleanup(func() { writeMoveTargetMeta, stopUnpublishedLaunch = prev, prevStop })
		}, booked: "mv1", body: inRepo(map[string]any{"initial_prompt": "hi"}), code: "meta_write_failed"},
	}
}

// probeStudio is a well-formed studio id (paths.ValidIDSegment).
const probeStudio = "0123abcd-0000-4000-8000-00000000abcd"

// stubStudio stands in for the studio store: the bind answers err, and calls, when set,
// records every call as "bind <studio> <session> <previous>".
func stubStudio(p *createProbe, err error, calls *[]string) {
	prev := imagegen.BindStudioSession
	imagegen.BindStudioSession = func(studio, sess, previous string) (string, error) {
		if calls != nil {
			*calls = append(*calls, "bind "+studio+" "+sess+" "+previous)
		}
		return "", err
	}
	p.t.Cleanup(func() { imagegen.BindStudioSession = prev })
}

// plantCatalogs gives the live-catalog kinds a known catalog. opencode reports opencode/old-free
// as retired, the way its daemon read does for a model that has gone.
func plantCatalogs(p *createProbe) {
	codexModelsFn = func() []agents.ModelChoice {
		return []agents.ModelChoice{{ID: "gpt-5.6-sol", Label: "GPT-5.6 Sol"}, {ID: "gpt-5.5", Label: "GPT-5.5"}}
	}
	copilotModelsFn = func() []agents.ModelChoice {
		return []agents.ModelChoice{{ID: "claude-sonnet-5", Label: "Claude Sonnet 5"}, {ID: "gpt-5.5", Label: "GPT-5.5"}}
	}
	opencodeModelsFn = func() []string { return []string{"opencode/big-pickle", "opencode/grok-code"} }
	opencodeRetiredFn = func(id string) bool { return id == "opencode/old-free" }
}

// plantRemoteBranch gives the probe's repository an origin that has a branch the local
// repository does not, already fetched.
func plantRemoteBranch(p *createProbe) {
	bare := filepath.Join(p.home, "origin.git")
	runIntegrationGit(p.t, p.home, "init", "--bare", "-b", "main", bare)
	runIntegrationGit(p.t, p.repo, "remote", "add", "origin", bare)
	runIntegrationGit(p.t, p.repo, "push", "-q", "origin", "main", "main:remote-only")
	runIntegrationGit(p.t, p.repo, "fetch", "-q", "origin")
}

// writeHiddenModelsPref writes ui-prefs hiddenModels; call it after isolateAgentState.
func writeHiddenModelsPref(t *testing.T, hidden string) {
	t.Helper()
	path := filepath.Join(homeDir(), ".config", "agent-fleet", "ui-prefs.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"hiddenModels":`+hidden+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Every early return of createSession answers byte-identically to the golden file, which was
// recorded from the handler before it was cut into stages, and leaves no meta, clone, worktree
// or spawn slot behind. A response that moves is a behaviour change, not a refactor.
func TestCreateSessionEarlyReturnsAreByteIdentical(t *testing.T) {
	var got strings.Builder
	for _, tc := range createRefusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			p := newCreateProbe(t)
			if tc.setup != nil {
				tc.setup(p)
			}
			before := p.sideEffects()
			rec := p.post(tc.body(p), tc.booked)
			if tc.code != "" && !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Errorf("= %d %s, want code %s", rec.Code, rec.Body, tc.code)
			}
			if tc.leaves {
				// The copy a refused launch leaves behind is recorded as created with no session.
				found := 0
				for _, e := range p.sideEffects().repos {
					if !strings.Contains(e, "@") {
						continue
					}
					found++
					if _, st := gitx.ReadWorktreeCreatorState(filepath.Join(p.home, "repos", e)); st != gitx.CreatorStateNone {
						t.Errorf("worktree %s left by a refused launch has creator state %q, want none", e, st)
					}
				}
				if found == 0 {
					t.Errorf("a refused launch that leaves its side effect left no worktree")
				}
			}
			if d := before.diff(p.sideEffects()); d != "" && !tc.leaves {
				t.Errorf("a refused create left side effects: %s", d)
			}
			got.WriteString(p.render(tc.name, rec))
		})
	}
	if *updateCreateGolden {
		if err := os.WriteFile(createGoldenPath, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(createGoldenPath)
	if err != nil {
		t.Fatalf("%v (record it with -update-create-golden on the unchanged handler)", err)
	}
	if got.String() != string(want) {
		t.Errorf("responses differ from %s:\n%s", createGoldenPath, lineDiff(string(want), got.String()))
	}
}

// lineDiff names the first differing lines, enough to find the case.
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var out []string
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			out = append(out, fmt.Sprintf("line %d\n  want %s\n  got  %s", i+1, a, b))
			if len(out) == 5 {
				break
			}
		}
	}
	return strings.Join(out, "\n")
}

// A refused kind is answered before the idempotency claim: a durable key reserved for the
// create is still only reserved afterwards (a claim would have turned it refused for good), and
// a key whose create already finished does not replay that session for a request it never made.
func TestCreateRefusedKindLeavesNoLedgerEntry(t *testing.T) {
	p := newCreateProbe(t)
	reserveDurable(p, "k-dur")
	durable := map[string]any{"kind": "Codex", "dir": p.repo, "idempotency_key": "k-dur", "idempotency_durable": true}
	if rec := p.post(durable, ""); rec.Code != http.StatusBadRequest || rec.Result().Header.Get(createOutcomeHeader) != "" {
		t.Fatalf("refused kind = %d %v, want 400 with no outcome header", rec.Code, rec.Result().Header)
	}
	if e, ok := createLedger.lookup("k-dur"); !ok || e.state != createReserved {
		t.Fatalf("the reserved key is %+v (found=%v) after a refused kind, want still reserved", e, ok)
	}
	// Control: a registered kind refused further down does claim the key, and the probe sees it.
	durable["kind"], durable["dir"] = "claude", filepath.Join(p.home, "absent")
	if rec := p.post(durable, ""); rec.Code != http.StatusBadRequest || rec.Result().Header.Get(createOutcomeHeader) != "refused" {
		t.Fatalf("control = %d %v, want 400 refused through the outcome writer", rec.Code, rec.Result().Header)
	}
	if e, _ := createLedger.lookup("k-dur"); e.state != createRefused {
		t.Fatalf("control: the key is %+v, want refused", e)
	}
}

// A queue's durable create that is refused because of its recipe keeps the answer and the recipe
// the request named with the key, and the abandon answer carries them after a restart too: a Control
// Plane that lost the create's answer reads the reason there. The recipe is the request's own even
// when the create had resolved the member's default route by then, since the Control Plane compares
// it with the recipe it sent. Every other refused key answers without it, and leaves nothing of the
// refusal on disk: a handoff's, whatever it was refused for, and a queue's for another reason.
func TestRefusedQueueCreateIsToldByTheAbandonAnswer(t *testing.T) {
	p := newCreateProbe(t)
	usePolicy(t, noSubscriptions)
	setAnthropicKey(t, "sk-ant-api03-test")
	writeCreatePrefs(t, map[string]any{
		"hiddenModels":        map[string]any{"claude": []string{"opus"}},
		"agentLaunchDefaults": map[string]any{"claude": map[string]any{"route": map[string]any{"route": "anthropic-api"}}},
	})
	const notCreated = `{"error":{"code":"not_created","message":"no session was or will be created under this key"}`
	abandon := func(key string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/sessions-idempotency/"+key+"/abandon", nil)
		r.SetPathValue("key", key)
		HandleIdempotencyAbandon(rec, r)
		if rec.Code != http.StatusNotFound || rec.Header().Get(createKeyHeader) != key {
			t.Fatalf("abandon of %s = %d %v", key, rec.Code, rec.Header())
		}
		return strings.TrimSpace(rec.Body.String())
	}
	long := strings.Repeat("e", refusedCreateRecipeMax)
	for _, tc := range []struct {
		name    string
		set     map[string]any
		handoff bool
		code    string
		recipe  string // "" keeps nothing
		catalog string // codex's one model, "gpt-x" when empty
	}{
		{name: "bad_model", set: map[string]any{"kind": "codex", "model": "opus", "effort": "high"}, code: "bad_model",
			recipe: `"kind":"codex","model":"opus","effort":"high","route":""`},
		{name: "a message longer than what is kept of it", set: map[string]any{"kind": "codex", "model": "opus"}, code: "bad_model",
			recipe: `"kind":"codex","model":"opus","effort":"","route":""`, catalog: "gpt-" + strings.Repeat("y", 200<<10)},
		{name: "refused after the default route was filled in", set: map[string]any{"model": "opus"}, code: "model_hidden",
			recipe: `"kind":"claude","model":"opus","effort":"","route":""`},
		{name: "not about the recipe", set: map[string]any{"model": "haiku", "dir": filepath.Join(p.home, "absent")}, code: "bad_dir"},
		{name: "recipe past the bound", set: map[string]any{"kind": "codex", "model": "opus", "effort": long}, code: "bad_model"},
		{name: "a handoff's create", set: map[string]any{"kind": "codex", "model": "opus"}, handoff: true, code: "bad_model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "k-" + strings.ReplaceAll(strings.ReplaceAll(tc.name, " ", "-"), "'", "")
			body := queueBody(p, []map[string]any{{"id": "m-1", "kind": "text", "body": "do it", "provenance": "member"}})
			if tc.handoff {
				body = map[string]any{"dir": p.repo, "idempotency_durable": true}
			}
			body["idempotency_key"] = key
			for k, v := range tc.set {
				body[k] = v
			}
			catalog := tc.catalog
			if catalog == "" {
				catalog = "gpt-x"
			}
			codexModelsFn = func() []agents.ModelChoice { return []agents.ModelChoice{{ID: catalog}} }
			reserveDurable(p, key)
			rec := p.post(body, "")
			if len(rec.Body.String()) < len(tc.catalog) {
				t.Fatalf("the answer is %d bytes: it does not list the long id", rec.Body.Len())
			}
			var sent struct {
				Error struct{ Code, Message string } `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &sent); err != nil || rec.Code != http.StatusBadRequest ||
				sent.Error.Code != tc.code || rec.Header().Get(createOutcomeHeader) != "refused" {
				t.Fatalf("create = %d %s", rec.Code, rec.Body)
			}
			want := notCreated + "}"
			if tc.recipe != "" {
				msg, _ := json.Marshal(clipRunes(sent.Error.Message, refusedCreateMessageMax))
				want = notCreated + `,"refused":{"status":400,"code":"` + tc.code + `","message":` + string(msg) + `,` + tc.recipe + `}}`
			}
			for _, when := range []string{"same process", "after a restart"} {
				if got := abandon(key); got != want {
					t.Fatalf("%s: abandon = %s\nwant %s", when, got, want)
				}
				createLedger = &createSessionLedger{m: map[string]*createLedgerEntry{}}
			}
			raw, err := os.ReadFile(createOutcomePath(key))
			if err != nil || strings.Contains(string(raw), `"refusal"`) != (tc.recipe != "") {
				t.Fatalf("record on disk: %s (%v)", raw, err)
			}
		})
	}

	reserveDurable(p, "k-ab")
	if got := abandon("k-ab"); got != notCreated+"}" {
		t.Fatalf("abandoned key: %s", got)
	}
	if err := os.WriteFile(createOutcomePath("k-old"), []byte(`{"key":"k-old","state":"refused","at":"2026-12-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := abandon("k-old"); got != notCreated+"}" {
		t.Fatalf("a refusal an earlier Agent recorded: %s", got)
	}
}

// What is kept of a refused create's answer: a 400 about the recipe, its message clipped.
func TestRefusedCreateAnswered(t *testing.T) {
	asked := recipeOfCreate(&CreateReq{Kind: "opencode", Model: "m", Effort: "low", Route: &routes.Selection{Route: "bedrock", Connection: "p@r"}})
	if want := (refusedCreate{Kind: "opencode", Model: "m", Effort: "low", Route: "bedrock"}); asked != want {
		t.Fatalf("recipe = %+v", asked)
	}
	for _, code := range []string{"bad_model", "model_hidden", "bad_route", "route_unsupported", "route_model_mismatch"} {
		got := asked.answered(400, []byte(`{"error":{"code":"`+code+`","message":"`+strings.Repeat("x", 5000)+`"}}`))
		if got == nil || got.Status != 400 || got.Code != code || got.Model != "m" || len(got.Message) > refusedCreateMessageMax+len("…") {
			t.Fatalf("%s kept as %+v", code, got)
		}
	}
	for _, tc := range []struct {
		status int
		body   string
	}{{0, ""}, {400, "not json"}, {400, `{"error":{"message":"m"}}`}, {400, `{"error":{"code":"clone_failed","message":"m"}}`},
		{500, `{"error":{"code":"bad_model"}}`}} {
		if got := asked.answered(tc.status, []byte(tc.body)); got != nil {
			t.Errorf("%d %q kept %+v", tc.status, tc.body, got)
		}
	}
	// A body past the bound is cut, not held: the key is refused without its answer.
	w := &createOutcomeWriter{ResponseWriter: httptest.NewRecorder(), key: "k", keep: true}
	w.WriteHeader(http.StatusBadRequest)
	for range 3 {
		if n, err := w.Write(make([]byte, refusedCreateBodyMax/2+1)); n != refusedCreateBodyMax/2+1 || err != nil {
			t.Fatalf("write = %d %v", n, err)
		}
	}
	if w.refusal.Len() != refusedCreateBodyMax {
		t.Fatalf("held %d bytes", w.refusal.Len())
	}
	// Nothing is held of an answer that is never kept.
	for _, w := range []*createOutcomeWriter{{key: "not a queue's"}, {key: "another status", keep: true}} {
		w.ResponseWriter = httptest.NewRecorder()
		status := http.StatusBadRequest
		if w.keep {
			status = http.StatusBadGateway
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("x"))
		if w.refusal.Len() != 0 || w.Header().Get(createOutcomeHeader) != "refused" {
			t.Errorf("%s: held %d bytes, headers %v", w.key, w.refusal.Len(), w.Header())
		}
	}
}

// The spawn refusals run after the claim: the retry of a create that already made its child is
// replayed, not refused, and one still in flight is create_in_progress.
func TestSpawnRefusalsAnswerAfterTheClaim(t *testing.T) {
	p := newCreateProbe(t)
	if _, dup := createLedger.begin("k-done", false); dup {
		t.Fatal("begin")
	}
	createLedger.complete("k-done", []byte(`{"name":"already"}`))
	createLedger.begin("k-run", false)
	for key, want := range map[string]int{"k-done": http.StatusOK, "k-run": http.StatusConflict, "": http.StatusConflict} {
		body := spawn("kid", map[string]any{"dir": p.repo})
		if key != "" {
			body["idempotency_key"] = key
		}
		rec := p.post(body, "")
		refused := strings.Contains(rec.Body.String(), "spawn_depth")
		if rec.Code != want || refused != (key == "") {
			t.Errorf("key %q = %d %s, want %d (spawn_depth only without a claim to answer)", key, rec.Code, rec.Body, want)
		}
	}
}

// Driver, model and spawn validation all answer before the create's first side effect: a
// worktree launch that is refused leaves no worktree and no branch. The control shows the same
// launch, valid, does create one — so "nothing changed" is a probe that can see a change.
func TestCreateValidationRunsBeforeAnySideEffect(t *testing.T) {
	wt := func(extra map[string]any) func(p *createProbe) map[string]any {
		return func(p *createProbe) map[string]any {
			b := map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "new_branch": "probe-wt"}
			for k, v := range extra {
				b[k] = v
			}
			return b
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(p *createProbe)
		body  func(p *createProbe) map[string]any
		code  string
	}{
		{"spawn_depth", nil, wt(map[string]any{"origin": "session", "origin_session": "kid"}), "spawn_depth"},
		{"start_refused", func(p *createProbe) { refuseKind(p.t, "codex") }, wt(map[string]any{"kind": "codex"}), "cli_install_no_space"},
		{"bad_driver", nil, wt(map[string]any{"driver": "warp"}), "bad_driver"},
		{"driver_unsupported", nil, wt(map[string]any{"driver": "managed"}), "driver_unsupported"},
		{"lcpp_no_model", nil, wt(map[string]any{"kind": "lcpp"}), "bad_model"},
		{"model_hidden", func(p *createProbe) { writeHiddenModelsPref(p.t, `{"claude":["opus"]}`) },
			wt(map[string]any{"model": "opus"}), "model_hidden"},
		{"lcpp_model_not_in_catalog", func(p *createProbe) {
			LcppLiveModels = func(context.Context) []agents.ModelChoice { return []agents.ModelChoice{{ID: "qwen3-8b"}} }
		}, wt(map[string]any{"kind": "lcpp", "model": "llama-zz"}), "bad_model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCreateProbe(t)
			if tc.setup != nil {
				tc.setup(p)
			}
			before := p.sideEffects()
			rec := p.post(tc.body(p), "")
			if !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("= %d %s, want %s", rec.Code, rec.Body, tc.code)
			}
			if d := before.diff(p.sideEffects()); d != "" {
				t.Errorf("refused after a side effect: %s", d)
			}
		})
	}
	t.Run("control", func(t *testing.T) {
		p := newCreateProbe(t)
		before := p.sideEffects()
		rec := p.post(wt(nil)(p), "")
		if !strings.Contains(rec.Body.String(), `"tmux_failed"`) {
			t.Fatalf("= %d %s, want the probe's launch failure", rec.Code, rec.Body)
		}
		if d := before.diff(p.sideEffects()); !strings.Contains(d, "worktrees") {
			t.Fatalf("a valid worktree launch left no worktree (%q): the probe cannot see a side effect", d)
		}
	})
}

// The working-copy check compares the RESOLVED dir: an empty dir is home and a relative one is
// joined onto home before it runs, so both find the session already working there.
func TestSpawnWorkingCopyCheckUsesTheResolvedDir(t *testing.T) {
	for _, dir := range []string{"", "repos/app"} {
		p := newCreateProbe(t)
		target := p.home
		if dir != "" {
			target = filepath.Join(p.home, dir)
		}
		p.meta(session.Meta{Name: "busy", Kind: session.KindShell, Dir: target, Origin: session.OriginUser})
		sessionAliveFn = func(m session.Meta) bool { return m.Name == "busy" }
		rec := p.post(spawn("parent1", map[string]any{"dir": dir}), "")
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "spawn_working_copy_busy") {
			t.Errorf("dir %q = %d %s, want 409 spawn_working_copy_busy", dir, rec.Code, rec.Body)
		}
	}
}

// The live-catalog seams are the CLIs' own functions: the proof that routing the create through
// them changed nothing in production.
func TestCreateCatalogSeamsAreTheCLIs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		seam, real any
	}{
		{"codex", codexModelsFn, codex.Models},
		{"copilot", copilotModelsFn, copilot.Models},
		{"opencode", opencodeModelsFn, opencode.Models},
		{"opencode retired", opencodeRetiredFn, opencode.Retired},
	} {
		if reflect.ValueOf(tc.seam).Pointer() != reflect.ValueOf(tc.real).Pointer() {
			t.Errorf("the %s seam is not the CLI's function", tc.name)
		}
	}
}

// A short model name is expanded against the live catalog before the launch, and a hidden model
// is not a candidate for that expansion.
func TestCreateResolvesLiveModelsBeforeTheLaunch(t *testing.T) {
	for _, tc := range []struct {
		kind, model, want string
	}{
		{"codex", "sol", "gpt-5.6-sol"},
		{"copilot", "claude-sonnet", "claude-sonnet-5"},
		{"opencode", "pickle", "opencode/big-pickle"},
		{"lcpp", "qwen3", "qwen3-8b"},
		{"claude", "opus", "opus"}, // no live catalog: passed through as sent
	} {
		p := newCreateProbe(t)
		plantCatalogs(p)
		LcppLiveModels = func(context.Context) []agents.ModelChoice { return []agents.ModelChoice{{ID: "qwen3-8b"}} }
		var launched string
		launchTmuxFn = func(m session.Meta, _ bool) error { launched = m.Model; return errors.New("probe") }
		if tc.kind == "lcpp" { // managed only: the model reaches the driver instead
			prev := managedDrivers[tc.kind]
			managedDrivers[tc.kind] = modelProbeDriver{got: &launched}
			t.Cleanup(func() { managedDrivers[tc.kind] = prev })
		}
		rec := p.post(map[string]any{"kind": tc.kind, "dir": p.repo, "model": tc.model}, "")
		if got := launched; got != tc.want {
			t.Errorf("%s %q launched with model %q (%d %s), want %q", tc.kind, tc.model, got, rec.Code, rec.Body, tc.want)
		}
	}
}

// A worktree that git cannot make is a 502 worktree_failed. Kept out of the golden: the message
// is git's own and moves with its version.
func TestCreateWorktreeFailureIsBadGateway(t *testing.T) {
	p := newCreateProbe(t)
	rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "worktree": true, "use_existing": true, "branch": "nope"}, "")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"worktree_failed"`) {
		t.Fatalf("= %d %s, want 502 worktree_failed", rec.Code, rec.Body)
	}
}

// modelProbeDriver records the model a managed launch asked for, and fails the launch.
type modelProbeDriver struct {
	agents.Driver
	got *string
}

func (d modelProbeDriver) Resume(m session.Meta) (agents.ThreadHandle, error) {
	*d.got = m.Model
	return nil, errors.New("probe")
}

// What an undone launch could not take back is in the answer: the member has to remove it by hand.
func TestWorktreeRefusalNamesWhatIsLeft(t *testing.T) {
	const left = " (the working copy x is still there)"
	for code, err := range map[string]error{
		"worktree_failed": errors.New("probe: no fast-forward"),
		"branch_diverged": gitx.ErrBranchDiverged,
	} {
		rec := httptest.NewRecorder()
		w := &worktreeRun{c: &createRun{w: rec, req: &CreateReq{}}, left: left}
		if w.answer(err) {
			t.Errorf("%s: answered as made", code)
		}
		if b := rec.Body.String(); !strings.Contains(b, code) || !strings.Contains(b, left) {
			t.Errorf("%s: %s, want what is left named", code, b)
		}
	}
}

// A Terminal (CLI) create whose launch hits the refused opencode version answers the permanent
// 409 code, as the Managed path does; any other launch failure stays 500 tmux_failed.
func TestCreateTerminalUnsupportedOpencodeVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"unsupported", fmt.Errorf("build launch: %w", &opencode.UnsupportedVersionError{Version: "1.14.0"}), http.StatusConflict, "agent_unsupported_version"},
		{"other", errors.New("probe: tmux died"), http.StatusInternalServerError, "tmux_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCreateProbe(t)
			prevCode := errCodeAgentUnsupportedVer
			errCodeAgentUnsupportedVer = "agent_unsupported_version"
			t.Cleanup(func() { errCodeAgentUnsupportedVer = prevCode })
			launchTmuxFn = func(session.Meta, bool) error { return tc.err }
			rec := p.post(map[string]any{"kind": "claude", "dir": p.repo}, "")
			var body struct {
				Error struct{ Code string } `json:"error"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.status || body.Error.Code != tc.code {
				t.Errorf("status/code = %d/%q, want %d/%q (%s)", rec.Code, body.Error.Code, tc.status, tc.code, rec.Body.String())
			}
		})
	}
}
