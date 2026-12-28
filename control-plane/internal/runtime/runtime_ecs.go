package runtime

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/efs"
	efstypes "github.com/aws/aws-sdk-go-v2/service/efs/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
)

// ecsAgentPort is the fixed container port the workspace Agent listens on (the
// same 7700 the docker adapter host-publishes). On ECS it is reached over Service
// Connect by DNS name instead of a host-published port.
const ecsAgentPort int32 = 7700

// wsScratchPath is where a workspace finds its TASK-LOCAL working disk — the fast,
// non-persistent place for regenerable build output and caches (ADR 0044 decision 3).
// It is a plain directory on the task's ephemeral storage in the normal case, and the
// mount point of an ECS-managed EBS volume when the requested disk exceeds Fargate's
// 200 GiB ephemeral ceiling; the workspace sees the same path either way.
const (
	wsScratchPath    = "/scratch"
	ecsScratchVolume = "scratch"
	// ecsDefaultWorkDiskGiB is the deployment default for the working disk. It must
	// stay above the entrypoint's arming threshold (AF_WS_SCRATCH_MIN_GB, 30 GiB) or
	// the relocation never happens, and it has to hold the measured caches (~10.5 GiB)
	// plus the image layers and /tmp, which share the same disk. Only the GiB above
	// Fargate's free 20 are billed (~$0.097/GiB-month, and only while the task runs).
	ecsDefaultWorkDiskGiB = 50
)

// --- narrow AWS client ports (only the calls the adapter makes), so the runtime
// is unit-testable against fakes. The real *ecs.Client / *efs.Client / *ssm.Client
// satisfy these. ---

type ecsAPI interface {
	DescribeServices(context.Context, *ecs.DescribeServicesInput, ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	CreateService(context.Context, *ecs.CreateServiceInput, ...func(*ecs.Options)) (*ecs.CreateServiceOutput, error)
	UpdateService(context.Context, *ecs.UpdateServiceInput, ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error)
	RegisterTaskDefinition(context.Context, *ecs.RegisterTaskDefinitionInput, ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error)
	DeleteService(context.Context, *ecs.DeleteServiceInput, ...func(*ecs.Options)) (*ecs.DeleteServiceOutput, error)
	// DescribeTaskDefinition reads back the revision a service currently runs, which is
	// where the backend-drift check finds the image stamp Start left (runtime_ecs_stale.go).
	DescribeTaskDefinition(context.Context, *ecs.DescribeTaskDefinitionInput, ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
}

type efsAPI interface {
	DescribeAccessPoints(context.Context, *efs.DescribeAccessPointsInput, ...func(*efs.Options)) (*efs.DescribeAccessPointsOutput, error)
	CreateAccessPoint(context.Context, *efs.CreateAccessPointInput, ...func(*efs.Options)) (*efs.CreateAccessPointOutput, error)
	DeleteAccessPoint(context.Context, *efs.DeleteAccessPointInput, ...func(*efs.Options)) (*efs.DeleteAccessPointOutput, error)
	TagResource(context.Context, *efs.TagResourceInput, ...func(*efs.Options)) (*efs.TagResourceOutput, error)
}

type ssmAPI interface {
	PutParameter(context.Context, *ssm.PutParameterInput, ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
	DeleteParameter(context.Context, *ssm.DeleteParameterInput, ...func(*ssm.Options)) (*ssm.DeleteParameterOutput, error)
	// GetParameter reads the home task's in-flight marker (runtime_ecs_home_task.go).
	GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// ecsRuntime is the `aws` Runtime adapter (P3-7 stage 2). It maps one per-membership
// Workspace onto an ECS Service (desiredCount 0/1 = scale-to-zero) with two EFS
// access points for the persistent home + claude-config, injects the CP↔Agent
// token and at-rest DEK via SSM SecureString, and reaches the Agent over Service
// Connect (frozen spec docs/log/p3-7-aws-adapter.md §20b.7). The adapter holds
// NO CP-side state: every resource is addressed by a deterministic name/tag and
// created-or-got on Start, so there is no schema change vs the docker adapter.
type ecsRuntime struct {
	// homeDestroyed is set by Destroy once the home task has removed the EFS home
	// (home_gone.go).
	homeDestroyed bool
	// homeUnproven is set when Destroy met an access point it cannot account for.
	homeUnproven bool
	cfg          ecsConfig
	ecs          ecsAPI
	efs          efsAPI
	ssm          ssmAPI
	// ecr resolves the workspace image tag to its content identity, for the
	// backend-drift ("restart required") badge only (runtime_ecs_stale.go). nil = the
	// feature is simply off, never an error.
	ecr          ecrAPI
	name         string // ECS service name / SC dnsName (Workspace.ContainerName)
	membershipID string // EFS access-point tag key (af-membership)
	// tenantSlug is stamped as af-tenant on every billable resource this adapter
	// creates. Read by nothing but the bill (docs/log/67, ADR 0048 decision 3); empty is a
	// valid value and simply means the resource carries no tenant tag.
	tenantSlug string
	token      string     // CP↔Agent bearer (Workspace.AgentToken)
	keys       SecretKeys // credential-store keys (hex); zero in dev
	extraEnv   []string
	// cpu / memory are the Fargate task size for THIS workspace: the cfg defaults, or
	// a size snapped up to hold the per-workspace RAM/CPU caps (fargateSize) when one
	// is set. registerTaskDef stamps them into the task definition revision.
	cpu, memory string
	// diskGiB is the task's ephemeral storage size, or 0 for "leave the field out"
	// (Fargate's free 20 GiB default). Above the ephemeral ceiling the request is an
	// ECS-managed EBS volume instead — see ebsGiB (ADR 0044 decision 2).
	diskGiB int32
	ebsGiB  int32
	// waitReady polls the Agent /healthz through Endpoint(); a field so tests can
	// stub it out (real path hits HTTP, unavailable in unit tests). Start runs it in
	// the background (watchReady), never on the caller's thread.
	waitReady func(ctx context.Context, endpoint string, timeout time.Duration) error
	// tasks starts and reads the one-shot home task (runtime_ecs_home_task.go). nil, like
	// an empty cfg.homeTask, leaves the home out of reach.
	tasks ecsTaskAPI
	// homeTaskPoll overrides ecsHomeTaskPoll; tests set it to a millisecond.
	homeTaskPoll time.Duration
	// homeTaskMissingGrace overrides the constant of that name, for tests.
	homeTaskMissingGrace time.Duration
	// homeBinding ties the next home task to the CP's record of the operation
	// (BindHomeTask). Zero: no record, no clientToken of ours.
	homeBinding HomeTaskBinding
}

var _ Runtime = (*ecsRuntime)(nil)

// ecsConfig holds the deployment-wide AWS placement the ECS adapter needs, read
// once at boot from AF_ECS_* env. IaC (deploy/aws/ecs, CloudFormation) owns the
// static substrate these point at.
type ecsConfig struct {
	region         string
	cluster        string   // ECS cluster ARN/name hosting the workspace services
	subnets        []string // awsvpc private subnets for the tasks
	wsSubnets      []string // AF_ECS_WORKSPACE_SUBNETS: the workspace task ENIs' own subnets; empty = subnets (see workspaceSubnets)
	securityGroup  string   // ws SG: CP -> Agent:7700 + egress to git/Anthropic
	homeOpsSG      string   // AF_ECS_HOME_OPS_SECURITY_GROUP: the home task's own SG; empty = securityGroup (see homeTaskSecurityGroup)
	efsFileSystem  string   // EFS id; two per-membership access points back each home
	namespaceArn   string   // Service Connect (Cloud Map) namespace ARN
	execRole       string   // task execution role (pull image, logs, read SSM secrets)
	taskRole       string   // task role (least-privilege; Agent needs no AWS APIs)
	infraRole      string   // ECS infrastructure role — only needed for managed EBS (disk > 200 GiB)
	logGroup       string   // CloudWatch Logs group for workspace tasks
	workspaceImage string   // ECR image URI:tag for the Workspace Agent
	sessionCmd     string   // AGENT_SESSION_CMD passthrough
	cpu, memory    string   // Fargate task size (e.g. "1024" / "2048")
	diskGiB        int      // AF_ECS_WS_DISK_GB: deployment default working disk (0 = Fargate's free 20 GiB)
	posixUID       int64    // EFS access-point owner uid/gid (container dev user)
	posixGID       int64
	startTimeout   time.Duration // budget for the background readiness watch (see watchReady)
	// homeTask is the task definition FAMILY of the stack's home-ops task (AF_ECS_HOME_TASK),
	// never a revision: a stack update deregisters the old revision. "" on a stack that
	// declares none, where Recreate, Clean home and the EFS half of Destroy stay refused.
	homeTask string
}

// ecsFactory is the `aws` RuntimeFactory. It carries the shared AWS clients and
// config and stamps each Workspace record into an ecsRuntime.
type ecsFactory struct {
	cfg ecsConfig
	// templateEnv is Config.EgressProxyEnv, the only deployment-wide env these runtimes pass on
	// (WS_ENV is not: it may hold a credential and a task definition's environment is readable).
	templateEnv []string
	ecs         ecsAPI
	efs         efsAPI
	ssm         ssmAPI
	ecr         ecrAPI
	// tasks is the same ECS client, through the home task's port.
	tasks ecsTaskAPI
}

func (f *ecsFactory) New(ws Workspace, keys SecretKeys, extraEnv []string) Runtime {
	// Default to the deployment task size; when a per-workspace RAM or CPU cap is set,
	// snap onto the smallest VALID Fargate (cpu, memory) pair that holds both — Fargate
	// only accepts specific combinations, so a memory bump may raise CPU and a CPU bump
	// may raise memory.
	cpu, memory := f.cfg.cpu, f.cfg.memory
	if ws.MemBytes > 0 || ws.CPUUnits > 0 {
		memBytes := ws.MemBytes
		if memBytes == 0 { // CPU set alone: keep the deployment memory as the request
			if m, err := strconv.ParseInt(f.cfg.memory, 10, 64); err == nil {
				memBytes = m * mib
			}
		}
		cpu, memory = fargateSize(memBytes, ws.CPUUnits, f.cfg.cpu)
	}
	// Working disk: ephemeral storage up to Fargate's 200 GiB ceiling, an ECS-managed
	// EBS volume above it. Unset (0) leaves the task definition field out, which is the
	// free 20 GiB default.
	diskGiB, needsEBS := fargateDiskGiB(pickDiskGiB(ws.DiskGB, f.cfg.diskGiB))
	var ebsGiB int32
	if needsEBS {
		ebsGiB = int32(pickDiskGiB(ws.DiskGB, f.cfg.diskGiB))
	}
	return &ecsRuntime{
		cfg:          f.cfg,
		ecs:          f.ecs,
		efs:          f.efs,
		ssm:          f.ssm,
		ecr:          f.ecr,
		tasks:        f.tasks,
		name:         ws.ContainerName,
		membershipID: ws.MembershipID,
		tenantSlug:   ws.TenantSlug,
		token:        ws.AgentToken,
		keys:         keys,
		extraEnv:     ecsTaskEnv(f.templateEnv, extraEnv),
		cpu:          cpu,
		memory:       memory,
		diskGiB:      diskGiB,
		ebsGiB:       ebsGiB,
		waitReady:    httpHealthz,
	}
}

// ecsLinkLocalNoProxy are the hosts an ECS task reaches over link-local addresses: the
// task metadata and credentials endpoint (AWS_CONTAINER_CREDENTIALS_RELATIVE_URI,
// ECS_CONTAINER_METADATA_URI_V4) and the instance metadata service on ecs-ec2. The egress
// proxy refuses link-local destinations (egresssrv.InternalDest), so an SDK that honours
// http_proxy and finds them absent from NO_PROXY loses its task-role credentials.
var ecsLinkLocalNoProxy = []string{"169.254.170.2", "169.254.169.254"}

// ecsTaskEnv is the environment a workspace task is registered with besides the fixed
// entries: the deployment's proxy variables first, then the start's own, a later entry
// winning on a key collision (the order docker gives its -e flags). When the result routes
// through the proxy, the CP's internal host and the link-local endpoints are appended to
// NO_PROXY. Deterministic on purpose: ecs-ec2 fingerprints the task definition input to
// skip a redundant revision (taskDefFingerprint).
func ecsTaskEnv(template, perStart []string) []string {
	if len(template) == 0 {
		return perStart
	}
	var keys []string
	vals := map[string]string{}
	for _, list := range [][]string{template, perStart} {
		for _, kv := range list {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				continue
			}
			if _, seen := vals[k]; !seen {
				keys = append(keys, k)
			}
			vals[k] = v
		}
	}
	if routesThroughProxy(vals) {
		bypassProxyForCP(vals)
		appendNoProxy(vals, ecsLinkLocalNoProxy...)
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if _, seen := vals[k]; seen && !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+vals[k])
	}
	return out
}

// pickDiskGiB resolves the working-disk request: the per-workspace value when set,
// otherwise the deployment default (AF_ECS_WS_DISK_GB), otherwise 0 = Fargate's free
// 20 GiB.
func pickDiskGiB(perWorkspace, deploymentDefault int) int {
	if perWorkspace > 0 {
		return perWorkspace
	}
	return deploymentDefault
}

var _ RuntimeFactory = (*ecsFactory)(nil)

// WorkspaceImage is the image THIS deployment will actually run for a workspace, so the
// startup banner can say it. Without this it printed the docker runtime's WS_IMAGE
// default (agent-fleet/workspace:m3) on an ECS deployment that runs an ECR image —
// measured on a real deployment, where "which image is this running?" is exactly the
// question the banner is read for.
func (f *ecsFactory) WorkspaceImage() string { return f.cfg.workspaceImage }

// AWSConfigFor is where every AWS client this deployment builds gets its credentials.
// In production it is the default chain — which on ECS means the CP task role, i.e. the
// only identity that matters — and it exists as a variable for exactly one reason: so
// the live E2E can run the PRODUCT under a copy of that task role while its own
// verification calls keep the ambient (deployer) credentials.
//
// That distinction is not academic. Until 2026-08-16 the CP task role had no snapshot
// permissions at all, and the live E2E went green through every round of it, because it
// was running as the deployer. "Passed against real AWS" is not "passed with the
// permissions of production". (docs/log/64 §64.22.3 / §64.23.)
var AWSConfigFor = func(ctx context.Context, region string) (aws.Config, error) {
	return awscfg.LoadDefaultConfig(ctx, awscfg.WithRegion(region))
}

// newECSFactory builds the AWS Runtime factory: it loads AWS config (region) and
// constructs the ECS/EFS/SSM clients once, then reads the placement from AF_ECS_*.
// Credentials are resolved lazily by the SDK (task role on ECS), so this does no
// network I/O at boot.
func newECSFactory(mcfg Config) (RuntimeFactory, error) {
	region := os.Getenv("AF_ECS_REGION")
	ac, err := AWSConfigFor(context.Background(), region)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	cfg := ecsConfig{
		region:         region,
		cluster:        os.Getenv("AF_ECS_CLUSTER"),
		subnets:        splitCSV(os.Getenv("AF_ECS_SUBNETS")),
		wsSubnets:      splitCSV(os.Getenv("AF_ECS_WORKSPACE_SUBNETS")),
		securityGroup:  os.Getenv("AF_ECS_SECURITY_GROUP"),
		homeOpsSG:      os.Getenv("AF_ECS_HOME_OPS_SECURITY_GROUP"),
		efsFileSystem:  os.Getenv("AF_ECS_EFS_ID"),
		namespaceArn:   os.Getenv("AF_ECS_NAMESPACE_ARN"),
		execRole:       os.Getenv("AF_ECS_EXEC_ROLE"),
		taskRole:       os.Getenv("AF_ECS_TASK_ROLE"),
		infraRole:      os.Getenv("AF_ECS_INFRA_ROLE"),
		logGroup:       os.Getenv("AF_ECS_LOG_GROUP"),
		workspaceImage: envOr("AF_ECS_WORKSPACE_IMAGE", mcfg.Image),
		sessionCmd:     mcfg.SessionCmd,
		cpu:            envOr("AF_ECS_TASK_CPU", "1024"),
		memory:         envOr("AF_ECS_TASK_MEMORY", "2048"),
		// Deployment default working disk in GiB. 0 keeps Fargate's free 20 GiB; a
		// value of 21–200 becomes the task's ephemeral storage.
		//
		// The default is ecsDefaultWorkDiskGiB, NOT 0: the relocation of regenerable
		// caches (ADR 0044 decision 3) only arms itself when the working disk is big enough
		// to hold them (entrypoint checks AF_WS_SCRATCH_MIN_GB, 30 GiB), and 20 GiB is
		// not — the free tier also carries the image layers and /tmp. Shipping 0 meant
		// the feature was inert in every deployment. Set AF_ECS_WS_DISK_GB=0 to go back
		// to the free tier (and with it, home entirely on EFS).
		diskGiB:  EnvInt("AF_ECS_WS_DISK_GB", ecsDefaultWorkDiskGiB),
		posixUID: int64(EnvInt("AF_ECS_POSIX_UID", 1000)),
		posixGID: int64(EnvInt("AF_ECS_POSIX_GID", 1000)),
		// How long the BACKGROUND readiness watch keeps polling /healthz after Start
		// returns (observability only — nothing waits on it, see watchReady). Sized
		// over the whole convergence, not under the ALB idle timeout: a Fargate cold
		// pull plus a fresh home's boot-install runs past 100s (docs/log/62 §62.3), and a
		// budget shorter than that would just log a false "not ready" every Start.
		// Same reasoning as runtime_native's 300s health wait.
		startTimeout: time.Duration(EnvInt("AF_ECS_START_TIMEOUT_SEC", 300)) * time.Second,
		homeTask:     os.Getenv("AF_ECS_HOME_TASK"),
	}
	log.Printf("runtime=ecs region=%s cluster=%s namespace=%s efs=%s", cfg.region, cfg.cluster, cfg.namespaceArn, cfg.efsFileSystem)
	// A workspace created after the CP task cannot be reached by its Service Connect
	// alias: the aliases are written into /etc/hosts when the task starts and never
	// again. Cloud Map picks those up instead (agent_dial.go). A failure here is not
	// fatal — it only falls back to the alias-only behaviour.
	initAgentResolver(context.Background(), ac, cfg.namespaceArn)
	ecsClient := ecs.NewFromConfig(ac)
	return &ecsFactory{
		cfg:         cfg,
		templateEnv: slices.Clone(mcfg.EgressProxyEnv),
		ecs:         ecsClient,
		efs:         efs.NewFromConfig(ac),
		ssm:         ssm.NewFromConfig(ac),
		ecr:         ecr.NewFromConfig(ac),
		// The home task's port (runtime_ecs_home_task.go).
		tasks: ecsClient,
	}, nil
}

func (e *ecsRuntime) Token() string { return e.token }
func (e *ecsRuntime) Name() string  { return e.name }

// BrowserUnavailable: Fargate offers no SYS_ADMIN and no user namespaces, so Chromium
// has no sandbox to start in (browser_support.go). Only this adapter says so: ecs-ec2
// holds an *ecsRuntime in a named field, not embedded, so the method does not reach it.
func (e *ecsRuntime) BrowserUnavailable() string { return "ecs" }

// Endpoint returns the Agent's internal Service Connect URL. The client alias the
// workspace service advertises is its ContainerName, so the CP reaches it at
// http://<name>:7700 from inside the same namespace/VPC.
func (e *ecsRuntime) Endpoint() string {
	return fmt.Sprintf("http://%s:%d", e.name, ecsAgentPort)
}

// State maps the ECS service to running | starting | stopped | none. A missing/
// INACTIVE service is "none"; desiredCount 0 is "stopped"; desired 1 with no task
// RUNNING yet is "starting" — the workspace image cold-pulls for minutes on
// Fargate, and reporting that window as "stopped" (the pre-revision §20b.7.8
// mapping) made a legitimately starting workspace look dead in the Console.
//
// "running" additionally requires serviceRolledOut: every Start re-registers a
// task definition and forces a new deployment (§ registerTaskDef), so a task can
// go RUNNING while an old task of the outgoing deployment is still draining.
// Service Connect load-balances across both until the old one fully stops, so a
// caller that treats "running" as "one Agent process, reachable" would otherwise
// land on whichever task happens to answer — fatal for anything that stashes
// per-request state in the Agent's memory (OAuth flow_id, PTY login flows: docs
// investigation 2026-08-19, the dev deployment — a task swap 8s into a Claude Code OAuth
// flow silently dropped it).
func (e *ecsRuntime) State(ctx context.Context) string {
	state, _ := e.StateWithError(ctx)
	return state
}

// StateWithError reports a failed read of the service beside State's "none" fallback, so a
// caller does not take it for a workspace that is not there.
func (e *ecsRuntime) StateWithError(ctx context.Context) (string, error) {
	s, ok, err := e.describeService(ctx)
	if err != nil {
		return "none", err
	}
	switch {
	case ok && s.DesiredCount >= 1 && s.RunningCount >= 1 && serviceRolledOut(s):
		return "running", nil
	case ok && s.DesiredCount >= 1:
		return "starting", nil
	case e.clearingHome():
		// A member's Recreate or Clean home is stopping, wiping and starting this workspace
		// in the background (runtime_ecs_home_task.go). It will be up again without anyone
		// pressing Start, and Start must not be offered on it in between.
		return "starting", nil
	case !ok:
		return "none", nil
	default:
		return "stopped", nil
	}
}

// serviceRolledOut reports whether s has converged to a single task version: no
// outgoing deployment still has tasks draining behind the new one. ECS keeps a
// retired deployment in Service.Deployments until its last task stops, which can
// be a minute or more after the new deployment's task went RUNNING.
func serviceRolledOut(s ecstypes.Service) bool {
	if len(s.Deployments) > 1 {
		return false
	}
	for _, d := range s.Deployments {
		if d.RolloutState != ecstypes.DeploymentRolloutStateCompleted {
			return false
		}
	}
	return true
}

func (e *ecsRuntime) describeService(ctx context.Context) (ecstypes.Service, bool, error) {
	out, err := e.ecs.DescribeServices(ctx, &ecs.DescribeServicesInput{
		Cluster:  aws.String(e.cfg.cluster),
		Services: []string{e.name},
	})
	if err != nil {
		return ecstypes.Service{}, false, err
	}
	for _, s := range out.Services {
		if aws.ToString(s.Status) == "INACTIVE" {
			return ecstypes.Service{}, false, nil // deleted; treat as none
		}
		return s, true, nil
	}
	return ecstypes.Service{}, false, nil
}

// Stop scales the service to zero (home persists on EFS; resume on next Start). A
// missing service is already-stopped. Graceful: ECS task stop SIGTERMs the
// container and SIGKILLs after the task def's stopTimeout (set from
// AF_STOP_GRACE_SEC at registration, i.e. a grace change applies from the next
// Start) — the Agent's shutdown handler does the in-container Ctrl-C sweep.
// RunningTasks satisfies TaskCounter. A missing service runs nothing.
func (e *ecsRuntime) RunningTasks(ctx context.Context) (int, error) {
	s, ok, err := e.describeService(ctx)
	if err != nil || !ok {
		return 0, err
	}
	return int(s.RunningCount), nil
}

var _ TaskCounter = (*ecsRuntime)(nil)

func (e *ecsRuntime) Stop(ctx context.Context) error {
	_, ok, err := e.describeService(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	// The home task's wait must see these STOPPED, whatever a later listing shows
	// (waitServiceTasksGone). Only where the stack declares that task.
	if e.homePortsReady() {
		if err := e.captureWorkspaceTasks(ctx); err != nil {
			return err
		}
	}
	_, err = e.ecs.UpdateService(ctx, &ecs.UpdateServiceInput{
		Cluster:      aws.String(e.cfg.cluster),
		Service:      aws.String(e.name),
		DesiredCount: aws.Int32(0),
	})
	return err
}

// Destroy tears down everything this adapter created for the membership: the ECS
// service, the two EFS access points and the two SSM SecureString parameters.
// ecsEC2Runtime.Destroy calls it for the same resources (it shares this adapter as a
// library) after it has released the slot and deleted the EBS home.
//
// The EFS directories the access points pointed at (/home/<membership>,
// /claude-config/<membership>, and ecs-ec2's /home-keep/<membership>) survive the access
// points, and EFS keeps billing for them. Where the stack declares the home task, Destroy
// runs it to remove them, after the workspace's own task is gone, and a failure is an
// error: the row stays, and the retry runs the task again. On a stack without it they come
// back as leftovers rather than an error so the caller can record them; an error there
// would only make the operator retry a teardown that already did everything it can
// (docs/log/64 §64.18.4).
//
// Every step is idempotent (already-gone is success): a partial Destroy must be safe to
// re-run, which is the normal case after a CP restart mid-teardown.
func (e *ecsRuntime) Destroy(ctx context.Context) ([]string, error) {
	if err := e.Stop(ctx); err != nil {
		return nil, err
	}
	// Force: the service is at desired 0 but its last task may still be draining, and
	// DeleteService refuses a service with running tasks without it.
	if _, ok, err := e.describeService(ctx); err != nil {
		return nil, err
	} else if ok {
		if e.homePortsReady() {
			if err := e.waitServiceTasksGone(ctx); err != nil {
				return nil, err
			}
		}
		if _, err := e.ecs.DeleteService(ctx, &ecs.DeleteServiceInput{
			Cluster: aws.String(e.cfg.cluster),
			Service: aws.String(e.name),
			Force:   aws.Bool(true),
		}); err != nil && !isAWSNotFound(err) {
			return nil, fmt.Errorf("delete service %s: %w", e.name, err)
		}
	}
	leftovers, err := e.destroySharedResources(ctx)
	if err != nil {
		return nil, err
	}
	if e.homePortsReady() {
		if err := e.runHomeTask(ctx, homeWipeDestroy); err != nil {
			return nil, fmt.Errorf("remove the EFS home: %w", err)
		}
		left := e.notRemovedByHomeTask(leftovers)
		e.homeDestroyed = len(left) == 0 && !e.homeUnproven
		return left, nil
	}
	return leftovers, nil
}

// notRemovedByHomeTask drops from leftovers the directories the destroy task has just
// removed (homeTaskDirs). An access point rooted anywhere else stays reported: nothing
// removed it, and a leftover silently dropped is one nobody looks for again.
// isHomeTaskPath reports whether path is one of the member's directories the destroy task removes.
func (e *ecsRuntime) isHomeTaskPath(path string) bool {
	for _, dir := range homeTaskDirs {
		if path == "/"+dir+"/"+e.membershipID {
			return true
		}
	}
	return false
}

func (e *ecsRuntime) notRemovedByHomeTask(leftovers []string) []string {
	var out []string
	for _, l := range leftovers {
		removed := false
		for _, dir := range homeTaskDirs {
			if l == "efs:"+e.cfg.efsFileSystem+"/"+dir+"/"+e.membershipID {
				removed = true
			}
		}
		if !removed {
			out = append(out, l)
		}
	}
	return out
}

// DestroyRunsHomeTask satisfies homeTaskDestroyer.
func (e *ecsRuntime) DestroyRunsHomeTask() bool { return e.homePortsReady() }

// accessPoints lists every access point on the deployment's file system, following
// NextToken. One call returns at most 100 (the API's default page), and one file system
// carries two access points per member, so a lookup that read only the first page would,
// past 50 members, miss a member's access point: ensureAccessPoint would create a second
// one on every Start, Destroy would leave some behind, and the home-erase mark would be
// written nowhere.
func (e *ecsRuntime) accessPoints(ctx context.Context) ([]efstypes.AccessPointDescription, error) {
	var all []efstypes.AccessPointDescription
	var token *string
	for {
		out, err := e.efs.DescribeAccessPoints(ctx, &efs.DescribeAccessPointsInput{
			FileSystemId: aws.String(e.cfg.efsFileSystem),
			NextToken:    token,
		})
		if err != nil {
			return nil, err
		}
		all = append(all, out.AccessPoints...)
		if aws.ToString(out.NextToken) == "" {
			return all, nil
		}
		token = out.NextToken
	}
}

// destroySharedResources removes the per-membership EFS access points and SSM secrets —
// the part of the teardown that is identical on both launch types. Split out so the EC2
// adapter can run it in its own order (slot and volume first, then this).
func (e *ecsRuntime) destroySharedResources(ctx context.Context) ([]string, error) {
	e.homeUnproven = false
	aps, err := e.accessPoints(ctx)
	if err != nil {
		return nil, err
	}
	var leftovers []string
	for _, ap := range aps {
		if tagValue(ap.Tags, "af-membership") != e.membershipID {
			continue
		}
		rd := ap.RootDirectory
		if rd != nil && aws.ToString(rd.Path) != "" {
			path := aws.ToString(rd.Path)
			leftovers = append(leftovers, "efs:"+e.cfg.efsFileSystem+path)
			if !e.isHomeTaskPath(path) {
				// The home task never removes what this access point roots, and deleting the
				// access point would forget it: a retry would find nothing odd and prove the
				// home gone. It stays, reported on every Destroy, until an operator has dealt
				// with the directory.
				continue
			}
		} else {
			// Rooted at the file system's root: unknowable, kept for the same reason.
			leftovers = append(leftovers, "efs-access-point:"+e.cfg.efsFileSystem+"/"+aws.ToString(ap.AccessPointId))
			e.homeUnproven = true
			continue
		}
		if _, err := e.efs.DeleteAccessPoint(ctx, &efs.DeleteAccessPointInput{
			AccessPointId: ap.AccessPointId,
		}); err != nil && !isAWSNotFound(err) {
			return nil, fmt.Errorf("delete access point %s: %w", aws.ToString(ap.AccessPointId), err)
		}
	}
	suffixes := []string{"agent-token", "secret-key", "secret-key-next"}
	for _, n := range secretEnvNames {
		suffixes = append(suffixes, secretEnvParamSuffix(n))
	}
	for _, suffix := range suffixes {
		name := fmt.Sprintf("/af-ws/%s/%s", e.name, suffix)
		if _, err := e.ssm.DeleteParameter(ctx, &ssm.DeleteParameterInput{
			Name: aws.String(name),
		}); err != nil && !isAWSNotFound(err) {
			return nil, fmt.Errorf("delete parameter %s: %w", name, err)
		}
	}
	return leftovers, nil
}

// isAWSNotFound reports whether err is one of the "it is already gone" shapes the
// teardown treats as success. Matching on the message rather than errors.As over a dozen
// per-service NotFound types: the four services here spell it four different ways, and a
// teardown that fails because something was already deleted is the bug we are avoiding.
func isAWSNotFound(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	for _, needle := range []string{
		"NotFound", // AccessPointNotFound, ParameterNotFound, InvalidVolume.NotFound, …
		"ServiceNotActive",
		"ServiceNotFoundException",
		"does not exist",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// Start brings the workspace up: ensure the two EFS access points, push the token
// + DEK to SSM SecureString, register a fresh task definition (current image/env),
// then create-or-update the service to desiredCount 1 and RETURN — the launch
// converges asynchronously and State() reports "starting" until it does.
func (e *ecsRuntime) Start(ctx context.Context) error {
	switch e.State(ctx) {
	case "running":
		return nil
	case "starting":
		// Already converging (desired 1, task pulling/booting). Re-issuing Start
		// would register a fresh task def and ForceNewDeployment — restarting the
		// multi-minute cold pull from zero. Let the in-flight launch finish.
		return nil
	}
	// A home task still removing files (a Recreate, a Clean home) must not have the
	// workspace boot onto the half-removed home. Asked of ECS, not of this process: the
	// task outlives a CP restart, and another replica never knew of it.
	if e.homePortsReady() {
		if busy, err := e.homeTaskInFlight(ctx); err != nil {
			return err
		} else if busy {
			return ErrHomeTaskInFlight
		}
	}
	homeAP, err := e.ensureAccessPoint(ctx, "home", "/home/"+e.membershipID)
	if err != nil {
		return fmt.Errorf("efs home access point: %w", err)
	}
	claudeAP, err := e.ensureAccessPoint(ctx, "claude", "/claude-config/"+e.membershipID)
	if err != nil {
		return fmt.Errorf("efs claude access point: %w", err)
	}
	secrets, err := e.putSecrets(ctx)
	if err != nil {
		return fmt.Errorf("ssm secrets: %w", err)
	}
	taskDefArn, err := e.registerTaskDef(ctx, homeAP, claudeAP, secrets)
	if err != nil {
		return fmt.Errorf("register task def: %w", err)
	}
	if err := e.upsertService(ctx, taskDefArn); err != nil {
		return fmt.Errorf("service: %w", err)
	}
	e.watchReady(ctx)
	return nil
}

// watchReady polls the Agent /healthz for the record only: it runs on its own
// goroutine so Start returns as soon as the service sits at desiredCount 1.
//
// Start used to block here (docs/log/62 §62.5). Two things made that wait pure cost:
//
//   - It cannot succeed. Reaching this point means a task is launching FROM ZERO —
//     "running" and "starting" both return early above — and Fargate keeps no image
//     cache between tasks, so every launch pays a full ~1GB pull (docs/log/62 §62.1).
//     The "warm image" the old comment waited for does not exist on this runtime;
//     the wait timed out every time and Start returned nil anyway.
//   - It broke the caller. Start runs inside the HTTP request (workspace_handlers
//     ensureWorkspaceStartedRTLocked), and the ALB in front of the CP has the
//     default 60s idle timeout (deploy/aws/ecs/cfn/30-ingress.yaml), so a 90s wait
//     killed the *response* with a 504 while the workspace converged fine behind it.
//
// So convergence is the poller's job: startResolved answers with the live State()
// ("starting"), the Console keeps polling GET /api/workspace, and the scheduler's
// wake has its own tolerant awaitAgentReady after the start. A readiness failure
// must still NEVER fail Start — that would flip a legitimately starting workspace
// to "failed" (P3-7 stage 5, finding A) — which is now structural: nothing reads it.
//
// What is left is the log line, and it is the cheapest instrument we have for the
// unmeasured ~100s (docs/log/62 §62.7 P0): it records how long the Agent actually took
// to answer after Start, per workspace, without an AWS-side trace.
func (e *ecsRuntime) watchReady(ctx context.Context) {
	if e.waitReady == nil {
		return
	}
	// Detach from the caller's context. The whole point is to outlive the HTTP
	// response (and the lifecycle lease released right after Start returns), whose
	// cancelation would otherwise abort the poll immediately. WithoutCancel keeps
	// any request-scoped values while dropping the deadline/cancelation.
	watchCtx := context.WithoutCancel(ctx)
	name, endpoint, budget := e.name, e.Endpoint(), e.cfg.startTimeout
	started := time.Now()
	go func() {
		if err := e.waitReady(watchCtx, endpoint, budget); err != nil {
			log.Printf("ecs start: service %s at desired 1 but Agent not ready within %s (%v); it may still converge",
				name, budget, err)
			return
		}
		log.Printf("ecs start: service %s Agent healthy %.0fs after Start", name, time.Since(started).Seconds())
	}()
}

// ensureAccessPoint returns the id of the per-membership EFS access point for the
// given role (home|claude), creating it (tagged af-membership/af-role) if absent.
// Deterministic tag lookup = no CP-side state.
func (e *ecsRuntime) ensureAccessPoint(ctx context.Context, role, path string) (string, error) {
	aps, err := e.accessPoints(ctx)
	if err != nil {
		return "", err
	}
	for _, ap := range aps {
		if tagValue(ap.Tags, "af-membership") == e.membershipID && tagValue(ap.Tags, "af-role") == role {
			return aws.ToString(ap.AccessPointId), nil
		}
	}
	created, err := e.efs.CreateAccessPoint(ctx, &efs.CreateAccessPointInput{
		FileSystemId: aws.String(e.cfg.efsFileSystem),
		RootDirectory: &efstypes.RootDirectory{
			Path: aws.String(path),
			CreationInfo: &efstypes.CreationInfo{
				OwnerUid:    aws.Int64(e.cfg.posixUID),
				OwnerGid:    aws.Int64(e.cfg.posixGID),
				Permissions: aws.String("0755"),
			},
		},
		PosixUser: &efstypes.PosixUser{Uid: aws.Int64(e.cfg.posixUID), Gid: aws.Int64(e.cfg.posixGID)},
		Tags: appendEFSTenantTag(e.tenantSlug, []efstypes.Tag{
			{Key: aws.String("af-membership"), Value: aws.String(e.membershipID)},
			{Key: aws.String("af-role"), Value: aws.String(role)},
			{Key: aws.String("Name"), Value: aws.String(e.name + "-" + role)},
		}),
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(created.AccessPointId), nil
}

// putSecrets writes the token + DEK to SSM SecureString (frozen spec §20b.7.5) and
// returns the container `secrets` list referencing them by valueFrom. Empty values
// (dev) are skipped, matching the docker adapter's "-e only if set".
func (e *ecsRuntime) putSecrets(ctx context.Context) ([]ecstypes.Secret, error) {
	var out []ecstypes.Secret
	put := func(envName, suffix, val string) error {
		if val == "" {
			return nil
		}
		name := fmt.Sprintf("/af-ws/%s/%s", e.name, suffix)
		if _, err := e.ssm.PutParameter(ctx, &ssm.PutParameterInput{
			Name:      aws.String(name),
			Value:     aws.String(val),
			Type:      ssmtypes.ParameterTypeSecureString,
			Overwrite: aws.Bool(true),
		}); err != nil {
			return err
		}
		out = append(out, ecstypes.Secret{Name: aws.String(envName), ValueFrom: aws.String(name)})
		return nil
	}
	if err := put("AGENT_TOKEN", "agent-token", e.token); err != nil {
		return nil, err
	}
	if err := put("AF_SECRET_KEY", "secret-key", e.keys.Key); err != nil {
		return nil, err
	}
	if err := put("AF_SECRET_KEY_NEXT", "secret-key-next", e.keys.Next); err != nil {
		return nil, err
	}
	// The CP's credential variables (secret_env.go) ride the same channel. A variable this
	// start does not carry (the public base URL was unset, say) has its parameter dropped,
	// so a value from an earlier start is not left behind unreferenced until Destroy.
	_, creds := splitSecretEnv(e.extraEnv)
	carried := map[string]bool{}
	for _, c := range creds {
		carried[c.Name] = true
		if err := put(c.Name, secretEnvParamSuffix(c.Name), c.Value); err != nil {
			return nil, err
		}
	}
	for _, n := range secretEnvNames {
		if !carried[n] {
			name := fmt.Sprintf("/af-ws/%s/%s", e.name, secretEnvParamSuffix(n))
			if _, err := e.ssm.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(name)}); err != nil && !isAWSNotFound(err) {
				log.Printf("ecs %s: delete the unused parameter %s: %v", e.name, name, err)
			}
		}
	}
	if e.keys.Next == "" && e.keys.Key != "" {
		// A home confirmed on its own key starts without NEXT. The parameter its migrating
		// starts wrote would otherwise stay in SSM, unreferenced, until Destroy. It holds the
		// same key secret-key now does, so a failed delete is logged and the start goes on.
		name := fmt.Sprintf("/af-ws/%s/secret-key-next", e.name)
		if _, err := e.ssm.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(name)}); err != nil && !isAWSNotFound(err) {
			log.Printf("ecs %s: delete the unused parameter %s: %v", e.name, name, err)
		}
	}
	return out, nil
}

// registerTaskDef registers a fresh revision with the current image, env, EFS
// mounts and secrets, and returns its ARN. Registering every Start (rather than
// reusing) keeps the running task on the current image — the ECS analogue of the
// docker adapter's "rm -f + run". Old revisions are inert and free.
func (e *ecsRuntime) registerTaskDef(ctx context.Context, homeAP, claudeAP string, secrets []ecstypes.Secret) (string, error) {
	env := []ecstypes.KeyValuePair{
		{Name: aws.String("CLAUDE_CONFIG_DIR"), Value: aws.String("/var/lib/af/claude")},
		// The task-local working disk. Injected ONLY here: the docker adapter bind-mounts
		// a host directory for home, so on-prem has nothing to gain from moving caches
		// off it. The entrypoint uses this to relocate the small-file caches (ADR 0044
		// decision 3); everything it points at is wiped when the task stops.
		{Name: aws.String("AF_WS_SCRATCH"), Value: aws.String(wsScratchPath)},
		// Graceful-shutdown budget for the Agent's SIGTERM handler — the container
		// stopTimeout minus a safety margin (see StopTimeout below).
		{Name: aws.String("AGENT_STOP_GRACE_SEC"), Value: aws.String(strconv.Itoa(agentStopGraceSec()))},
		// Fargate cannot add SYS_ADMIN, so Chromium has no sandbox (browser_support.go).
		{Name: aws.String(BrowserUnavailableEnv), Value: aws.String(e.BrowserUnavailable())},
	}
	if e.cfg.sessionCmd != "" {
		env = append(env, ecstypes.KeyValuePair{Name: aws.String("AGENT_SESSION_CMD"), Value: aws.String(e.cfg.sessionCmd)})
	}
	// MemoryLimitEnv is deliberately not set here: the container definition carries no memory of
	// its own (only the task does), so the container's cgroup reads memory.max "max" and the
	// Agent would report a false disagreement on every Fargate workspace. Unknown until a real
	// task shows where the limit lands.
	plainEnv, _ := splitSecretEnv(e.extraEnv) // credentials go through `secrets`, never here
	for _, kv := range plainEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env = append(env, ecstypes.KeyValuePair{Name: aws.String(k), Value: aws.String(v)})
		}
	}
	container := ecstypes.ContainerDefinition{
		Name:      aws.String("agent"),
		Image:     aws.String(e.cfg.workspaceImage),
		Essential: aws.Bool(true),
		// What this Start actually launched, recorded so a later poll can tell that the
		// tag has moved since (runtime_ecs_stale.go). The task definition is the only
		// per-start place the stateless adapter has.
		DockerLabels: e.stampImage(ctx),
		PortMappings: []ecstypes.PortMapping{
			{ContainerPort: aws.Int32(ecsAgentPort), Name: aws.String("agent")},
		},
		Environment: env,
		Secrets:     secrets,
		MountPoints: []ecstypes.MountPoint{
			{SourceVolume: aws.String("home"), ContainerPath: aws.String("/home/dev")},
			{SourceVolume: aws.String("claude"), ContainerPath: aws.String("/var/lib/af/claude")},
		},
		// Two-stage graceful stop (§20b.7.8, the revised stop): on Stop (desired 0) ECS
		// delivers SIGTERM, the Agent Ctrl-C's its panes and exits within its
		// budget, and past stopTimeout ECS SIGKILLs — the built-in second stage.
		// The ECS analogue of the docker adapter's `docker stop -t`.
		StopTimeout: aws.Int32(int32(stopGraceSec())),
		// docker --init parity: docker-init (tini) as PID 1 reaps zombies and
		// forwards SIGTERM to the Agent. Without it the Agent is PID 1, where the
		// kernel suppresses default-action signals — the pre-handler reason every
		// ECS stop silently sat out the full stopTimeout and then got SIGKILLed.
		LinuxParameters: &ecstypes.LinuxParameters{InitProcessEnabled: aws.Bool(true)},
	}
	if e.cfg.logGroup != "" {
		container.LogConfiguration = &ecstypes.LogConfiguration{
			LogDriver: ecstypes.LogDriverAwslogs,
			Options: map[string]string{
				"awslogs-group":         e.cfg.logGroup,
				"awslogs-region":        e.cfg.region,
				"awslogs-stream-prefix": "agent",
			},
		}
	}
	volumes := []ecstypes.Volume{
		efsVolume("home", e.cfg.efsFileSystem, homeAP),
		efsVolume("claude", e.cfg.efsFileSystem, claudeAP),
	}
	if e.ebsGiB > 0 {
		// Above Fargate's 200 GiB ephemeral ceiling the working disk becomes an
		// ECS-managed EBS volume. The task definition only DECLARES it; the size and
		// type come from the service's volumeConfigurations at launch, which is what
		// configuredAtLaunch means. It is created per task and deleted when the task
		// stops, exactly like ephemeral storage — see ADR 0044 decision 4 for why this is
		// not a persistence mechanism.
		volumes = append(volumes, ecstypes.Volume{
			Name: aws.String(ecsScratchVolume), ConfiguredAtLaunch: aws.Bool(true),
		})
		container.MountPoints = append(container.MountPoints, ecstypes.MountPoint{
			SourceVolume: aws.String(ecsScratchVolume), ContainerPath: aws.String(wsScratchPath),
		})
	}
	in := &ecs.RegisterTaskDefinitionInput{
		Family:                  aws.String(e.name),
		RequiresCompatibilities: []ecstypes.Compatibility{ecstypes.CompatibilityFargate},
		NetworkMode:             ecstypes.NetworkModeAwsvpc,
		Cpu:                     aws.String(e.cpu),
		Memory:                  aws.String(e.memory),
		ExecutionRoleArn:        strOrNil(e.cfg.execRole),
		TaskRoleArn:             strOrNil(e.cfg.taskRole),
		ContainerDefinitions:    []ecstypes.ContainerDefinition{container},
		Volumes:                 volumes,
	}
	if e.diskGiB > 0 {
		// Task-local working disk. Absent = Fargate's default 20 GiB, which is also the
		// only free amount, so an unset size must stay absent rather than be written
		// as 20 (docs/log/63 §63.2: the API rejects anything below 21).
		in.EphemeralStorage = &ecstypes.EphemeralStorage{SizeInGiB: e.diskGiB}
	}
	out, err := e.ecs.RegisterTaskDefinition(ctx, in)
	if err != nil {
		return "", err
	}
	return aws.ToString(out.TaskDefinition.TaskDefinitionArn), nil
}

// volumeConfigurations supplies the launch-time settings for the configured-at-launch
// scratch volume, and is nil in the normal (ephemeral-storage) case. ECS creates one
// EBS volume per task from these and deletes it when the task stops; the infrastructure
// role is what lets it call the EC2 volume APIs on the deployment's behalf.
func (e *ecsRuntime) volumeConfigurations() []ecstypes.ServiceVolumeConfiguration {
	if e.ebsGiB <= 0 || e.cfg.infraRole == "" {
		return nil
	}
	return []ecstypes.ServiceVolumeConfiguration{{
		Name: aws.String(ecsScratchVolume),
		ManagedEBSVolume: &ecstypes.ServiceManagedEBSVolumeConfiguration{
			RoleArn:        aws.String(e.cfg.infraRole),
			SizeInGiB:      aws.Int32(e.ebsGiB),
			VolumeType:     aws.String("gp3"),
			Encrypted:      aws.Bool(true),
			FilesystemType: ecstypes.TaskFilesystemTypeExt4,
			TagSpecifications: []ecstypes.EBSTagSpecification{{
				ResourceType: ecstypes.EBSResourceTypeVolume,
				Tags: appendECSTenantTag(e.tenantSlug, []ecstypes.Tag{
					{Key: aws.String("af-membership"), Value: aws.String(e.membershipID)},
					{Key: aws.String("af-role"), Value: aws.String("scratch")},
				}),
			}},
		},
	}}
}

// appendEFSTenantTag / appendECSTenantTag add `af-tenant` when the workspace knows its
// tenant slug. Split by SDK tag type rather than generics because each AWS service
// ships its own Tag struct; an empty slug appends nothing so a Workspace built without
// a store read (tests, the in-memory backfill path) simply carries no tenant tag
// instead of an empty one — an empty cost allocation tag value is a real value in the
// bill and would show up as its own group (docs/log/67 §67.10).
func appendEFSTenantTag(slug string, tags []efstypes.Tag) []efstypes.Tag {
	if slug == "" {
		return tags
	}
	return append(tags, efstypes.Tag{Key: aws.String(EC2TagTenant), Value: aws.String(slug)})
}

func appendECSTenantTag(slug string, tags []ecstypes.Tag) []ecstypes.Tag {
	if slug == "" {
		return tags
	}
	return append(tags, ecstypes.Tag{Key: aws.String(EC2TagTenant), Value: aws.String(slug)})
}

func efsVolume(name, fsID, apID string) ecstypes.Volume {
	return ecstypes.Volume{
		Name: aws.String(name),
		EfsVolumeConfiguration: &ecstypes.EFSVolumeConfiguration{
			FileSystemId:      aws.String(fsID),
			TransitEncryption: ecstypes.EFSTransitEncryptionEnabled,
			AuthorizationConfig: &ecstypes.EFSAuthorizationConfig{
				AccessPointId: aws.String(apID),
				// IAM auth off: the workspace task role has no EFS grant, so the mount is
				// anonymous and the file-system policy (10-data) admits it only because it
				// names an access point and uses TLS. Task roles are shared across
				// memberships, so on Fargate this does not stop a task naming another
				// member's access point: that would need a task role per membership, which
				// was not adopted (SECURITY.md). ecs-ec2 does not use this: the slot mounts
				// the access points and the task cannot reach NFS (ec2EFSMountBase).
				Iam: ecstypes.EFSAuthorizationConfigIAMDisabled,
			},
		},
	}
}

// homeTaskSecurityGroup is the home task's security group: its own when the deployment
// has one, so the file system can admit it without admitting workspace tasks.
func (c ecsConfig) homeTaskSecurityGroup() string {
	if c.homeOpsSG != "" {
		return c.homeOpsSG
	}
	return c.securityGroup
}

// workspaceSubnets is where a workspace task's ENI goes: AF_ECS_WORKSPACE_SUBNETS, or
// AF_ECS_SUBNETS when that is unset. Only the workspace itself moves; the home-op task,
// the slot instances and the engines stay in AF_ECS_SUBNETS, behind the S3 endpoint.
func (c ecsConfig) workspaceSubnets() []string {
	if len(c.wsSubnets) > 0 {
		return c.wsSubnets
	}
	return c.subnets
}

// netConfig is the Fargate workspace service's awsvpc configuration. Fargate pulls the
// image through the task ENI too, so in the workspace subnets the pull crosses the NAT;
// left on the private route table, the workspace's own S3 would meet the endpoint's
// policy, which refuses rather than falls back to the NAT.
func (e *ecsRuntime) netConfig() *ecstypes.NetworkConfiguration {
	return &ecstypes.NetworkConfiguration{
		AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
			Subnets:        e.cfg.workspaceSubnets(),
			SecurityGroups: []string{e.cfg.securityGroup},
			AssignPublicIp: ecstypes.AssignPublicIpDisabled,
		},
	}
}

// upsertService creates the service on first use or updates it to desiredCount 1
// with the new task definition. The service advertises itself over Service Connect
// under its ContainerName so the CP can reach the Agent at Endpoint().
func (e *ecsRuntime) upsertService(ctx context.Context, taskDefArn string) error {
	s, ok, err := e.describeService(ctx)
	if err != nil {
		return err
	}
	if ok && aws.ToString(s.Status) == "ACTIVE" {
		_, err = e.ecs.UpdateService(ctx, &ecs.UpdateServiceInput{
			Cluster:              aws.String(e.cfg.cluster),
			Service:              aws.String(e.name),
			DesiredCount:         aws.Int32(1),
			TaskDefinition:       aws.String(taskDefArn),
			ForceNewDeployment:   true,
			VolumeConfigurations: e.volumeConfigurations(),
			// Sent on every update, not only at creation, so an existing service follows a
			// change of the workspace subnets on its next Start.
			NetworkConfiguration: e.netConfig(),
		})
		return err
	}
	_, err = e.ecs.CreateService(ctx, &ecs.CreateServiceInput{
		Cluster:              aws.String(e.cfg.cluster),
		ServiceName:          aws.String(e.name),
		TaskDefinition:       aws.String(taskDefArn),
		DesiredCount:         aws.Int32(1),
		LaunchType:           ecstypes.LaunchTypeFargate,
		VolumeConfigurations: e.volumeConfigurations(),
		// Billing only (docs/log/67 §67.8). On Fargate the TASK is the billed thing, and a
		// task inherits tags only when the service is told to propagate them — without
		// this, af-membership exists nowhere on the Fargate path and the compute cannot
		// be attributed to anyone. EnableECSManagedTags is what makes propagation legal.
		//
		// Applies to services created from here on. An ALREADY-EXISTING service is not
		// retagged (CreateService is skipped above), so a deployment that predates this
		// keeps untagged tasks until the service is recreated — deliberately not "fixed"
		// with a TagResource call on every start, which would be a write per Start for a
		// number only the invoice reads.
		//
		// NOT verified against real Fargate: the live deployment runs ecs-ec2
		// (ADR 0048 decision 9).
		EnableECSManagedTags: true,
		PropagateTags:        ecstypes.PropagateTagsService,
		Tags: appendECSTenantTag(e.tenantSlug, []ecstypes.Tag{
			{Key: aws.String("af-membership"), Value: aws.String(e.membershipID)},
			{Key: aws.String("af-role"), Value: aws.String("workspace")},
		}),
		NetworkConfiguration: e.netConfig(),
		ServiceConnectConfiguration: &ecstypes.ServiceConnectConfiguration{
			Enabled:   true,
			Namespace: strOrNil(e.cfg.namespaceArn),
			Services: []ecstypes.ServiceConnectService{{
				PortName:      aws.String("agent"),
				DiscoveryName: aws.String(e.name),
				ClientAliases: []ecstypes.ServiceConnectClientAlias{
					{DnsName: aws.String(e.name), Port: aws.Int32(ecsAgentPort)},
				},
			}},
		},
	})
	return err
}

// httpHealthz polls the Agent /healthz through the Service Connect endpoint until
// it returns 200 or the timeout elapses (same contract as the docker adapter).
func httpHealthz(ctx context.Context, endpoint string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		// A canceled ctx must not keep polling until the full timeout elapses.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("agent health wait canceled: %w", err)
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", endpoint+"/healthz", nil)
		// healthzClient caps a single probe at 5s: the poll is re-issued anyway, and one
		// hung probe must not drag its caller (the scheduler fire's wg.Wait, say) down
		// with it.
		if resp, err := healthzClient.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("agent did not become healthy within %s", timeout)
}

func tagValue(tags []efstypes.Tag, key string) string {
	for _, t := range tags {
		if aws.ToString(t.Key) == key {
			return aws.ToString(t.Value)
		}
	}
	return ""
}

func strOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return aws.String(s)
}

func EnvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
