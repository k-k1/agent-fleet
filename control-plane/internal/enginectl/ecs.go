// ecs.go — the ECS side of an on-demand engine (ADR 0070 for VOICEVOX, ADR 0071 for
// the inference engines, which is what made this general).
//
// An engine is an ECS service whose desired count moves between 0 and 1, so a stopped
// engine costs nothing. Addressing is a fixed Cloud Map DNS name, which leaves every caller
// (the synthesis handler, the /engine/* gateway) pointing at one URL. The service, task
// definition and Cloud Map entry are owned by IaC (deploy/aws); CP only calls
// DescribeServices and UpdateService, plus — for an engine that runs on a box of its own
// (ADR 0077) — the container-instance calls. A small adapter independent of the workspace ECS
// adapter (runtime_ecs.go).
package enginectl

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

// ECSAPI is the narrow ECS port, so tests can pass a fake. The real *ecs.Client
// satisfies it. The three container-instance calls are only ever made for an engine that runs on
// a box of its own, i.e. one whose table row declares a launch template; a Fargate engine leaves
// them unused.
type ECSAPI interface {
	DescribeServices(context.Context, *ecs.DescribeServicesInput, ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	UpdateService(context.Context, *ecs.UpdateServiceInput, ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error)
	ListContainerInstances(context.Context, *ecs.ListContainerInstancesInput, ...func(*ecs.Options)) (*ecs.ListContainerInstancesOutput, error)
	DescribeContainerInstances(context.Context, *ecs.DescribeContainerInstancesInput, ...func(*ecs.Options)) (*ecs.DescribeContainerInstancesOutput, error)
	// DeregisterContainerInstance is the first half of a departure (ADR 0077 decision 5). The
	// CP is the one that terminates the box now, so it is also the one that has to take it out
	// of the cluster: a terminated instance stays registered as ACTIVE with agentConnected
	// false, and a ghost that looks ACTIVE still satisfies placement constraints (ADR 0045
	// decision 3-2, measured again on this deployment).
	DeregisterContainerInstance(context.Context, *ecs.DeregisterContainerInstanceInput, ...func(*ecs.Options)) (*ecs.DeregisterContainerInstanceOutput, error)
}

type ECS struct {
	API     ECSAPI
	Key     string // "tts" / "llm" — what this engine is called in logs
	Cluster string
	Service string
	mu      sync.Mutex
	cached  ServiceView
	cachAt  time.Time
	cachEr  error
	// RoleAttr is the `af-role` value this engine's boxes carry — "engine-image" — and it is
	// what tells one of them from a workspace slot, from the other role's GPU and from a
	// Managed Instances box left over from ADR 0071. Empty = this engine runs on Fargate (or on
	// a table row written before ADR 0077), and then no container instance is ever this
	// engine's and no call is made to find out.
	//
	// 🔴 Under the mutex, and read through role(): a launch template can be replaced by a
	// CloudFormation update and the table the CP re-reads carries the new one, but the ROLE
	// never changes under a running process — it is derived from the row's key. It is here
	// rather than computed at each call site so that "whose box is this" has exactly one
	// answer.
	RoleAttr string
	// boxLive answers `draining` — "is there still an instance behind this stopped service".
	// It is a function rather than a field because the fact is EC2's now (ADR 0077 decision 5:
	// draining runs from the CP's terminate until EC2 reports `terminated`), and this type has
	// no EC2 client. nil = nothing to ask, which reads as "not draining" — the safe direction,
	// since the other one would leave the controller refusing to start for ever.
	boxLive   func(context.Context) bool
	cachBoxes []Box
	cachBoxAt time.Time
	Now       func() time.Time // test seam
}

// SetBoxLive installs boxLive once the fleet that can answer it is known.
func (t *ECS) SetBoxLive(live func(context.Context) bool) {
	t.mu.Lock()
	t.boxLive = live
	t.mu.Unlock()
}

// role is the `af-role` attribute value this engine's boxes carry, "" for Fargate.
func (t *ECS) role() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.RoleAttr
}

// Box is the EC2 instance this engine is running on, as ECS sees it.
//
// It exists because the service's own timestamps answer a different question. `lastStart` is
// when the primary deployment last changed state — a fact about the service — and after a
// task is replaced underneath, or a stack update, it moves without a new box being bought.
// What an operator looking at a $1.26/hour GPU wants is when THE BOX started, and the only
// place that is written down is the container instance's registeredAt.
//
// The EC2 side of the same box (which offer bought it, whether it was Spot) is `enginefleet.Box`:
// a box the CP bought with EC2 Fleet IS enumerable by `describe-instances`, which a Managed
// Instances box was not (ADR 0071 P1 measurement 2, the limit ADR 0077 removes).
type Box struct {
	InstanceID string    // i-08a9… — the id `describe-instances --instance-ids` will accept
	ARN        string    // the container instance ARN
	Status     string    // ACTIVE while it can take tasks, DRAINING once it is going away
	Since      time.Time // registeredAt: when the box joined the cluster
	// connected is the agent's own connection. A box is not "registered" until ECS will place
	// on it, and that is ACTIVE **and** agentConnected — the slot pool's waitSlotRegistered
	// waits for exactly this pair, and the desired count must not go to 1 a moment early.
	connected bool
	// Tasks is running + pending tasks on the box. Departure (decision 5) waits for it to
	// reach 0 before the box is taken out of the cluster.
	Tasks int
	// InstanceType is the box's EC2 type, read from the container instance's own
	// `ecs.instance-type` attribute (ADR 0074). It is what a start's swap wait compares against
	// the offer it is about to buy. Empty when ECS did not report the attribute, and empty must
	// never be read as "it matches" — see Controller.StartGate.
	InstanceType string
}

// Registered reports whether ECS will place this engine's task on the box.
func (b Box) Registered() bool { return b.Status == "ACTIVE" && b.connected }

// BoxTypeAttr is the container-instance attribute holding the EC2 instance type. ECS
// registers it on every instance.
const BoxTypeAttr = "ecs.instance-type"

// BoxRoleAttr is the container-instance attribute that says which role's box this is
// (ADR 0077 decision 3). The launch template's user data writes it into `/etc/ecs/ecs.config`
// as `ECS_INSTANCE_ATTRIBUTES={"af-role":"engine-<role>"}`, where a slot's user data writes
// `ECS_CLUSTER`.
//
// 🔴 The same word as the EC2 tag (`runtime.EC2TagRole`), on purpose. The service's placement
// constraint names this attribute, the slot pool's `isPoolContainerInstance` reads it to know
// the box is not a slot, and the CP's own sweep reads the tag — one vocabulary, three readers.
const BoxRoleAttr = "af-role"

// boxTTL is the cache in front of the two container-instance calls. Longer than
// viewTTL because it answers a slower question: a box takes minutes to appear and 427-477
// seconds to go away (measured), so nothing here changes inside three seconds, and the admin
// panel polls every five while an engine is moving.
const boxTTL = 20 * time.Second

// ServiceView is one DescribeServices answer, reduced to what the readiness gate and
// the on-demand controller look at.
type ServiceView struct {
	State     string    // running | starting | draining | stopped | none
	Desired   int32     // the service's desired count
	Running   int32     // tasks actually running
	rollout   string    // the primary deployment's rolloutState (COMPLETED / IN_PROGRESS / FAILED)
	LastStart time.Time // when the primary deployment last changed state — see Describe
	// Events holds the newest service events, which is the only place ECS writes down why
	// a start failed ("no container instances met the placement constraints", a pull
	// failure). Reading them needs no permission the CP role does not already have.
	//
	// ⚠️ They are EVIDENCE FOR A PERSON now, not an input to a decision. ADR 0075 had to read
	// the capacity verdict out of them because ECS was the buyer; under ADR 0077 the verdict is
	// `CreateFleet`'s own response, and one misread event can no longer throw away an offer list
	// that had a working row left in it (ADR 0075 re-run 4).
	Events []ServiceEvent
}

// ServiceEvent is one line ECS wrote about this service, with the moment it wrote it.
type ServiceEvent struct {
	At      time.Time
	Message string
}

// EventMessages is the events as text, for the places that only display or log them.
func (v ServiceView) EventMessages() []string {
	out := make([]string, 0, len(v.Events))
	for _, e := range v.Events {
		out = append(out, e.Message)
	}
	return out
}

// viewTTL is the short cache in front of DescribeServices (ADR 0070 decision 10).
// /api/tts/status called it once per request, which is harmless while only the admin panel
// polls and is not once every client polls to render "starting". Same shape and roughly
// the same length as the readiness cache next to it (vvReadyTTL).
const viewTTL = 3 * time.Second

// View is the cached DescribeServices. An error is cached for the same TTL: a service that
// answers with an error answers with it for every caller in that window, and hammering the
// API is how one misconfiguration becomes a throttle.
//
// 🔴 Except an error that is the CALLER's own ending — its context cancelled or past its
// deadline. That says nothing about the service, and caching it hands one caller's hang-up to
// every other caller for the TTL. Measured on af-sandbox (ADR 0098 P3): a sampler's
// `curl -m 5 …/system_stats` gave up mid-DescribeServices, and the Agent's next /history poll
// on a box that was busy but running was answered `could not read the engine service: …
// context canceled` — a 503 engine_unavailable that ended a generation the engine then finished.
func (t *ECS) View(ctx context.Context) (ServiceView, error) {
	now := t.clock()
	t.mu.Lock()
	if !t.cachAt.IsZero() && now.Sub(t.cachAt) < viewTTL {
		v, err := t.cached, t.cachEr
		t.mu.Unlock()
		return v, err
	}
	t.mu.Unlock()

	v, err := t.Describe(ctx)
	if err != nil && ctx.Err() != nil {
		return v, err
	}
	t.mu.Lock()
	t.cached, t.cachEr, t.cachAt = v, err, now
	t.mu.Unlock()
	return v, err
}

// Invalidate drops the cached view, so the answer right after a start or stop reflects the
// desired count that was just written rather than the one from up to a TTL ago.
func (t *ECS) Invalidate() {
	t.mu.Lock()
	t.cachAt = time.Time{}
	t.mu.Unlock()
}

// InvalidateBox drops the container-instance cache. Its 20-second TTL answers a question that
// normally moves in minutes; after a start or a stop the box is exactly what has changed, and
// an admin panel reading a stale one reports the previous box's instance type as the current
// one (ADR 0074).
func (t *ECS) InvalidateBox() {
	t.mu.Lock()
	t.cachBoxAt = time.Time{}
	t.mu.Unlock()
}

func (t *ECS) clock() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// Describe is the uncached call.
func (t *ECS) Describe(ctx context.Context) (ServiceView, error) {
	out, err := t.API.DescribeServices(ctx, &ecs.DescribeServicesInput{
		Cluster:  aws.String(t.Cluster),
		Services: []string{t.Service},
	})
	if err != nil {
		return ServiceView{}, err
	}
	for _, s := range out.Services {
		v := ServiceView{Desired: s.DesiredCount, Running: s.RunningCount}
		if aws.ToString(s.Status) == "INACTIVE" {
			v.State = "none"
			v.Desired = 0
			return v, nil
		}
		switch {
		case s.DesiredCount >= 1 && s.RunningCount >= 1:
			v.State = "running"
		case s.DesiredCount >= 1:
			v.State = "starting"
		default:
			v.State = "stopped"
			// `draining` is stopped-but-still-billing. ECS reports the service as stopped the
			// moment the task goes, while the instance behind it lives on — under ADR 0071 that
			// was Managed Instances draining it out of our hands, and under ADR 0077 decision 5
			// it is the window between the CP issuing the terminate and EC2 reporting
			// `terminated`. Two things need it: an idle window shortened below the drain buys
			// nothing (the money is already spent), and a start landing on a box that is still
			// there is warm — the image layers and the model file are on its disk (ADR 0071
			// decision 7).
			if t.draining(ctx) {
				v.State = "draining"
			}
		}
		// When the current transition began, read back from ECS rather than remembered: a CP
		// replaced mid-start has to judge the start deadline from the same clock as its
		// predecessor (ADR 0070 decision 6).
		//
		// It is the primary deployment's `updatedAt`, NOT its `createdAt`. Measured on a real
		// service: `createdAt` is when the *deployment* was created — the stack's, hours or
		// days ago — and it does not move when the desired count goes 0 → 1. Judging the
		// start deadline by it means every start on a service older than the deadline is
		// declared failed the instant it begins, and the engine can never come up at all.
		// `updatedAt` moves with the scale-up (and with a task ECS replaces underneath).
		for _, d := range s.Deployments {
			if aws.ToString(d.Status) != "PRIMARY" {
				continue
			}
			v.rollout = string(d.RolloutState)
			switch {
			case d.UpdatedAt != nil:
				v.LastStart = *d.UpdatedAt
			case d.CreatedAt != nil:
				v.LastStart = *d.CreatedAt
			}
		}
		for i, e := range s.Events {
			if i >= eventsKept {
				break
			}
			if m := strings.TrimSpace(aws.ToString(e.Message)); m != "" {
				ev := ServiceEvent{Message: m}
				if e.CreatedAt != nil {
					ev.At = *e.CreatedAt
				}
				v.Events = append(v.Events, ev)
			}
		}
		return v, nil
	}
	return ServiceView{State: "none"}, fmt.Errorf("ecs service %s not found in cluster %s", t.Service, t.Cluster)
}

// eventsKept bounds how much of the event list is carried around; ECS returns
// the newest first and only the last few say anything about the start that just failed.
const eventsKept = 3

// draining reports whether a box of this engine's is still in existence behind a stopped
// service. Only asked when the service is at desired 0 and only for an engine that has boxes at
// all, so a Fargate engine and a running engine both cost nothing here.
//
// 🔴 It asks EC2, not ECS (ADR 0077 decision 5). Departure now DEREGISTERS the container instance
// before terminating the instance, so between those two steps ECS knows nothing about a box that
// is still billing — and `draining` is precisely that window.
//
// A failure answers false. The alternative — treating an unreadable answer as "draining" — would
// keep an engine in a state the controller reads as "do not start yet", i.e. one AccessDenied
// would silently turn the whole feature off.
func (t *ECS) draining(ctx context.Context) bool {
	t.mu.Lock()
	live := t.boxLive
	t.mu.Unlock()
	return live != nil && live(ctx)
}

// Box is the cached container-instance lookup: what the CLUSTER knows about this engine's box,
// which is the registeredAt, the status and the instance type. The admin panel and the start
// gate are its callers.
func (t *ECS) Box(ctx context.Context) (Box, bool) {
	return firstBox(t.Boxes(ctx))
}

// BoxFor is the same lookup narrowed to one EC2 instance id: "has the box we just bought joined
// the cluster yet" (ADR 0077 decision 2). It is the one question the desired count waits on.
func (t *ECS) BoxFor(ctx context.Context, instanceID string) (Box, bool) {
	if strings.TrimSpace(instanceID) == "" {
		return Box{}, false
	}
	for _, b := range t.Boxes(ctx) {
		if b.InstanceID == instanceID {
			return b, true
		}
	}
	return Box{}, false
}

// firstBox picks one box out of this engine's: the first ACTIVE one, and only then a
// draining one. Preferring ACTIVE is what keeps the panel describing the box that is coming up
// rather than the one going away.
func firstBox(list []Box) (Box, bool) {
	var fallback Box
	found := false
	for _, b := range list {
		if b.Status == "ACTIVE" {
			return b, true
		}
		if !found {
			fallback, found = b, true
		}
	}
	return fallback, found
}

// DeregisterBox takes one box out of the cluster, by ARN, forced (ADR 0077 decision 5).
//
// 🔴 It deliberately does NOT go through the slot pool's deregisterSlot: that applies the pool
// test, which an engine box fails by construction (decision 3), so it would refuse exactly the
// box this is for. Force, because the point of the call is that nothing may be placed here again
// — by the time it is made the box is about to stop existing.
func (t *ECS) DeregisterBox(ctx context.Context, arn string) error {
	if strings.TrimSpace(arn) == "" {
		return nil
	}
	_, err := t.API.DeregisterContainerInstance(ctx, &ecs.DeregisterContainerInstanceInput{
		Cluster: aws.String(t.Cluster), ContainerInstance: aws.String(arn), Force: aws.Bool(true),
	})
	t.InvalidateBox()
	return err
}

// Boxes is the cached container-instance lookup: every instance in the cluster carrying this
// role's `af-role` attribute.
func (t *ECS) Boxes(ctx context.Context) []Box {
	if t.role() == "" {
		return nil // Fargate: nothing to look up, and no call to pay for
	}
	now := t.clock()
	t.mu.Lock()
	if !t.cachBoxAt.IsZero() && now.Sub(t.cachBoxAt) < boxTTL {
		b := t.cachBoxes
		t.mu.Unlock()
		return b
	}
	t.mu.Unlock()

	b := t.describeBoxes(ctx)
	t.mu.Lock()
	t.cachBoxes, t.cachBoxAt = b, now
	t.mu.Unlock()
	return b
}

// describeBoxes is the uncached walk of the cluster's container instances.
func (t *ECS) describeBoxes(ctx context.Context) []Box {
	want := t.role()
	var arns []string
	var next *string
	for {
		out, err := t.API.ListContainerInstances(ctx, &ecs.ListContainerInstancesInput{
			Cluster: aws.String(t.Cluster), NextToken: next,
		})
		if err != nil {
			log.Printf("%s: listing container instances failed: %v", t.LogKey(), err)
			return nil
		}
		arns = append(arns, out.ContainerInstanceArns...)
		if next = out.NextToken; next == nil {
			break
		}
	}
	var out []Box
	for len(arns) > 0 {
		n := min(len(arns), 100)
		page, err := t.API.DescribeContainerInstances(ctx, &ecs.DescribeContainerInstancesInput{
			Cluster: aws.String(t.Cluster), ContainerInstances: arns[:n],
		})
		if err != nil {
			log.Printf("%s: describing container instances failed: %v", t.LogKey(), err)
			// What was found so far is dropped with the error, exactly as the single-box walk
			// dropped it: a partial answer would read as "no box on the other provider", which is
			// the claim this must never make cheaply.
			return nil
		}
		for _, ci := range page.ContainerInstances {
			// 🔴 The `af-role` ATTRIBUTE is what tells this engine's box apart from a workspace
			// slot on the same cluster, from the other role's GPU, and from a Managed Instances
			// box left over from ADR 0071 (which carries a capacity provider name and no
			// attribute at all). Matching on anything looser would report the pool's m8g as the
			// card that is costing $1.26 an hour — the shape of the lie ADR 0074 decision 4 is
			// about.
			if instanceAttr(ci, BoxRoleAttr) != want {
				continue
			}
			b := Box{
				InstanceID: aws.ToString(ci.Ec2InstanceId),
				ARN:        aws.ToString(ci.ContainerInstanceArn),
				Status:     aws.ToString(ci.Status),
				connected:  ci.AgentConnected,
				Tasks:      int(ci.RunningTasksCount + ci.PendingTasksCount),
			}
			if ci.RegisteredAt != nil {
				b.Since = *ci.RegisteredAt
			}
			b.InstanceType = instanceAttr(ci, BoxTypeAttr)
			out = append(out, b)
		}
		arns = arns[n:]
	}
	return out
}

// instanceAttr reads one container-instance attribute, "" when it is not there. An absent
// attribute is a real answer — a slot has no `af-role` — and it must never be read as a match.
func instanceAttr(ci ecstypes.ContainerInstance, name string) string {
	for _, at := range ci.Attributes {
		if aws.ToString(at.Name) == name {
			return strings.TrimSpace(aws.ToString(at.Value))
		}
	}
	return ""
}

func (t *ECS) LogKey() string {
	if t == nil || t.Key == "" {
		return "engine"
	}
	return "engine " + t.Key
}

// SetEnabled flips the desired count between 0 and 1. The cold start (70-77 s measured on
// a real deployment, image pull included) is absorbed by the readiness gate
// (ttssrv.Server.VoicevoxReady, /api/tts/status), and auto routing sends Japanese synthesis to
// Polly JP meanwhile.
func (t *ECS) SetEnabled(ctx context.Context, on bool) error {
	desired := int32(0)
	if on {
		desired = 1
	}
	_, err := t.API.UpdateService(ctx, &ecs.UpdateServiceInput{
		Cluster:      aws.String(t.Cluster),
		Service:      aws.String(t.Service),
		DesiredCount: aws.Int32(desired),
	})
	t.Invalidate()
	// The box too: a stop is the beginning of one going away and a start may buy a different
	// one, so the cached container instance is the reading most likely to be wrong from here.
	t.InvalidateBox()
	return err
}

// 🔴 There is NO strategy write here any more, and that is ADR 0077 decision 2. The service
// declares `LaunchType: EC2` and nothing else, the CP buys the box itself (internal/enginefleet), and
// the desired count above is the whole of what it says to ECS. Everything ADR 0075 had to build
// around `UpdateService` carrying a `capacityProviderStrategy` — the forced deployment, the
// running==0 guard on it, the wait for the deployment it replaced, the two-call split — went
// with it. What protected a generation in flight is now structural: there is nothing to write
// that could replace a running task.
