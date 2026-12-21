// agent_client.go — the CP→Agent HTTP client helpers (session fetch).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

// refuseRedirect is the CheckRedirect of every client that talks to an Agent or the engine:
// the CP builds those URLs itself, so a 3xx is unexpected, and following it would send the
// request (bearer attached) to a destination chosen by code running in the workspace. The
// 3xx is returned to the caller as an ordinary response.
func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// newAgentClient is the one constructor for a CP→Agent (or engine) HTTP client, so a new
// client refuses redirects by default. timeout 0 means none (the caller's context bounds it).
// tr should be one of agent_dial.go's transports so Service Connect / Cloud Map resolution works.
func newAgentClient(timeout time.Duration, tr http.RoundTripper) *http.Client {
	return &http.Client{Timeout: timeout, Transport: tr, CheckRedirect: refuseRedirect}
}

// agentHTTPClient is the CP→Agent client for control-loop calls (scheduler,
// reaper, session mirror / quota checks). The per-request timeout keeps a
// stalled Agent from blocking the single scheduler/reaper goroutine forever
// (those loops run every fire/sweep for ALL users). It is generous enough for
// the slowest bounded Agent call (an /input confirm wait is ~30s). Streaming
// endpoints (proxy/preview/browser) must NOT use this client.
var agentHTTPClient = newAgentClient(2*time.Minute, newAnswerTransport())

// agentLongCallClient is agentHTTPClient WITHOUT the client timeout, for the few
// deliberately long synchronous Agent calls whose deadline the CALLER's context
// carries (POST /assistant-turns: 8 min so the Agent-side operatorTurnTimeout —
// which may pause 4 min on a bridge approval — always gives up first). The
// 2-minute shared timeout would fake-fail those turns.
var agentLongCallClient = newAgentClient(0, newAnswerTransport())

// healthzClient bounds the /healthz probes (waitAgentHealthy): the poll loops
// re-issue every couple of seconds, so one hung request must not stall its
// caller — a wedged probe inside a scheduler fire would otherwise hold the
// tick's wg.Wait forever (the same failure mode agentHTTPClient closed).
var healthzClient = newAgentClient(5*time.Second, newAnswerTransport())

// agentStatsClient bounds the resource-gauge poll. It must be its own client: the
// stats read sits inside the 4-second /api/events tick, so a wedged Agent would
// otherwise hold a subscriber's tick for the shared client's 2 MINUTES — the SSE
// stream would go silent and the Console would show stale everything. A gauge that
// cannot be read in a few seconds is simply "not measurable this tick".
var agentStatsClient = newAgentClient(5*time.Second, newAnswerTransport())

// agentStatsMaxBytes bounds the stats body the CP will read.
const agentStatsMaxBytes = 64 << 10

// Bounds on the boot-install failures taken from an Agent. The Agent writes a closed set, but
// the status file is the member's own and the CP persists and serves what it is given, so the
// CP accepts only a short CLI-name-shaped key, one of the known reasons, and a handful of entries.
const bootFailedMaxTools = 16

// skipped_no_space is not a failure: the upgrade was skipped for lack of space and the installed
// copy still runs (the Console shows it as such and does not flag the member).
var bootFailedReasons = map[string]bool{"skipped_no_space": true, "no_space": true, "network": true, "checksum": true, "egress": true, "other": true}

func validBootTool(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// sanitizeBootFailed keeps the valid entries of in (an unknown reason reads as "other") and
// never returns nil.
func sanitizeBootFailed(in map[string]string) map[string]string {
	out := map[string]string{}
	for tool, reason := range in {
		if len(out) >= bootFailedMaxTools {
			break
		}
		if !validBootTool(tool) {
			continue
		}
		if !bootFailedReasons[reason] {
			reason = "other"
		}
		out[tool] = reason
	}
	return out
}

// agentStats asks the Agent for the workspace's own resource gauges — the only
// source that works on a runtime the CP cannot see into (every ECS profile: no
// docker binary, no cgroup for that workspace on the CP's host). The Agent reads
// its OWN cgroup namespace, so the numbers mean the same thing as the host-side
// read (docs/log/63 §63.9 / workspace/agent/internal/resources).
//
// The returned map carries only the axes the Agent could actually read — a missing
// key means "not measurable", never zero. Callers merge it into the stats map, so
// keys are deliberately identical to the docker path's.
func (m *manager) agentStats(ctx context.Context, rt runtime.Runtime) (map[string]any, error) {
	if rt.Endpoint() == "" {
		return nil, fmt.Errorf("agent /workspace/stats: no endpoint")
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", rt.Endpoint()+"/workspace/stats", nil)
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := agentStatsClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// An older Agent has no such route (404). Report it as an error so the caller
		// leaves the axes unmeasured rather than merging an error body's fields — a
		// CP newer than the image it launched must degrade, not lie.
		return nil, fmt.Errorf("agent /workspace/stats: %s", resp.Status)
	}
	// A stats body is a few hundred bytes. The cap keeps a misbehaving Agent from making the CP
	// buffer an arbitrary response for a poll it runs on every member.
	var body struct {
		MemUsed      *uint64  `json:"mem_used"`
		MemMax       *uint64  `json:"mem_max"`
		CPUPct       *float64 `json:"cpu_pct"`
		OOMKillTotal *uint64  `json:"oom_kill_total"`
		DiskUsed     *uint64  `json:"disk_used"`
		DiskTotal    *uint64  `json:"disk_total"`
		Load1        *float64 `json:"load1"`
		Ncpu         *int     `json:"ncpu"`
		// Only failures, tool to reason; absent when none or unknown (Agent boot_install_status.go).
		BootInstallFailed map[string]string `json:"boot_install_failed"`
		MemPressure       *memPressure      `json:"mem_pressure"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, agentStatsMaxBytes)).Decode(&body); err != nil {
		return nil, err
	}
	out := map[string]any{}
	// Decoded into pointers on purpose: cpu_pct 0 and oom_kill_total 0 are real
	// readings, so "present but zero" must not be dropped the way a bare zero value
	// would be.
	if body.MemUsed != nil {
		out["mem_used"] = *body.MemUsed
	}
	if body.MemMax != nil {
		out["mem_max"] = *body.MemMax
	}
	if body.CPUPct != nil {
		out["cpu_pct"] = *body.CPUPct
	}
	if body.OOMKillTotal != nil {
		out["oom_kill_total"] = *body.OOMKillTotal
	}
	if body.DiskUsed != nil {
		out["disk_used"] = *body.DiskUsed
	}
	if body.DiskTotal != nil {
		out["disk_total"] = *body.DiskTotal
	}
	// load1 / ncpu describe the machine the workspace runs on. Only a Dedicated box is the
	// member's own; on a shared host they would show other tenants' activity, so they are
	// dropped here, at the one place every caller of the Agent's stats goes through.
	if body.Load1 != nil && *body.Load1 >= 0 && body.Ncpu != nil && *body.Ncpu > 0 && runtimeIsDedicated(rt) {
		out["load1"] = *body.Load1
		out["ncpu"] = *body.Ncpu
	}
	// An Agent from before the sampler sends none; one that cannot measure sends available=false.
	// Either way the Console is told only what the Agent said, never a filled-in zero.
	if body.MemPressure != nil {
		out["mem_pressure"] = body.MemPressure
	}
	// Always present once the Agent has answered, possibly empty: "answered and nothing failed"
	// must be told apart from "not asked", or a stored failure would outlive a clean start.
	out["boot_install_failed"] = sanitizeBootFailed(body.BootInstallFailed)
	return out, nil
}

// memPressure is the Agent's `mem_pressure` axis (ADR 0120 phase 0), passed through to the
// Console. The json tags must stay identical to the Agent's mempressure.Wire; a drifted tag
// arrives as an absent figure, which the Console shows as "-" and not as a wrong number.
// Pointers and omitempty because an unreadable signal is absent, never zero.
type memPressure struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`

	SomeAvg10 *float64 `json:"some_avg10,omitempty"`
	SomeAvg60 *float64 `json:"some_avg60,omitempty"`
	FullAvg10 *float64 `json:"full_avg10,omitempty"`
	FullAvg60 *float64 `json:"full_avg60,omitempty"`

	WorkingSet  *uint64  `json:"working_set,omitempty"`
	RefaultRate *float64 `json:"refault_rate,omitempty"`

	AgentLatencyMs   *float64 `json:"agent_latency_ms,omitempty"`
	AgentProbeFailed bool     `json:"agent_probe_failed,omitempty"`

	MemoryMaxAgreement string `json:"memory_max_agreement,omitempty"`

	SampledAtMs int64 `json:"sampled_at_ms,omitempty"`
}

// machineMeasured is what the workspace itself could establish about the machine it is
// running on (GET /workspace/machine).
//
// ⚠️ The json tags must stay identical to the Agent's resources.Machine. Nothing here
// fails loudly when one drifts: the field simply arrives nil and the Console falls back to
// the declared value, so the screen keeps working and stops telling the truth.
//
// Pointers because a nil field means "the workspace could not measure this", which is a
// different statement from any value it could have sent. This is re-emitted to the Console
// as well as decoded, so it carries omitempty for the same reason the Agent's own wire
// does: an axis that cannot be measured leaves the JSON rather than arriving as a zero the
// screen would have to draw.
type machineMeasured struct {
	Arch         string   `json:"arch,omitempty"`
	VCPU         int      `json:"vcpu,omitempty"`
	CPUQuota     *float64 `json:"cpu_quota,omitempty"`
	MemMax       *uint64  `json:"mem_max,omitempty"`
	MemTotal     *uint64  `json:"mem_total,omitempty"`
	DiskTotal    *uint64  `json:"disk_total,omitempty"`
	InstanceType string   `json:"instance_type,omitempty"`
}

// agentMachine asks the Agent what this workspace is running on. Shares agentStatsClient's
// short timeout: the answer is a handful of file reads, and a workspace that cannot manage
// it in five seconds is better reported as unmeasured than left holding the request.
//
// An Agent older than this route answers 404, which is returned as an error like any other
// failure — the caller then serves the declared half alone rather than an empty machine.
func (m *manager) agentMachine(ctx context.Context, rt runtime.Runtime) (*machineMeasured, error) {
	if rt.Endpoint() == "" {
		return nil, fmt.Errorf("agent /workspace/machine: no endpoint")
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", rt.Endpoint()+"/workspace/machine", nil)
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := agentStatsClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("agent /workspace/machine: %s", resp.Status)
	}
	var body machineMeasured
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return &body, nil
}

// countSessions asks the Agent how many sessions are currently running. The quota
// caps concurrency, so only live (alive) sessions count — stopped/resumable ones,
// which the Agent keeps listed for the stopped-TTL window, do not occupy a slot.
// shell/ssm sessions are excluded: they are lightweight terminals (a local shell or
// a remote SSM tunnel), not agent runs, so they are unmetered by the session quota
// (see isUnmeteredKind).
func (m *manager) countSessions(ctx context.Context, rt runtime.Runtime) (int, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", rt.Endpoint()+"/sessions", nil)
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// An error body (401/5xx JSON) would otherwise decode into zero sessions
		// and read as "0 running" — which waves requests past the session quota.
		return 0, fmt.Errorf("agent /sessions: %s", resp.Status)
	}
	var body struct {
		Sessions []struct {
			Alive bool   `json:"alive"`
			Kind  string `json:"kind"`
		} `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	n := 0
	for _, s := range body.Sessions {
		if s.Alive && !isUnmeteredKind(s.Kind) {
			n++
		}
	}
	return n, nil
}

// isUnmeteredKind reports whether a session kind is excluded from the concurrent-
// session quota. shell and ssm are plain terminals rather than agent runs, so they
// neither consume a slot nor are blocked when the cap is reached.
func isUnmeteredKind(kind string) bool {
	return kind == "shell" || kind == "ssm"
}

// agentSessions fetches the Agent's full session list (for the DB mirror).
func (m *manager) agentSessions(ctx context.Context, rt runtime.Runtime) ([]sessionWire, error) {
	env, err := m.agentSessionsEnv(ctx, rt)
	return env.Sessions, err
}

// agentSessionsEnvelope is the Agent's GET /sessions body. RepoJobs is the count of
// running repository imports (docs/log/78) — a workspace with none of its own sessions can
// still be busy for an hour cloning, and the reaper must not stop it (the import dies
// with the container and leaves a half-written working copy). ImageJobs is the same for the
// image queue (running, or queued and not paused): a cold engine can take ~16 minutes, and the
// queue lives in the Agent process, so a stop loses it.
//
// Limits is the Agent's limit snapshot (ADR 0111 decision 6), present only when asked for
// with ?limits=1 and only from an Agent new enough to build one. It stays raw here on purpose:
// nothing in it may fail this decode or reach an idle, busy or presence decision. The board
// parses it on its own (parseLimitSnapshot), after the sweep has decided everything else.
type agentSessionsEnvelope struct {
	Sessions  []sessionWire   `json:"sessions"`
	RepoJobs  int             `json:"repoJobs"`
	ImageJobs int             `json:"imageJobs"`
	Limits    json.RawMessage `json:"limits,omitempty"`
	// QueueReport is the marker of an Agent that reports what would start a session again
	// (sessionWire.Wakers, ADR 0137 section 6), and the version of that report. The rows of an
	// older Agent carry no wakers either, and an Agent omits them when there are none, so only
	// this number tells "nothing would start it" from "this Agent does not say".
	QueueReport int `json:"queueReport,omitempty"`
	// QueueRefs is the marker of an Agent that composes a queue delivery's items that carry a
	// reference (ADR 0137 section 4), and the version of that item. It is a number apart from
	// QueueReport, which is compared for equality and is not bumped for it. An older Agent sends
	// none, and would write a prompt with an empty item, so a delivery that holds a reference is
	// never sent to one.
	QueueRefs int `json:"queueRefs,omitempty"`
	// QueueTidy is the marker of an Agent that has POST /memos/tidy and takes a curator item on a
	// delivery (ADR 0137 section 8). Read with >=, as QueueRefs is: an older Agent sends none, and
	// would refuse the item.
	QueueTidy int `json:"queueTidy,omitempty"`
	// QueuePRs is the marker of an Agent that has POST /memos/pr-snapshot (ADR 0137, addendum
	// 2026-11-19, part A, step 2). Read with >=. An older Agent sends none and is never asked, so a
	// message that waits for a delivery's PRs keeps waiting: no answer is never "no PR".
	QueuePRs int `json:"queuePRs,omitempty"`
	// QueueDefer is the marker of an Agent that reports each session's last turn start
	// (sessionWire.LastTurnStartAt) and relays defer_queue_item (ADR 0137, addendum 2026-11-19,
	// part B). Read with >=. A hand-back is applied only on a report that carries it: without the
	// turn starts a run that went on to do the work could be handed back.
	QueueDefer int `json:"queueDefer,omitempty"`
	// QueueSpace is the marker of an Agent that takes a queue create naming a space
	// (space: {folder}) and refuses a queue's dir that is not a repository (ADR 0137, addendum
	// 2026-11-26). Read with >=. An older Agent ignores the unknown space field and would start
	// the run in home, so a space bucket's delivery is never sent to one.
	QueueSpace int `json:"queueSpace,omitempty"`
	// ActMark orders this answer against the acts of a person that follow it (the Agent's
	// session act mark): a retire sent with it as ifNoActSince leaves a session a person started or
	// typed into after this read. 0 when the Agent sends none, and no condition is sent then.
	ActMark int64 `json:"actMark,omitempty"`
	// ActIncarnation names the run of the Agent's counter that handed ActMark out. The retire
	// echoes it, and the Agent compares a person's act against the list by it: an act recorded in
	// a later run is after the list whatever the numbers say. "" when the Agent sends none.
	ActIncarnation string `json:"actIncarnation,omitempty"`
}

// queueReportVersion is the one version of the report this Control Plane understands. Any other
// number is treated as no report: the delivery keeps the rule that needs none, and nothing is
// retired for it.
const queueReportVersion = 1

// reportsQueue says the Agent that sent this envelope reports what would start a session.
func (e agentSessionsEnvelope) reportsQueue() bool { return e.QueueReport == queueReportVersion }

// queueRefsVersion is the version of the reference item this Control Plane sends. An Agent that
// reports a later one still understands it.
const queueRefsVersion = 1

// queueForgeRefsVersion checks the working copy's origin against the reference's page.
const queueForgeRefsVersion = 2

// showsReferences says the Agent that sent this envelope can show a queue item that carries a
// reference.
func (e agentSessionsEnvelope) showsReferences() bool { return e.QueueRefs >= queueRefsVersion }

// queueTidyVersion is the version of the tidy endpoint and the curator item this Control Plane
// speaks. An Agent that reports a later one still understands it.
const queueTidyVersion = 1

// showsTidy says the Agent that sent this envelope can tidy and takes a curator item.
func (e agentSessionsEnvelope) showsTidy() bool { return e.QueueTidy >= queueTidyVersion }

// queuePRsVersion is the version of the PR snapshot endpoint this Control Plane speaks.
const queuePRsVersion = 1

// readsPRs says the Agent that sent this envelope answers the PR snapshot of a delivery.
func (e agentSessionsEnvelope) readsPRs() bool { return e.QueuePRs >= queuePRsVersion }

// queueDeferVersion is the version of the turn starts and the defer relay this Control Plane
// reads.
const queueDeferVersion = 1

// readsDefers says the Agent that sent this envelope reports the turn starts a hand-back is
// checked against.
func (e agentSessionsEnvelope) readsDefers() bool { return e.QueueDefer >= queueDeferVersion }

// queueSpaceVersion is the version of the queue create in a space this Control Plane speaks.
const queueSpaceVersion = 1

// runsSpaces says the Agent that sent this envelope starts a queue's run in the space it names.
func (e agentSessionsEnvelope) runsSpaces() bool { return e.QueueSpace >= queueSpaceVersion }

// jobsRunning reports whether session-less work is in flight in the workspace.
func (e agentSessionsEnvelope) jobsRunning() bool { return e.RepoJobs > 0 || e.ImageJobs > 0 }

// holdsWorkspace reports whether anything in this read keeps the workspace from being
// idle-stopped: session-less work, or a session that holdsWorkspace says must not be stopped.
func (e agentSessionsEnvelope) holdsWorkspace(bgMax time.Duration) bool {
	if e.jobsRunning() {
		return true
	}
	for _, s := range e.Sessions {
		if holdsWorkspace(s, bgMax) {
			return true
		}
	}
	return false
}

// agentSessionsEnv is agentSessions plus the workspace-level busy signals that ride
// the same response, so the reaper needs no extra request per sweep.
func (m *manager) agentSessionsEnv(ctx context.Context, rt runtime.Runtime) (agentSessionsEnvelope, error) {
	return m.agentSessionsEnvQuery(ctx, rt, "")
}

// agentSessionsEnvWithLimits also asks for the limit snapshot. Only the reaper's sweep does:
// building it costs the Agent file reads, and no other caller has a use for it. An Agent too
// old to know the parameter ignores it and answers the plain envelope.
func (m *manager) agentSessionsEnvWithLimits(ctx context.Context, rt runtime.Runtime) (agentSessionsEnvelope, error) {
	return m.agentSessionsEnvQuery(ctx, rt, "?limits=1")
}

func (m *manager) agentSessionsEnvQuery(ctx context.Context, rt runtime.Runtime, query string) (agentSessionsEnvelope, error) {
	var body agentSessionsEnvelope
	req, _ := http.NewRequestWithContext(ctx, "GET", rt.Endpoint()+"/sessions"+query, nil)
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		return body, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// An error body would decode as an empty list and read as "no sessions" —
		// the reaper would mark a busy workspace cold and ReplaceSessions would
		// wipe the DB mirror.
		return body, fmt.Errorf("agent /sessions: %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return agentSessionsEnvelope{}, err
	}
	return body, nil
}
