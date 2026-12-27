// Package engineingest takes a model into the bucket from the Console (ADR 0072 decision 6,
// phase P4).
//
// Until now a model got into a deployment by an operator assembling an `aws ecs run-task` by
// hand: a URL, a sha256 copied out of the Hugging Face API, a bucket key, a subnet list. Every
// one of those is a place to make a silent mistake, and the sha256 — the only thing that says
// the bytes are the bytes — is the easiest to leave out.
//
// So the Control Plane resolves the source and starts the task. Three things decide the shape:
//
//   - **the CP never holds the Hugging Face token.** Measured (2026-09-09): a GATED repository
//     answers `api/models/<repo>?blobs=true` ANONYMOUSLY with its licence, its gating flag and
//     every file's sha256 and size; only the file download is 401. So the CP can resolve
//     everything and the token stays where ADR 0072 decision 6 put it — in the ingest task.
//   - **the CP never writes S3.** The task uploads and deletes; the CP has read-only HeadObject
//     access to the two model prefixes so it can distinguish a saved object from a stale job.
//   - **a job outlives the request.** It is a row (internal/store/store_engine_ingest.go),
//     reconciled against ECS, because a download runs for minutes and a CP can be replaced
//     inside one.
package engineingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- running the task ---------------------------------------------------------

// ECSAPI is the narrow ECS port for this file, so a test drives the whole job
// lifecycle without AWS.
type ECSAPI interface {
	RunTask(context.Context, *ecs.RunTaskInput, ...func(*ecs.Options)) (*ecs.RunTaskOutput, error)
	DescribeTasks(context.Context, *ecs.DescribeTasksInput, ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
}

// LogsAPI reads the task's own words. Optional: a deployment whose stack predates
// the log grant gets exit codes and no sentence, which is worse but not broken.
type LogsAPI interface {
	GetLogEvents(ctx context.Context, group, stream string) ([]string, error)
}

// Config is what an Ingester works with. Storage, Logs, HF, Civitai and OnDone may be absent.
type Config struct {
	Def     engine.IngestDef
	Cluster string
	ECS     ECSAPI
	Logs    LogsAPI
	Store   store.EngineIngestStore
	Models  store.EngineModelStore
	Storage *modelstore.Bucket
	// HF is the operator's Hugging Face token. It hangs here rather than on an engine
	// because the ingest task is deployment-wide, and because this is the only place that
	// needs the value rather than the fact that there is one.
	HF *enginetoken.HF
	// Civitai is the same registration for Civitai, carried through its own secret
	// (internal/enginetoken/civitai.go) rather than sharing the Hugging Face one: the two are
	// unrelated accounts, and the fetch container picks between them by the download's host.
	Civitai *enginetoken.Civitai
	// OnDone is called after a job created its catalogue row, so the registry can invalidate
	// its cache and the panel shows the new row without waiting for the TTL.
	OnDone func(role string)
	// DestinationUnused answers nil when nothing recorded holds this key. Without it every start
	// is refused: an unchecked upload can overwrite a file somebody else's row declares.
	DestinationUnused func(ctx context.Context, storage *modelstore.Bucket, role, s3key string) *APIError
}

// Ingester starts ingest tasks and reconciles them against ECS.
type Ingester struct {
	// defMu guards everything the TABLE decides, because the table reloader replaces it while
	// requests are reading it (engines.go, StartIngest). Before this the block was read once at
	// boot and a later table was silently ignored — see Adopt.
	defMu             sync.RWMutex
	def               engine.IngestDef
	tokens            *enginetoken.HF
	civitaiTokens     *enginetoken.Civitai
	cluster           string
	ecs               ECSAPI
	logs              LogsAPI
	store             store.EngineIngestStore
	models            store.EngineModelStore
	storageMu         sync.RWMutex
	storage           *modelstore.Bucket
	onDone            func(role string)
	destinationUnused func(ctx context.Context, storage *modelstore.Bucket, role, s3key string) *APIError
}

// New makes an ingester. Nothing runs until Run is called.
func New(c Config) *Ingester {
	return &Ingester{
		def: c.Def, tokens: c.HF, civitaiTokens: c.Civitai, cluster: c.Cluster, ecs: c.ECS, logs: c.Logs,
		store: c.Store, models: c.Models, storage: c.Storage, onDone: c.OnDone,
		destinationUnused: c.DestinationUnused,
	}
}

// Def is what the stack declares RIGHT NOW, not what it declared at boot.
//
// 🔴 The difference is a whole deployment's ingest. A CloudFormation update that touches the
// ingest task definition registers a new revision and DEREGISTERS the previous one, and the
// table publishes `!Ref`'s ARN — the revision included, until the fix beside this one. An
// ingester that kept the block it booted with then answered `InvalidParameterException:
// TaskDefinition is inactive` for every ingest, forever, and the only way out was replacing the
// Control Plane. Measured on af-sandbox 2026-09-15, one stack update after the table in SSM
// already carried the new revision.
func (g *Ingester) Def() engine.IngestDef {
	if g == nil {
		return engine.IngestDef{}
	}
	g.defMu.RLock()
	defer g.defMu.RUnlock()
	return g.def
}

// HFTokens and Civitai are the secret carriers built from that block, read through the same
// lock because Adopt rebuilds them when the stack names different secrets.
func (g *Ingester) HFTokens() *enginetoken.HF {
	if g == nil {
		return nil
	}
	g.defMu.RLock()
	defer g.defMu.RUnlock()
	return g.tokens
}

func (g *Ingester) Civitai() *enginetoken.Civitai {
	if g == nil {
		return nil
	}
	g.defMu.RLock()
	defer g.defMu.RUnlock()
	return g.civitaiTokens
}

// Adopt takes the table's current ingest block, and reports whether anything moved.
//
// `secrets` rebuilds the two token carriers, and is called only when the stack names a different
// secret than the one they hold: they are handed out by pointer to the admin routes, so
// replacing them on every poll would be churn where the answer never changed.
func (g *Ingester) Adopt(def engine.IngestDef,
	secrets func(engine.IngestDef) (*enginetoken.HF, *enginetoken.Civitai)) bool {
	if g == nil || !def.OK() {
		return false
	}
	g.defMu.Lock()
	defer g.defMu.Unlock()
	if reflect.DeepEqual(g.def, def) {
		return false
	}
	was := g.def
	g.def = def
	if secrets != nil && (was.TokenSecret != def.TokenSecret ||
		was.CivitaiTokenSecret != def.CivitaiTokenSecret || was.HasToken != def.HasToken) {
		g.tokens, g.civitaiTokens = secrets(def)
	}
	log.Printf("engines: ingest declaration adopted from the table (task definition %q -> %q)",
		was.TaskDef, def.TaskDef)
	return true
}

func (g *Ingester) Storage() *modelstore.Bucket {
	if g == nil {
		return nil
	}
	g.storageMu.RLock()
	defer g.storageMu.RUnlock()
	return g.storage
}

func (g *Ingester) SetStorage(storage *modelstore.Bucket) bool {
	if g == nil || storage == nil || strings.TrimSpace(storage.Scope()) == "" {
		return false
	}
	g.storageMu.Lock()
	defer g.storageMu.Unlock()
	if g.storage != nil && g.storage.Scope() == storage.Scope() && g.storage.Configured() {
		return false
	}
	g.storage = storage
	return true
}

// Request is one "take this in", after the API has validated it.
type Request struct {
	Role, ModelID, Kind, S3Key string
	Description, BaseModel     string
	ContextTokens, MaxOutput   int
	Sizes                      []string
	// Params is what the form declared about how to run this model, already cleaned. It rides
	// through the JOB rather than being written up front because the row does not exist until
	// the download succeeds — and a row with settings and no weights would be a model the
	// catalogue offers and the box cannot load.
	Params *store.EngineParams
	// The licence acceptance, as (tenant, member, licence) — the fourth part of the tuple
	// (the timestamp) is taken when the row is finally written. AcceptedTenant is empty for a
	// super_admin, who acts for the deployment and has no tenant to act for.
	//
	// ⚠️ This struct is what job.Spec holds, so a job started before these fields existed
	// deserializes with them empty. That is the right answer, not a gap: nobody recorded them.
	AcceptedBy, AcceptedTenant, AcceptedLicense string
	Resolved                                    modelsource.Resolved
	// FileFlag is what this file IS within the model — the literal engine flag it is passed to
	// (`--vae`, `--t5xxl`), empty for a whole checkpoint. Without it every ingest produced a
	// one-file, unlabelled row and no split model could be assembled by taking parts in (ADR
	// 0072 P2 欠落 6).
	FileFlag string
	// Attach adds this file to the row ModelID already names instead of creating one. The two
	// are separate acts and only one of them may land on an id the catalogue already holds:
	// creating would upsert a working row's files, licence and enabled flag away.
	Attach bool
	// Replace swaps the file that row holds under the SAME flag, leaving every other column
	// alone. The third act, and the one a row's own checkpoint needs: Attach refuses a flag that
	// is taken and cannot touch the unlabelled slot at all, so without this the only way to move
	// a model to another quantisation was to forget the row — with its licence acceptance, its
	// family, its params and its enabled state — and build it again.
	Replace bool
	// MoveFrom is the key these bytes are ALREADY at, when the job's work is to relocate them
	// inside the bucket instead of downloading anything: the task copies server-side and deletes
	// the source, and the row's declaration is rewritten from MoveFrom to S3Key with FileFlag.
	//
	// 🔴 The fourth act, and the one a row staged in the wrong directory needs. Nothing else can
	// repair it: the file a ComfyUI loader cannot list is not missing, so taking it in again is a
	// second copy of a 4–13 GB file, and re-labelling alone leaves the bytes where no loader
	// looks. Empty for every ordinary ingest, which is what makes the task's default MODE the
	// download it has always been.
	MoveFrom string
	// The attention geometry read from the GGUF header before the job started (internal/modelfile/gguf.go).
	// Zero means it could not be read — a gated repository with no token, a file that is not a
	// GGUF, an upstream that refused the Range — and the row keeps the floor it always had.
	KVGeom modelfile.Geometry
	// VaeBundled is the same kind of fact for the image role, read from the safetensors header
	// before the job started (internal/modelfile/safetensors.go): does this checkpoint carry the VAE its
	// family decodes with. Written onto the FILE, so it survives the row being edited and moves
	// with a replacement.
	VaeBundled string
	// PartsFollowUp is the same promise for a SPLIT family's own parts — the text encoder and
	// VAE a diffusion model cannot generate without (internal/engineadmin/family_parts.go). A list rather than
	// one, because a family needs all of them or the row stays refused.
	PartsFollowUp []FollowUp
	// PartsMove is, per file flag, the key a follow-up part's bytes are at TODAY, when the plan
	// found them in the bucket under a name no loader lists (ADR 0085 decision 1). Without it
	// that second job would be a download of bytes this deployment has already bought; with it it
	// is one server-side `aws s3 mv`. Empty for every part that is downloaded or already at its
	// own key.
	PartsMove map[string]string
	// VaeFollowUp is the second file this ingest promised: the family's own VAE, attached to the
	// row this job creates. Decided while somebody was still at the form — the job finishes in
	// the reconciler, where a resolve failure has nobody to report itself to.
	VaeFollowUp *FollowUp
}

// Start creates the job row and launches the task. The row is written FIRST: a RunTask that
// succeeds and a CP that dies before recording it is a task nobody can see, which is the one
// outcome with no way back.
func (g *Ingester) Start(ctx context.Context, req Request) (store.EngineIngestJob, *APIError) {
	// PostIngest checks this before resolving the source so the normal request pays no download
	// for a recorded key. Keep the same fence here because follow-up VAEs start from the
	// reconciler, not that route; otherwise two completed checkpoints could upload different
	// bytes to the family's fixed VAE key before either attachment is registered.
	if g.destinationUnused == nil {
		return store.EngineIngestJob{}, internalErr(errors.New("no destination check"))
	}
	if aerr := g.destinationUnused(ctx, g.Storage(), req.Role, req.S3Key); aerr != nil {
		return store.EngineIngestJob{}, aerr
	}
	// The registered tokens are carried into the stack's secrets before EVERY ingest, both of
	// them regardless of which source this job is for. Not when it looks stale — nothing can
	// look stale here: the CP has no `GetSecretValue`, and a stack rebuilt under a registered
	// token holds the sentinel with no way to notice. Staged before the job row so a
	// deployment that cannot write a secret fails without leaving one.
	//
	// A move is the exception and it is not an optimisation: it reaches no upstream at all, so a
	// deployment whose secret write is refused would be blocked from repairing a row over a
	// credential neither container is going to read.
	if req.MoveFrom == "" {
		if aerr := tokenErr(g.HFTokens().Stage(ctx)); aerr != nil {
			return store.EngineIngestJob{}, aerr
		}
		if aerr := tokenErr(g.Civitai().Stage(ctx)); aerr != nil {
			return store.EngineIngestJob{}, aerr
		}
	}
	spec, _ := json.Marshal(req)
	job := store.EngineIngestJob{
		ID: store.NewID(), Role: req.Role, ModelID: req.ModelID, S3Key: req.S3Key,
		Source: req.Resolved.Source, State: store.EngineIngestPending,
		Bytes: req.Resolved.Bytes, Spec: string(spec), StartedBy: req.AcceptedBy,
		// Whose grant this ran under, so the panel can show one tenant its own downloads
		// while they are still downloads (ADR 0072 open question 11). The same value lands on
		// the catalogue row at the end, but that is minutes away and this list is what
		// somebody is watching in the meantime.
		TenantID: req.AcceptedTenant,
	}
	if err := g.store.PutEngineIngestJob(ctx, job); err != nil {
		return job, internalErr(err)
	}
	arn, err := g.runTask(ctx, req)
	if err != nil {
		job.State, job.Message = store.EngineIngestFailed, err.Error()
		_ = g.store.PutEngineIngestJob(ctx, job)
		return job, &APIError{http.StatusBadGateway, codeStartFailed, err.Error()}
	}
	job.TaskArn, job.State = arn, store.EngineIngestRunning
	if err := g.store.PutEngineIngestJob(ctx, job); err != nil {
		return job, internalErr(err)
	}
	log.Printf("engines: ingest %s started for %s/%s (%s)", job.ID, req.Role, req.ModelID, job.Source)
	return job, nil
}

// Reuse is what happens when the bytes are already this deployment's (ADR 0085 decision 1).
//
// Two shapes, and the plan decides which: at the CANONICAL key there is nothing to do but
// declare it, so the catalogue transition is applied immediately and no token is staged and no
// ECS task started; at ANOTHER key the bytes have to be relocated first, which is a task
// (`MODE=move`, a server-side `aws s3 mv`) and therefore the ordinary start — re-fetching a
// 13 GB file to put it one directory higher is the repair this deployment refuses to make.
func (g *Ingester) Reuse(ctx context.Context, req Request) (store.EngineIngestJob, *APIError) {
	if strings.TrimSpace(req.MoveFrom) != "" {
		return g.Start(ctx, req)
	}
	spec, _ := json.Marshal(req)
	job := store.EngineIngestJob{
		ID: store.NewID(), Role: req.Role, ModelID: req.ModelID, S3Key: req.S3Key,
		Source: req.Resolved.Source, State: store.EngineIngestPending,
		Bytes: req.Resolved.Bytes, Spec: string(spec), StartedBy: req.AcceptedBy,
		TenantID: req.AcceptedTenant,
	}
	if err := g.store.PutEngineIngestJob(ctx, job); err != nil {
		return job, internalErr(err)
	}
	if err := g.install(ctx, req, job.ID); err != nil {
		job.State, job.Message = store.EngineIngestFailed, err.Error()
		_ = g.store.PutEngineIngestJob(ctx, job)
		return job, &APIError{http.StatusConflict, codeBadBody, err.Error()}
	}
	job.State, job.Message = store.EngineIngestDone, ""
	if err := g.store.PutEngineIngestJob(ctx, job); err != nil {
		return job, internalErr(err)
	}
	log.Printf("engines: ingest %s reused %s for %s/%s", job.ID, req.S3Key, req.Role, req.ModelID)
	return job, nil
}

func (g *Ingester) runTask(ctx context.Context, req Request) (string, error) {
	def := g.Def()
	if g.ecs == nil || !def.OK() {
		return "", fmt.Errorf("this deployment's engine stack declares no ingest task")
	}
	out, err := g.ecs.RunTask(ctx, &ecs.RunTaskInput{
		Cluster:        aws.String(g.cluster),
		TaskDefinition: aws.String(def.TaskDef),
		LaunchType:     ecstypes.LaunchTypeFargate,
		NetworkConfiguration: &ecstypes.NetworkConfiguration{
			AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
				Subnets:        def.Subnets,
				SecurityGroups: def.SecurityGroups,
				AssignPublicIp: ecstypes.AssignPublicIpDisabled,
			},
		},
		Overrides: &ecstypes.TaskOverride{
			ContainerOverrides: overrides(req),
		},
	})
	if err != nil {
		return "", err
	}
	for _, f := range out.Failures {
		// A RunTask that placed nothing answers 200 with a failure list, and the reason
		// ("RESOURCE:MEMORY", "Capacity is unavailable") is the only useful sentence in it.
		return "", fmt.Errorf("ECS refused the task: %s %s", aws.ToString(f.Reason), aws.ToString(f.Detail))
	}
	if len(out.Tasks) == 0 {
		return "", fmt.Errorf("ECS started no task and gave no reason")
	}
	return aws.ToString(out.Tasks[0].TaskArn), nil
}

// overrides is what the two containers are told to do: fetch-and-upload for an
// ordinary ingest, and a server-side relocation when the bytes are already in the bucket.
//
// 🔴 MODE=move skips the download entirely — `fetch` exits at once and `upload` runs one
// `aws s3 mv`, which S3 performs inside the bucket. That is the whole reason a misplaced 13 GB
// file is repairable at all: the alternative is re-fetching bytes this deployment already owns,
// and the fetch container's ephemeral disk would have to hold them again.
func overrides(req Request) []ecstypes.ContainerOverride {
	if strings.TrimSpace(req.MoveFrom) != "" {
		return []ecstypes.ContainerOverride{
			{Name: aws.String("fetch"), Environment: env(map[string]string{"MODE": "move"})},
			{Name: aws.String("upload"), Environment: env(map[string]string{
				"MODE": "move", "FROM": req.MoveFrom, "KEY": req.S3Key,
			})},
		}
	}
	return []ecstypes.ContainerOverride{
		{Name: aws.String("fetch"), Environment: env(map[string]string{
			"URL": req.Resolved.DownloadURL, "SHA256": req.Resolved.SHA256,
			// Empty for a plain url: the script then sends no Authorization at all.
			"CREDENTIAL_FOR": req.Resolved.CredentialFor,
		})},
		{Name: aws.String("upload"), Environment: env(map[string]string{
			"KEY": req.S3Key,
		})},
	}
}

func env(kv map[string]string) []ecstypes.KeyValuePair {
	out := make([]ecstypes.KeyValuePair, 0, len(kv))
	for k, v := range kv {
		out = append(out, ecstypes.KeyValuePair{Name: aws.String(k), Value: aws.String(v)})
	}
	return out
}

// Reconcile brings every unfinished job up to date with ECS, and creates the catalogue row for
// the ones that finished. Called on a timer and whenever the panel asks for the list — the
// panel's own call is what makes a job look live while somebody is watching it.
func (g *Ingester) Reconcile(ctx context.Context) {
	if g == nil || g.store == nil || g.ecs == nil {
		return
	}
	jobs, err := g.store.ListActiveEngineIngestJobs(ctx)
	if err != nil || len(jobs) == 0 {
		return
	}
	arns := make([]string, 0, len(jobs))
	byArn := map[string]store.EngineIngestJob{}
	for _, j := range jobs {
		if j.TaskArn == "" {
			continue
		}
		arns = append(arns, j.TaskArn)
		byArn[j.TaskArn] = j
	}
	if len(arns) == 0 {
		return
	}
	out, err := g.ecs.DescribeTasks(ctx, &ecs.DescribeTasksInput{
		Cluster: aws.String(g.cluster), Tasks: arns,
	})
	if err != nil {
		log.Printf("engines: ingest reconcile failed: %v", err)
		return
	}
	for _, t := range out.Tasks {
		j, ok := byArn[aws.ToString(t.TaskArn)]
		if !ok || strings.ToUpper(aws.ToString(t.LastStatus)) != "STOPPED" {
			continue
		}
		g.finish(ctx, j, t)
	}
	// A task ECS no longer knows about (they are forgotten an hour after stopping) is not
	// "still running": a CP that was down through the whole download comes back to exactly
	// this, and leaving the job at `running` for ever is the one state nobody can clear.
	for _, f := range out.Failures {
		if j, ok := byArn[aws.ToString(f.Arn)]; ok {
			j.State = store.EngineIngestFailed
			j.Message = "ECS no longer knows this task (" + aws.ToString(f.Reason) + ") — check the bucket before retrying"
			_ = g.store.PutEngineIngestJob(ctx, j)
		}
	}
}

// finish records the outcome of one stopped task, and creates the catalogue row when it worked.
func (g *Ingester) finish(ctx context.Context, j store.EngineIngestJob, t ecstypes.Task) {
	failed := ""
	for _, c := range t.Containers {
		if c.ExitCode != nil && *c.ExitCode != 0 {
			failed = aws.ToString(c.Name)
		}
	}
	if failed == "" && aws.ToString(t.StoppedReason) != "" && len(t.Containers) == 0 {
		failed = "task"
	}
	if failed != "" {
		j.State = store.EngineIngestFailed
		j.Message = g.why(ctx, t, failed)
		if j.Message == "" {
			j.Message = "the " + failed + " container failed (" + aws.ToString(t.StoppedReason) + ")"
		}
		_ = g.store.PutEngineIngestJob(ctx, j)
		log.Printf("engines: ingest %s failed: %s", j.ID, j.Message)
		return
	}
	var req Request
	if g.models == nil || json.Unmarshal([]byte(j.Spec), &req) != nil || req.ModelID == "" {
		// The bytes are in the bucket; the row is not. A failed state keeps the panel from calling
		// the operation successful and names the manual recovery path without deleting the object.
		j.State = store.EngineIngestFailed
		j.Message = "the object was stored but its catalogue request could not be read back; register " + j.S3Key + " by hand"
		_ = g.store.PutEngineIngestJob(ctx, j)
		log.Printf("engines: ingest %s: %s", j.ID, j.Message)
		return
	}
	if err := g.install(ctx, req, j.ID); err != nil {
		j.State = store.EngineIngestFailed
		j.Message = "the object was stored but its catalogue change did not apply: " + err.Error()
		_ = g.store.PutEngineIngestJob(ctx, j)
		log.Printf("engines: ingest %s: %s", j.ID, j.Message)
		return
	}
	j.State, j.Message = store.EngineIngestDone, ""
	if err := g.store.PutEngineIngestJob(ctx, j); err != nil {
		log.Printf("engines: ingest %s installed its catalogue row but could not record completion: %v", j.ID, err)
	}
}

// install is the common, synchronous catalogue transition for a downloaded or reused object.
// The three store methods enforce the operation at write time: create cannot overwrite a row
// that won a race, attach requires a row, and replace requires the named slot.
func (g *Ingester) install(ctx context.Context, req Request, jobID string) error {
	if g.models == nil {
		return fmt.Errorf("no model catalogue")
	}
	file := store.EngineModelFile{
		Flag: req.FileFlag, S3Key: req.S3Key, Bytes: req.Resolved.Bytes, Source: req.Resolved.Source,
		ArtifactIdentity: req.Resolved.ArtifactIdentity,
		// What the header said before the download started. A file taken in AS a VAE answers the
		// question by being one, which is what keeps the scan from ever asking about it again.
		VaeBundled: req.VaeBundled,
	}
	if strings.TrimSpace(req.FileFlag) == "--vae" {
		file.VaeBundled = modelfile.VaeYes
	}
	if req.MoveFrom != "" {
		// The bytes did not change, so neither does what is known about them: the size, the
		// provenance and the immutable identity are the ones the row already carried, and the
		// move deliberately re-uses them rather than resolving the upstream again (it may be
		// gated, moved or gone — none of which would make these bytes any less this file).
		found, err := g.models.MoveEngineModelFile(ctx, req.Role, req.ModelID, req.MoveFrom, file)
		if err != nil {
			return err
		}
		if found {
			log.Printf("engines: ingest %s done: %s/%s now reads %s as %s (moved from %s)",
				jobID, req.Role, req.ModelID, req.S3Key, FlagLabel(req.FileFlag), req.MoveFrom)
			if g.onDone != nil {
				g.onDone(req.Role)
			}
			return nil
		}
		// 🔴 The row does not declare the old key — which is the NORMAL case since ADR 0085
		// decision 1, not a failure. The plan moves bytes this deployment already holds under a
		// name no loader lists into a row that does not exist yet (an object a forgotten row left
		// behind) or into a slot that row never had. The task has already put the bytes at their
		// destination, so what is left is the ordinary write: appended for a part, created for the
		// model itself. Only a replacement still fails here, because it names a file to swap and
		// there is none.
		if req.Replace {
			return fmt.Errorf("%s/%s no longer declares %s", req.Role, req.ModelID, req.MoveFrom)
		}
		if req.Attach {
			found, err := g.models.AppendEngineModelFile(ctx, req.Role, req.ModelID, file)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%s/%s no longer exists", req.Role, req.ModelID)
			}
			log.Printf("engines: ingest %s done: %s added to %s/%s (moved from %s)",
				jobID, FlagLabel(req.FileFlag), req.Role, req.ModelID, req.MoveFrom)
			if g.onDone != nil {
				g.onDone(req.Role)
			}
			return nil
		}
		// and on to the create below, with the file at its destination
	}
	if req.Replace {
		// 🔴 The geometry is written again, and only for the slot it describes. The row holds ONE
		// set of KV numbers and until now only the create path wrote them, so a gguf swapped for
		// another quantisation kept the previous file's geometry and went on estimating VRAM off
		// a file that no longer exists. A text encoder's replacement has no such opinion, so it
		// passes nil and the checkpoint's numbers stand.
		var kv *store.EngineModelKV
		if strings.TrimSpace(req.FileFlag) == "" {
			stored := modelfile.StoreKV(req.KVGeom)
			kv = &stored
		}
		found, err := g.models.ReplaceEngineModelFile(ctx, req.Role, req.ModelID, file, kv)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%s/%s no longer declares %s", req.Role, req.ModelID, FlagLabel(req.FileFlag))
		}
		// 🔴 The OLD object stays in the bucket. The CP has no s3:DeleteObject (ADR 0072 decision
		// 7) and the only principal that has is the ingest task — but this runs in the job
		// reconciler, with nobody waiting on an answer and no way to report one, and the keys it
		// would hand over are shared: `text_encoders/` is pointed at from more than one row
		// (measured on af-sandbox: `clip_l.safetensors` from two). A purge that cannot report
		// what it refused to delete is how a model nobody touched stops loading. The panel says
		// the bytes stay; deleting them is `?purge=1` on a row somebody chose to forget.
		log.Printf("engines: ingest %s done: %s of %s/%s replaced by %s (the previous object stays in the bucket)",
			jobID, FlagLabel(req.FileFlag), req.Role, req.ModelID, req.S3Key)
		if g.onDone != nil {
			g.onDone(req.Role)
		}
		return nil
	}
	if req.Attach {
		// One PART of a model that already has a row. Only the file is written: the licence
		// acceptance, the family and the enabled flag on that row were decided when it was
		// created, and this download knows none of them.
		found, err := g.models.AppendEngineModelFile(ctx, req.Role, req.ModelID, file)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%s/%s no longer exists", req.Role, req.ModelID)
		}
		log.Printf("engines: ingest %s done: %s added to %s/%s", jobID, FlagLabel(req.FileFlag), req.Role, req.ModelID)
		if g.onDone != nil {
			g.onDone(req.Role)
		}
		return nil
	}
	m := store.EngineModel{
		Role: req.Role, ID: req.ModelID, Kind: req.Kind,
		Files:       []store.EngineModelFile{file},
		Description: req.Description, BaseModel: req.BaseModel, Params: req.Params,
		ContextTokens: req.ContextTokens, MaxOutputTokens: req.MaxOutput, Sizes: req.Sizes,
		License:     req.Resolved.License,
		LicenseName: req.Resolved.LicenseName,
		LicenseURL:  req.Resolved.LicenseURL,
		// ⚠️ Created DISABLED whatever the request said. "The file is in the bucket" and
		// "members may use it" are different facts, and the second is a separate, deliberate
		// press of Enable — which is also the moment somebody reads the licence line.
		Enabled:           false,
		LicenseAcceptedBy: req.AcceptedBy, LicenseAcceptedAt: store.NowTS(),
		// Under whose grant, and to what. The tenant is what makes the acceptance auditable
		// after this job row is gone (ADR 0072 open question 11); the licence string is the
		// wording that was accepted, which the row's own License may no longer match.
		LicenseAcceptedTenant:  req.AcceptedTenant,
		LicenseAcceptedLicense: req.AcceptedLicense,
		CommercialUse:          modelsource.CommercialUse(req.Resolved),
		// What the publisher calls it, and the picture that shows what it draws (ADR 0088).
		// Off the same resolve as the licence beside it, so this costs no read of its own — and
		// like the licence it is a snapshot, which the metadata route re-takes on request.
		DisplayName: req.Resolved.DisplayName,
		VersionName: req.Resolved.VersionName,
		PreviewURL:  req.Resolved.PreviewURL,
		ThumbURL:    req.Resolved.ThumbURL,
		// Where it came from, kept for as long as the MODEL is. The job row holds it too, but a
		// job is a record of an event on its own timeline — it outlives the row it created and
		// says nothing about whether that model still exists (observed on the dev deployment,
		// 2026-09-09: two finished jobs for a model that had been forgotten and purged). The
		// question "which vendor is this model" has to be answerable from the model.
		Source: req.Resolved.Source,
		// The words this adapter answers to, kept rather than shown once and dropped (ADR 0081
		// decision 5). The resolve has read them all along and the wizard displayed them — with
		// no column they died with the form, and the adapter that reached the box changed
		// nothing visible.
		TrainedWords: req.Resolved.TrainedWords,
		// What a KV-cache estimate is computed from, read once here and never again: the file
		// is pinned by sha256, so its geometry cannot change under the row (ADR 0074 open
		// question 7).
		KVLayers: req.KVGeom.Layers, KVHeadsKV: req.KVGeom.HeadsKV,
		KVKeyLen: req.KVGeom.KeyLen, KVValueLen: req.KVGeom.ValLen,
		KVNextN: req.KVGeom.NextN, KVFullAttnInterval: req.KVGeom.FullAttnInterval,
		KVFullWidth: req.KVGeom.FullWidth, KVSWAWidth: req.KVGeom.SWAWidth,
		KVSlidingWindow: req.KVGeom.SlidingWindow,
		// The architecture's own limit, kept so the row can be re-fitted later without going
		// back through the ingest. 🔴 Stored, never APPLIED: what the model allows and what fits
		// on the card are different questions (ADR 0089), and only the first is the publisher's
		// to answer.
		ContextCeiling: req.Resolved.ContextLength,
	}
	created, err := g.models.CreateEngineModel(ctx, m)
	if err != nil {
		return err
	}
	if !created {
		return fmt.Errorf("%s/%s was created before this object could be installed", req.Role, req.ModelID)
	}
	log.Printf("engines: ingest %s done: %s/%s registered (disabled)", jobID, req.Role, req.ModelID)
	if g.onDone != nil {
		g.onDone(req.Role)
	}
	g.followUpVae(ctx, req)
	return nil
}

// followUpVae gives a row that was just created the VAE its checkpoint does not carry, either by
// declaring a file this deployment already holds or by starting a second download.
//
// It runs HERE, after the row exists, because an attach needs something to attach to. Everything
// that could have been decided earlier was: the plan was resolved while the operator was at the
// form, so this path makes no judgement and can report nothing — a failure is a log line and a
// row that keeps its `vae_missing` mark, which is the state the panel's own button fixes.
func (g *Ingester) followUpVae(ctx context.Context, req Request) {
	if fu := req.VaeFollowUp; fu != nil {
		g.followUpFile(ctx, req, *fu)
	}
	// The SPLIT families' parts (internal/engineadmin/family_parts.go) ride the same path: same promise, same
	// place it has to be kept, and the only thing that differs is which flag the file lands
	// under — which is why the loop is over one list rather than a second copy of this function.
	for _, fu := range req.PartsFollowUp {
		g.followUpFile(ctx, req, fu)
	}
}

// followUpFile keeps ONE of those promises.
func (g *Ingester) followUpFile(ctx context.Context, req Request, fu FollowUp) {
	if g.models == nil {
		return
	}
	if fu.Conflict != "" {
		// Planned as unstartable and never offered, so reaching here means a job spec outlived
		// the catalogue it was planned against. Logged rather than attempted: the download would
		// be refused for the taken key, minutes later, in a reconciler nobody is watching.
		log.Printf("engines: %s/%s left %s alone — %s is %s",
			req.Role, req.ModelID, fu.Flag, fu.S3Key, fu.Conflict)
		return
	}
	flag := strings.TrimSpace(fu.Flag)
	if flag == "" {
		flag = "--vae"
	}
	// The bytes are here, under a name no loader lists: one server-side move rather than a second
	// download of a file this deployment already owns (ADR 0085 decision 1). Attached, because
	// the row this follows up on exists by now.
	if from := strings.TrimSpace(req.PartsMove[flag]); from != "" {
		if _, aerr := g.Start(ctx, Request{
			Role: req.Role, ModelID: req.ModelID, S3Key: fu.S3Key, MoveFrom: from,
			AcceptedBy: req.AcceptedBy, AcceptedTenant: req.AcceptedTenant,
			Resolved: fu.Resolved, FileFlag: flag, Attach: true,
		}); aerr != nil {
			log.Printf("engines: %s/%s could not move %s to %s (%s): attach it from the panel",
				req.Role, req.ModelID, from, fu.S3Key, aerr.Message)
			return
		}
		log.Printf("engines: %s/%s is moving %s to %s", req.Role, req.ModelID, from, fu.S3Key)
		return
	}
	if fu.Staged {
		file := store.EngineModelFile{
			Flag: flag, S3Key: fu.S3Key, Bytes: fu.Bytes, Source: fu.Source,
			ArtifactIdentity: fu.ArtifactIdentity,
		}
		if flag == "--vae" {
			// The mark the VAE remedy exists to clear. A text encoder has no such question.
			file.VaeBundled = modelfile.VaeYes
		}
		found, err := g.models.AppendEngineModelFile(ctx, req.Role, req.ModelID, file)
		if err != nil || !found {
			log.Printf("engines: %s/%s did not take %s %s (found=%v): attach it from the panel",
				req.Role, req.ModelID, flag, fu.S3Key, found)
			return
		}
		log.Printf("engines: %s/%s declared %s, which this deployment already held", req.Role, req.ModelID, fu.S3Key)
		if g.onDone != nil {
			g.onDone(req.Role)
		}
		return
	}
	// 🔴 The licence tuple is the one the operator accepted at the form, carried rather than
	// re-read: they saw this file's terms beside the checkpoint's own (`family_vae` on the
	// resolve), and an acceptance recorded against anybody else would be a fiction.
	if _, aerr := g.Start(ctx, Request{
		Role: req.Role, ModelID: req.ModelID, S3Key: fu.S3Key,
		AcceptedBy: req.AcceptedBy, AcceptedTenant: req.AcceptedTenant,
		AcceptedLicense: modelsource.LicenceLabel(fu.Resolved),
		Resolved:        fu.Resolved, FileFlag: flag, Attach: true,
	}); aerr != nil {
		log.Printf("engines: %s/%s could not start the %s ingest (%s): attach it from the panel",
			req.Role, req.ModelID, flag, aerr.Message)
		return
	}
	log.Printf("engines: %s/%s is taking %s in (%s)", req.Role, req.ModelID, flag, fu.S3Key)
}

// FailureCode reads the ONE actionable thing out of a failed task's own words: the
// HTTP status the download earned, which for a gated repository is the difference between two
// completely different fixes.
//
// 🔴 Measured on af-sandbox (ADR 0072 P5 実機検証): with one registered token, FLUX.1-dev came
// down and SD3.5 Medium died on `curl: (22) The requested URL returned error: 403`, and
// accepting that repository's terms on Hugging Face with the token's own account fixed it.
// **401 and 403 are not the same failure**: 401 is a token that is not reaching the task
// (register one, check the secret), 403 is a token that arrived and an account that has not
// accepted THIS repository. A panel that said "gated" to both sends half its readers to the
// wrong screen. Civitai's own token (registered the same way, `internal/enginetoken/civitai.go`) earns
// the same two-way split.
//
// Read out of the message rather than carried on the job row: the status is the task's, the
// row has no column for it, and the classification is a pure function this file can be tested
// on with both statuses. Anchored on the phrasings the fetch container actually prints, so a
// filename containing 403 is not a diagnosis.
func FailureCode(source, msg string) string {
	switch m := statusRe.FindStringSubmatch(msg); {
	case m == nil:
		return ""
	case strings.HasPrefix(source, "civitai:"):
		if m[1] == "403" {
			return codeCivitaiLogin
		}
		return codeCivitaiNoToken
	case !strings.HasPrefix(source, "hf:"):
		return "" // a plain URL's 401 is the operator's own server, and this cannot advise on it
	case m[1] == "403":
		return codeGatedNotAccepted
	default:
		return codeGatedNoToken
	}
}

// statusRe matches the status in what the fetch container prints — curl's
// `The requested URL returned error: 403`, and the bare `HTTP/1.1 401` of a verbose run.
var statusRe = regexp.MustCompile(`(?i)(?:error:\s*|HTTP/[\d.]+\s+)(401|403)\b`)

// FlagLabel names a file's role in a log line. The empty flag is a whole checkpoint, and
// printing it as `""` reads as a bug in the line rather than as the normal case it is.
func FlagLabel(flag string) string {
	if strings.TrimSpace(flag) == "" {
		return "the checkpoint"
	}
	return flag
}

// why reads the last words of the failed container's log.
func (g *Ingester) why(ctx context.Context, t ecstypes.Task, container string) string {
	group := g.Def().LogGroup
	if g.logs == nil || group == "" {
		return ""
	}
	// The stream name ECS composes: <prefix>/<container>/<task id>.
	arn := aws.ToString(t.TaskArn)
	id := arn[strings.LastIndex(arn, "/")+1:]
	lines, err := g.logs.GetLogEvents(ctx, group, "ingest-"+container+"/"+container+"/"+id)
	if err != nil || len(lines) == 0 {
		return ""
	}
	// The last line that says something about the failure, not merely the last line: the fetch
	// prints its progress and then its complaint.
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l != "" {
			return l
		}
	}
	return ""
}

// Run reconciles unfinished jobs on a timer.
//
// The panel's own list call reconciles too, and that is the one somebody is watching; this loop
// is for the jobs nobody has open — a download started before lunch has to reach `done` and
// write its catalogue row whether or not the screen is up.
func (g *Ingester) Run(ctx context.Context) {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.Reconcile(ctx)
		}
	}
}

// pollEvery is deliberately slow. A download takes minutes; the panel refreshes itself
// while it is open, and DescribeTasks on every unfinished job every few seconds would be an API
// call per job per tick for a number nobody is reading.
const pollEvery = 30 * time.Second

// Logs reads a task's log group. Its own type because the CP has no CloudWatch Logs
// client anywhere else — this is the only place it needs one, and it is scoped to this stack's
// group by the policy 60-engines attaches.
type Logs struct{ api *cloudwatchlogs.Client }

func NewLogs(cfg aws.Config) *Logs {
	return &Logs{api: cloudwatchlogs.NewFromConfig(cfg)}
}

func (l *Logs) GetLogEvents(ctx context.Context, group, stream string) ([]string, error) {
	if l == nil || l.api == nil {
		return nil, nil
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := l.api.GetLogEvents(c, &cloudwatchlogs.GetLogEventsInput{
		LogGroupName:  aws.String(group),
		LogStreamName: aws.String(stream),
		// The tail is what says why: the fetch prints its progress and then its complaint.
		Limit:         aws.Int32(20),
		StartFromHead: aws.Bool(false),
	})
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(out.Events))
	for _, e := range out.Events {
		lines = append(lines, aws.ToString(e.Message))
	}
	return lines, nil
}

// DeleteObjects removes staged files from the bucket, in the ingest task's MODE=delete.
//
// ⚠️ This is the one thing the Control Plane genuinely cannot do itself. Its task role has no
// S3 action at all (ADR 0072 review R3) and the ADR chose to keep it that way, so "delete the
// bytes" is a job handed to the principal that put them there.
func (g *Ingester) DeleteObjects(ctx context.Context, keys []string) error {
	def := g.Def()
	if g == nil || g.ecs == nil || !def.OK() {
		return fmt.Errorf("this deployment's engine stack declares no ingest task")
	}
	out, err := g.ecs.RunTask(ctx, &ecs.RunTaskInput{
		Cluster:        aws.String(g.cluster),
		TaskDefinition: aws.String(def.TaskDef),
		LaunchType:     ecstypes.LaunchTypeFargate,
		NetworkConfiguration: &ecstypes.NetworkConfiguration{
			AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
				Subnets:        def.Subnets,
				SecurityGroups: def.SecurityGroups,
				AssignPublicIp: ecstypes.AssignPublicIpDisabled,
			},
		},
		Overrides: &ecstypes.TaskOverride{
			ContainerOverrides: []ecstypes.ContainerOverride{
				{Name: aws.String("fetch"), Environment: env(map[string]string{"MODE": "delete"})},
				// One task per model, not per file: a split model's parts belong to the same
				// decision, and the container loops over a space-separated list.
				{Name: aws.String("upload"), Environment: env(map[string]string{
					"MODE": "delete", "KEY": strings.Join(keys, " "),
				})},
			},
		},
	})
	if err != nil {
		return err
	}
	for _, f := range out.Failures {
		return fmt.Errorf("ECS refused the task: %s %s", aws.ToString(f.Reason), aws.ToString(f.Detail))
	}
	log.Printf("engines: deleting %d staged file(s) from the bucket", len(keys))
	return nil
}

// Geometry is the ingest path's one attempt at a model's geometry.
//
// Deliberately best-effort and silent about most failures: this runs while an administrator is
// waiting for a job to start, the answer is an IMPROVEMENT to an estimate rather than anything
// the ingest depends on, and every way it can fail already has a defined outcome — the row
// keeps its floor.
//
// Only GGUF is attempted. A safetensors checkpoint carries no such header, and ADR 0074's first
// measurement showed the image role's memory is dominated by compute buffers rather than by
// anything a header could declare.
func Geometry(ctx context.Context, kind string, res modelsource.Resolved,
	tokens *enginetoken.HF) modelfile.Geometry {
	if !strings.EqualFold(strings.TrimSpace(kind), "gguf") {
		return modelfile.Geometry{}
	}
	url := strings.TrimSpace(res.DownloadURL)
	if url == "" {
		return modelfile.Geometry{}
	}
	// A gated repository refuses the FILE to an anonymous caller even though it answered the
	// metadata (ADR 0072, "P5 を実機で押した"), so the registered token is used here for the
	// same reason the ingest task needs it. Without one, the read simply does not happen.
	var token string
	if res.Gated && tokens != nil {
		if t, aerr := tokens.Plaintext(ctx); aerr == nil {
			token = t
		}
	}
	geom, err := modelfile.GGUFGeometry(ctx, url, token)
	if err != nil {
		log.Printf("engines: %s: no KV geometry from the GGUF header (%v) - the row keeps its floor",
			res.Source, err)
		return modelfile.Geometry{}
	}
	return geom
}

// FollowUp is the second file an ingest promised to take in: the family's VAE, attached
// to the row the first download creates.
//
// It rides in the job's spec rather than being worked out when the job finishes, because that
// happens in the reconciler — where there is no request, no operator and nobody to report a
// resolve failure to. Everything a second job needs is therefore decided while somebody is still
// looking at the screen.
type FollowUp struct {
	// Flag is the role the file is attached under. Empty means `--vae`, which is what this type
	// carried before a SPLIT family's other parts (internal/engineadmin/family_parts.go) reused it — the zero
	// value therefore stays the VAE remedy's own meaning and no stored job changes shape.
	Flag  string
	S3Key string
	// Resolved is the download, for the case the bucket does not hold this file yet.
	Resolved modelsource.Resolved
	// Staged says the bytes are already here, declared by another row: then there is nothing to
	// download and the follow-up is one write.
	Staged                   bool
	Bytes                    int64
	Source, ArtifactIdentity string
	// Conflict is set when the destination key is ALREADY recorded by something this plan
	// cannot prove is the same file. It is not a download that failed — it is a download that
	// must not be offered: engineadmin.IngestDestinationUnused refuses one to a taken key, so the
	// press would end in "the S3 key … is already recorded" minutes after somebody accepted a
	// licence for it. Carried so the panel can say WHICH row or job is holding the key.
	Conflict string
}
