package runtime

import (
	"context"
	"fmt"
	"time"
)

// Runtime is the port that abstracts where a Workspace container runs and how the
// CP reaches its Agent. dockerRuntime is the local/compose adapter (docker CLI);
// the AWS adapter (ECS, P3-7) implements the same port so the handlers, manager
// and reaper stay backend-agnostic. Endpoint() hides the reachability difference
// (host-published 127.0.0.1:port locally vs Service Connect on ECS).
type Runtime interface {
	// Start brings the workspace up and returns once the launch is COMMITTED — which
	// is not the same as "the Agent answers". The local adapters block for a courtesy
	// grace on /healthz so the common start comes back already usable, but ECS commits
	// a desiredCount-1 service and converges asynchronously (every Fargate launch pays
	// a full image pull), so callers must not read a nil error as "Agent reachable":
	// poll State(), use ensureWorkspaceReady, or let the Agent call itself fail and
	// retry. Start runs inside an HTTP request, so no adapter may block it past the
	// ingress idle timeout (docs/log/62 §62.5 — a 90s wait here is exactly what made a
	// cold ECS Start come back as a 504).
	//
	// A readiness overrun is NOT an error. Returning one flips a workspace that is
	//   merely still booting into "start failed" — a red toast in front of the user,
	//   a dropped scheduled fire, and a DB row left at "stopped" while the container
	//   runs (see the head of runtime_health.go).
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	// State reports the live container/service state:
	//   running  — up and the Agent answers
	//   starting — a launch is converging: ECS has desired 1 but no task RUNNING yet
	//              (a multi-minute Fargate cold image pull), or a local container /
	//              process is up but its entrypoint has not reached the Agent yet
	//              (pinned boot-install, opt-in CLI self-update). Callers must NOT
	//              re-Start (the adapter would force a new deployment / kill the boot)
	//              and must NOT idle-stop it; read paths treat it like stopped (Agent
	//              not reachable yet). Always time-boxed — a "starting" that never
	//              converges is a workspace nobody can operate. docker and native end
	//              their own window (AgentBootBudget); ECS cannot tell a slow launch
	//              from one that will never place, so the CP's start deadline
	//              (start_deadline.go) Stops it instead. Stop must therefore work on
	//              a "starting" workspace.
	//   stopped  — exists but not running (docker: exited container; ECS: desired 0)
	//   none     — no container / service
	State(ctx context.Context) string // running | starting | stopped | none
	Endpoint() string                 // http base URL for CP→Agent REST
	Token() string                    // Bearer secret for CP→Agent (may be "")
	Name() string                     // container / display name
}

type stateErrorReader interface {
	StateWithError(context.Context) (string, error)
}

// StateWithError reads the state once. Adapters that can distinguish a failed probe
// return an error alongside the same fallback state that State would report.
func StateWithError(ctx context.Context, rt Runtime) (string, error) {
	if reader, ok := rt.(stateErrorReader); ok {
		return reader.StateWithError(ctx)
	}
	return rt.State(ctx), nil
}

// WorkspaceAlive reports whether a State() value means "there is a live container /
// process behind this workspace right now". Anything that would destroy state under a
// running workspace (wiping the home bind-mount) must test THIS, not `== "running"`:
// a workspace whose Agent has not answered yet is still a container writing to disk.
func WorkspaceAlive(state string) bool { return state == "running" || state == "starting" }

// runtimeDestroyer tears down everything a Workspace owns that OUTLIVES its container:
// the home data, and on the cloud adapters the per-membership resources the CP created
// along the way (ECS service, EFS access points, SSM parameters, EBS volume, snapshot).
//
// It is a separate port from Runtime on purpose — `Destroy` is irreversible and must not
// be reachable from a Runtime value by accident. Every adapter implements it (ADR 0045
// decision 13-3): a delete button that works on one deployment profile and silently does
// nothing on another is worse than no button.
//
// The []string return is NOT an error channel — it lists resources this adapter KNOWS it
// could not remove, so the caller can put them in the audit log instead of letting the
// operator believe the data is gone. Today that is only the Fargate adapter's EFS
// directories: an access point can be deleted from the API, but the directory it pointed
// at cannot (docs/log/64 §64.18.4), and EFS keeps billing for it.
type runtimeDestroyer interface {
	Destroy(context.Context) ([]string, error)
}

// DestroyRuntime runs the adapter's teardown. The "does not support" error is unreachable
// with the four adapters in tree and exists so a future adapter fails loudly rather than
// leaking resources quietly.
func DestroyRuntime(ctx context.Context, rt Runtime) ([]string, error) {
	d, ok := rt.(runtimeDestroyer)
	if !ok {
		return nil, fmt.Errorf("runtime %T does not support destroy", rt)
	}
	return d.Destroy(ctx)
}

// runtimeOperationFencer is implemented by adapters whose lifecycle resource is
// local to the CP host and needs an OS-level fence in addition to the DB lease.
// nativeRuntime uses flock so a paused/expired CP cannot overlap a new holder.
type runtimeOperationFencer interface {
	AcquireOperationFence(context.Context) (func(), error)
}

type StartFencer interface {
	AbortUncommittedStart(context.Context) error
	CommitStart()
}

// LaunchBudgeter is implemented by an adapter whose Start hands part of the launch to
// background work that Stop does not cancel. LaunchBudget is how long after Start that
// work may still act — scale the service back up behind a Stop — so the CP's start
// deadline never fires inside it: a Stop it issued there would be undone while the
// database says "stopped".
type LaunchBudgeter interface {
	LaunchBudget() time.Duration
}

// TaskCounter is implemented by an adapter that can say directly how many workspace tasks
// run while it reports `starting` (ECS: the service's runningCount, which stays up while a
// rollout settles). The CP's start deadline takes that over probing the Agent: an Agent
// that is slow to answer is no proof that nothing runs, and stopping on that guess would
// take a working session down.
type TaskCounter interface {
	RunningTasks(ctx context.Context) (int, error)
}

func acquireRuntimeOperationFence(ctx context.Context, rt Runtime) (func(), error) {
	if f, ok := rt.(runtimeOperationFencer); ok {
		return f.AcquireOperationFence(ctx)
	}
	return func() {}, nil
}

// AcquireOperationFence is the exported half of the CP's workspace fence: the DB lease
// is the CP's to take (it owns the store), the OS-level fence is the adapter's. The CP
// composes the two in runtime_seam.go so the order — DB first, runtime second, both
// released in reverse — stays in one place.
func AcquireOperationFence(ctx context.Context, rt Runtime) (func(), error) {
	return acquireRuntimeOperationFence(ctx, rt)
}

// dockerRuntime is the first Runtime adapter; the ECS adapter (P3-7) must satisfy
// the same contract. This assertion fails the build if either drifts.
var _ Runtime = (*dockerRuntime)(nil)

// Every adapter destroys (ADR 0045 decision 13-3). Asserted here rather than next to each
// adapter so a new one cannot be added without meeting this list.
var (
	_ runtimeDestroyer = (*dockerRuntime)(nil)
	_ runtimeDestroyer = (*nativeRuntime)(nil)
	_ runtimeDestroyer = (*ecsRuntime)(nil)
	_ runtimeDestroyer = (*ecsEC2Runtime)(nil)
	_ runtimeDestroyer = (*kubeRuntime)(nil)
)

// RuntimeFactory is the single construction seam for the Runtime port. Every call
// site (handlers, manager, reaper, admin, mcp) builds its Runtime through the
// factory rather than instantiating a concrete adapter, so swapping the local
// Docker adapter for the ECS adapter (P3-7) is a one-line profile switch in
// main.go — no concrete type ever leaks into the backend-agnostic core.
//
// keys is the credential-store key set injected on Start (SecretKeys). Pass the zero value
// for state/stop/read-only calls that never touch secrets. extraEnv carries
// per-workspace KEY=VAL env appended after the shared template env (e.g. the
// per-tenant AF_AGENT_SELF_UPDATE_ALLOWED gate); nil for state/stop-only calls.
type RuntimeFactory interface {
	New(ws Workspace, keys SecretKeys, extraEnv []string) Runtime
}

// SecretKeys is the credential-store key set a Start injects through each adapter's secret
// channel (never argv or plain task env). Key is AF_SECRET_KEY, the key the store is sealed
// with today. Next, set only while the member's home moves to its own random key
// (ADR 0005 addendum 2026-10-10), is AF_SECRET_KEY_NEXT: an Agent that knows it opens the
// store with either and re-seals it under Next, and an Agent that does not ignores it and
// keeps using Key, so a workspace image older than the CP loses nothing.
type SecretKeys struct {
	Key, Next string
}

// envPairs lists the variables to inject, empty ones left out.
func (k SecretKeys) envPairs() [][2]string {
	var out [][2]string
	if k.Key != "" {
		out = append(out, [2]string{"AF_SECRET_KEY", k.Key})
	}
	if k.Next != "" {
		out = append(out, [2]string{"AF_SECRET_KEY_NEXT", k.Next})
	}
	return out
}

var _ RuntimeFactory = (*dockerFactory)(nil)

// DocsMounter marks the adapters that hand the container its role-scoped docs by
// bind-mounting <dataDir>/docs (docker, native). The start path stages that directory
// only for them; an adapter without a host seam — ECS — leaves it alone, and its
// container pulls the same subset over the CP's /internal/docs (docs_bridge.go).
type DocsMounter interface{ mountsStagedDocs() }

// AgentAddrHealer marks the adapters that record the container's address on file at
// start (docker with the egress fence). The start path calls it when State already says
// running: a CP killed between the container launch and that record leaves a running
// container nobody can reach, and Start is never reached to repair it. Best-effort and
// idempotent; it must not start or stop anything.
type AgentAddrHealer interface{ HealAgentAddr(ctx context.Context) }

// NewFactory selects the Runtime adapter by deployment profile (AF_RUNTIME):
// "" / "local" / "docker" → Docker Engine (compose, the on-prem default); "ecs" /
// "aws" → AWS ECS on Fargate (P3-7); "ecs-ec2" → the same ECS substrate on the EC2
// launch type with a pool of slots and a persistent per-user EBS home (docs/log/64,
// ADR 0045 decision 10); "native" / "wsl" → containerless host processes for
// Docker-less WSL2 / dev hosts (single-user only; docs/log/34); "kubernetes" / "k8s" → a
// StatefulSet per workspace in one namespace of the cluster the CP runs in (ADR 0106).
// Unknown profiles fail
// fast at boot rather than silently defaulting to Docker. The docker factory
// captures the manager's template fields by value, so it MUST be built after
// those fields are finalized (e.g. extraEnv appends in main.go).
//
// ecs and ecs-ec2 are separate profiles ON PURPOSE (ADR 0045 decision 10-1): the EC2 pool
// trades a proven, two-resource Fargate workspace for a six-resource one on a
// substrate with no production mileage, so a deployment must opt in and can fall back
// by editing this one value — not by reverting code.
func NewFactory(profile string, mcfg Config) (RuntimeFactory, error) {
	switch profile {
	case "", "local", "docker":
		if err := validateDockerFence(mcfg); err != nil {
			return nil, err
		}
		return &dockerFactory{
			egressGateway: mcfg.DockerEgressGateway,
			image:         mcfg.Image,
			agentHost:     mcfg.AgentHost,
			memory:        mcfg.Memory,
			sessionCmd:    mcfg.SessionCmd,
			extraEnv:      mcfg.ExtraEnv,
			rootDataDir:   mcfg.rootedDataDir,
			onRelease:     mcfg.OnAddressesReleasing,
		}, nil
	case "ecs", "aws":
		return newECSFactory(mcfg)
	case "ecs-ec2":
		return newECSEC2Factory(mcfg)
	case "native", "wsl":
		return newNativeFactory(mcfg)
	case "kubernetes", "k8s":
		return newKubeFactory(mcfg)
	default:
		return nil, fmt.Errorf("unknown AF_RUNTIME profile %q (want local|ecs|ecs-ec2|native|kubernetes)", profile)
	}
}
