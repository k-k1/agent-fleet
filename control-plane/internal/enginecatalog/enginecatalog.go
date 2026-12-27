// Package enginecatalog is the engine model catalogue (ADR 0072 P0).
//
// ADR 0071 made a model a CloudFormation parameter: `LlmModelS3Key`, `ImageModelFile` and ten
// siblings flowed into the task definition's command line, the fetch sidecar and the SSM engine
// table. Swapping a checkpoint therefore meant a stack update. That is the wrong verb —
// "swap the model" is an operational act an administrator performs at night while the GPU is
// asleep, not a deployment act — and it does not fit either: 60-engines.yaml is within a
// kilobyte of CloudFormation's 51,200-byte template limit, so six parameters per model is a
// design with no room to grow.
//
// So the declaration moves. The stack keeps the VESSEL (capacity provider, service, bucket,
// task definition, ingest task); the catalogue says what goes in it. Three readers, and they
// are deliberately fed differently:
//
//   - the BOX reads an "active set" the CP publishes to SSM. It is read while the CP may not
//     even exist (60-engines is created before 30-ingress), so it cannot be an API call, and it
//     has to fit in a Standard-tier parameter — 4,096 characters, measured, not "a few KB".
//     That is why it carries S3 keys and flags and nothing else: no description, no licence.
//   - the AGENT reads /internal/engine/catalog, which is where the per-model window, the
//     description and the declared sizes live.
//   - the ADMIN PANEL reads the rows whole.
//
// Nothing here ever asks an ENGINE what it holds (ADR 0053). The engine is asleep exactly when
// somebody opens the panel.
package enginecatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// CacheTTL is how long one engine's rows are reused. The gateway consults the
// catalogue on every request (ADR 0072 decision 7), and a database round trip in front of every
// token is the same mistake reading the engine table per request would have been. Ten seconds
// is short enough that an administrator's toggle appears to take effect at once and long enough
// that a busy engine is not one SELECT per completion.
const CacheTTL = 10 * time.Second

// Catalog is one role's slice of engine_models, cached.
//
// A read failure keeps the previous answer rather than reporting an empty catalogue, and that
// is load-bearing rather than tidy: an empty catalogue means "do not start this engine, and
// stop it if it is up" (decision 1), so a transient database error would otherwise take a
// running GPU down and answer 503 to everyone using it.
type Catalog struct {
	store store.EngineModelStore
	role  string
	// Source replaces `store` as where this role's rows come from, for a row whose catalogue is
	// somebody else's (ADR 0079 decision 7 — a borrowed engine's declaration belongs to the far
	// administrator). nil for every ordinary row, which then reads the database as before.
	//
	// 🔴 A SOURCE, not a store: ADR 0079's review found that handing this type a
	// store.EngineModelStore whose writes refuse would refuse nothing at all, because no write ever
	// travels through here — every one of them addresses mgr.store directly, keyed by the role in
	// the request path. Refusing a write is internal/engineadmin/admin.go's job; this is only the read.
	Source func(context.Context) ([]store.EngineModel, error)

	mu     sync.Mutex
	rows   []store.EngineModel
	at     time.Time
	loaded bool
}

func New(st store.EngineModelStore, role string) *Catalog {
	return &Catalog{store: st, role: role}
}

// List returns this role's rows, refreshing at most once per TTL.
func (c *Catalog) List(ctx context.Context) []store.EngineModel {
	if c == nil || (c.store == nil && c.Source == nil) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded && time.Since(c.at) < CacheTTL {
		return c.rows
	}
	read := c.Source
	if read == nil {
		read = func(ctx context.Context) ([]store.EngineModel, error) {
			return c.store.ListEngineModels(ctx, c.role)
		}
	}
	rows, err := read(ctx)
	if err != nil {
		log.Printf("engines: reading the %s catalogue failed: %v", c.role, err)
		return c.rows // see the type comment: never turn a DB error into "no models"
	}
	c.rows, c.at, c.loaded = rows, time.Now(), true
	return c.rows
}

// Invalidate drops the cache after a write, so the panel's own re-read shows what it just did
// rather than the previous ten seconds' answer.
func (c *Catalog) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.loaded = false
	c.mu.Unlock()
}

// Enabled is what an administrator has switched on, which is what the box syncs and what the
// gateway will route to. LoRAs are included — they are enabled the same way — so callers that
// mean "models" filter on kind themselves.
func (c *Catalog) Enabled(ctx context.Context) []store.EngineModel {
	rows := c.List(ctx)
	out := make([]store.EngineModel, 0, len(rows))
	for _, m := range rows {
		if m.Enabled {
			out = append(out, m)
		}
	}
	return out
}

// HasModels answers the controller's "is there anything to serve" (decision 1(c)).
//
// TRUE when the catalogue cannot be read at all — a CP with no store, or a deployment older
// than this table. The false direction stops a GPU and refuses every request, so it is only
// ever returned on a definite empty answer.
func (c *Catalog) HasModels(ctx context.Context) bool {
	if c == nil || (c.store == nil && c.Source == nil) {
		return true
	}
	for _, m := range c.Enabled(ctx) {
		if IsLora(m) {
			continue // a LoRA on its own is not something an engine can be started with
		}
		return true
	}
	return false
}

// IsLora answers for the one kind that is an accessory rather than a model. It is
// asked in several places, so the comparison is here once.
func IsLora(m store.EngineModel) bool {
	return strings.EqualFold(strings.TrimSpace(m.Kind), engine.ModelKindLora)
}

// ComfyFileFlags is the per-file Flag vocabulary a comfy row may declare: "" for a
// single-file checkpoint, and one flag per part of a split model. Without these a catalogue row
// cannot describe FLUX.2 klein or Z-Image at all — they are a diffusion model, a text encoder
// and a VAE, three files that must each be labelled — which is why a panel offering only an S3
// key could register neither. Same duplication and same drift test as engine.ComfyFamilies.
//
// `--clip_g` was added after SD3.5 was first run on real hardware (ADR 0072 P2 残作業 5): with no
// way to name that file, SD3.5's TripleCLIPLoader had nothing to point at and the family could
// not generate at all. A missing flag is a family that silently does not work, which is why this
// List is served to the Console rather than hard-coded there.
var ComfyFileFlags = []string{"", "--diffusion-model", "--clip_l", "--clip_g", "--t5xxl", "--vae"}

// ComfyRequiredFlags is which files each family's TEMPLATE actually needs, and it is the
// difference between a row that has a family and a row that can generate.
//
// 🔴 Declaring the family clears `base_model_missing`, and until this existed nothing looked at
// whether the row held the files that family reads — so the panel went quiet about a row that
// was still refused at generation. Measured on af-sandbox (ADR 0072 P2 欠落 10): `flux1-dev` was
// a single unflagged 22.2 GiB file in `image/checkpoints/`, and the flux1 template wants a
// diffusion model, two text encoders and a VAE — no answer in the family selector could save it.
//
// Same duplication and same drift test as the two vocabularies above: the AUTHORITY is
// comfy_workflows.go's per-family guards, and engine_catalog_test.go reads them out of that
// file. Adding a family here without adding it there (or the reverse) fails that test.
var ComfyRequiredFlags = map[string][]string{
	"sd15":        {""},
	"sdxl":        {""},
	"sd35":        {"", "--clip_l", "--clip_g", "--t5xxl"},
	"flux1":       {"--diffusion-model", "--clip_l", "--t5xxl", "--vae"},
	"flux2-klein": {"--diffusion-model", "--clip_l", "--vae"},
	"zimage":      {"--diffusion-model", "--clip_l", "--vae"},
	// anima's text encoder (Qwen3-0.6B) and VAE (the Qwen-Image one) are published beside the
	// diffusion model in the SAME repository and are both ungated, so all three parts come down
	// the ordinary ingest route — but they are still three declarations, and a row holding only
	// the 4 GiB diffusion model has nothing to encode a prompt with.
	"anima": {"--diffusion-model", "--clip_l", "--vae"},
	// krea2 declares the same three parts, and its VAE is the same FILE as anima's (the
	// Qwen-Image one). Two rows pointing at one S3 key is a shape this catalogue already
	// carries — `text_encoders/` has been shared between SD3.5 and FLUX.1 since P2.
	"krea2": {"--diffusion-model", "--clip_l", "--vae"},
	// qwen-image-edit-2509 (ADR 0094 decision 1) is the same three-part shape as anima and
	// krea2: a diffusion model, a text encoder (Qwen2.5-VL-7B, declared as --clip_l by the same
	// "one encoder, one flag" convention those two follow), and the Qwen-Image VAE — the same
	// VAE file anima and krea2 already declare. internal/engineadmin/family_parts.go is what lets 1-press
	// ingest find the other two.
	"qwen-image-edit-2509": {"--diffusion-model", "--clip_l", "--vae"},
	// 2511 declares the same three roles and the same two non-main FILES: it is a separate family
	// because the graph is wired differently (ADR 0094 decision 6), not because it reads anything
	// else. Two rows pointing at one text encoder and one VAE is what the shared S3 keys in
	// internal/engineadmin/family_parts.go are for.
	"qwen-image-edit-2511": {"--diffusion-model", "--clip_l", "--vae"},
	// qwen-image-2.1 (ADR 0098) is the same three ROLES again and shares not one FILE with the
	// two above, which is the thing to read this line for. Its text encoder is Qwen3-VL-8B rather
	// than Qwen2.5-VL-7B, and its autoencoder is a 64-channel RGBA one at a downscale of 16 —
	// measured, comfy/latent_formats.py's QwenImage21 — against the 16-channel Qwen-Image VAE the
	// four families above all point at. The S3 keys in internal/engineadmin/family_parts.go are therefore new
	// keys and not shared ones: handing this family the Qwen-Image VAE decodes to noise.
	"qwen-image-2.1": {"--diffusion-model", "--clip_l", "--vae"},
}

// MissingFileFlags answers "what would this row still be refused for", as the list of
// file roles its declared family needs and the row does not have. Empty for everything the
// question cannot be asked about: a provider that does not dispatch on a family, a LoRA, and a
// row whose family is not one of the vocabulary (`base_model_missing` is that row's answer, and
// two marks saying the same thing is one too many).
func MissingFileFlags(provider string, m store.EngineModel) []string {
	if engine.BaseModelsFor(provider) == nil || IsLora(m) {
		return nil
	}
	want, ok := ComfyRequiredFlags[strings.TrimSpace(m.BaseModel)]
	if !ok {
		return nil
	}
	have := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		if strings.TrimSpace(f.S3Key) != "" {
			have[strings.TrimSpace(f.Flag)] = true
		}
	}
	var missing []string
	for _, w := range want {
		if !have[w] {
			missing = append(missing, w)
		}
	}
	return missing
}

// FamilyMainFlag is the role a family's OWN weights play, for the families that are
// published in parts. Empty for a family whose template reads a whole checkpoint (sd15, sdxl,
// sd35) and for one this provider has no list for — in both cases there is nothing to be wrong
// about, because `""` is a role those templates do read.
//
// It is the first required flag rather than a second table: ComfyRequiredFlags is written
// weights-first for every split family, and a second list would be one more thing to keep in
// step with comfy_workflows.go.
func FamilyMainFlag(family string) string {
	want, ok := ComfyRequiredFlags[strings.TrimSpace(family)]
	if !ok || len(want) == 0 || slices.Contains(want, "") {
		return ""
	}
	return want[0]
}

// ComfyRoleDir is the directory inside the bucket a file of this ROLE has to be staged in,
// relative to the engine's own key (`image/`).
//
// 🔴 This is not a convention and a wrong answer is never reported anywhere: the box mirrors the
// bucket (`/ComfyUI/models` -> `/models/image`), every ComfyUI loader builds its menu from ONE
// directory, and the Agent names a file by its BASE NAME (engines.go, engineImageFiles). So a
// diffusion model staged at `image/checkpoints/…` — or at `image/diffusion_models/split_files/…`
// — is a name `UNETLoader` can never list, and the row reads as "the model does not work".
// Measured on af-sandbox twice: a 22.2 GiB flux1 checkpoint (ADR 0072 P2 残作業 5) and every
// Anima / Krea 2 row (2026-09-15).
//
// The Console composes the destination key from the same table (`engineIngestPrefix`,
// adminEngineModels.tsx) and contract_engine_keys_test.go pins the two together.
func ComfyRoleDir(flag string, lora bool) string {
	if lora {
		return "loras/"
	}
	switch strings.TrimSpace(flag) {
	case "--diffusion-model":
		return "diffusion_models/"
	// All three encoders live in one directory — that IS what TripleCLIPLoader enumerates.
	case "--clip_l", "--clip_g", "--t5xxl":
		return "text_encoders/"
	case "--vae":
		return "vae/"
	default:
		return "checkpoints/"
	}
}

// ComfyKeyFor is where a file of this role belongs, in full: the engine's own key, the
// role's directory and the file's BASE NAME. Flat on purpose — see ComfyRoleDir.
func ComfyKeyFor(role, flag, file string, lora bool) string {
	name := strings.TrimSpace(file)
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimSpace(role) + "/" + ComfyRoleDir(flag, lora) + name
}

// FileFlagsFor is the file vocabulary an engine's provider understands, or nil when a row
// is always one unlabelled file (sdcpp loads a single checkpoint with -m).
func FileFlagsFor(provider string) []string {
	if strings.TrimSpace(provider) == "comfy" {
		return ComfyFileFlags
	}
	return nil
}

// BaseModelValid answers whether a row may be written for this provider. An empty family
// is refused for a provider that HAS a vocabulary, because the row would be registered,
// enabled, offered in generate_image's `model` enum — and then fail at generation with a
// message about a workflow template, minutes and a cold start later.
func BaseModelValid(provider, baseModel string) bool {
	vocab := engine.BaseModelsFor(provider)
	if vocab == nil {
		return true
	}
	for _, f := range vocab {
		if f == strings.TrimSpace(baseModel) {
			return true
		}
	}
	return false
}

// --- the active set the box reads ------------------------------------------------

// activeSet is what one engine's box is told to load. Every field name is short and
// every optional one is omitted, because the whole document has to fit in an SSM Standard-tier
// parameter: 4,096 CHARACTERS, measured (a 4,200-character PutParameter is refused with
// `ValidationException`). Advanced tier is 8 KB at $0.05/month and is a decision to take when
// a real deployment needs it, not a default to spend on a maybe.
//
// There is no description, licence or vram figure here on purpose. Those belong to the panel
// and to the Agent's catalogue, and putting them in this document is how it would quietly stop
// fitting.
type activeSet struct {
	// V is the shape's version. The sidecar is baked into a CloudFormation template and a box
	// can be running a template older than the CP that writes this.
	V int `json:"v"`
	// Key is the engine key, echoed so a parameter read from the wrong path is obvious in a log.
	Key string `json:"key"`
	// Start names the model the engine is STARTED with: the image role's selected checkpoint,
	// or the llm role's default. One field for both because the sidecar has no role-specific
	// branch — that is what "one sidecar, not one per role" means (decision 1(a)).
	Start  string        `json:"start,omitempty"`
	Models []activeModel `json:"models,omitempty"`
	// Loras are BARE S3 KEYS, not entries. A LoRA is never started with, carries no flags and
	// has no window, and the engines find them by scanning a directory (`--lora-model-dir`,
	// ComfyUI's `models/loras`) — so the box needs the files and nothing else. The name, the
	// description and the base model an agent chooses by stay in the catalogue, where the
	// character budget is not 4,096. Measured: as entries, 20 LoRAs cost 1,840 characters of
	// the document against 1,000 as keys.
	Loras []string `json:"loras,omitempty"`
}

type activeModel struct {
	ID string `json:"id"`
	// Files is a mixed list on purpose: a plain STRING is a key whose file goes to the
	// engine's own `-m`, and the object form is one part of a split model with the literal
	// flag it belongs to. The overwhelming case is one flagless file, and wrapping that in
	// `{"k":…}` costs seven characters times every model in the deployment.
	Files []any    `json:"f,omitempty"`
	Args  []string `json:"a,omitempty"`
	// Ctx is the window this model is started with (llama-server's -c). Per MODEL rather than
	// per engine, which is what ADR 0072 decision 3 turns into a router flag in P1.
	Ctx int `json:"c,omitempty"`
	// Lo are the LoRA adapters PINNED to this model (ADR 0072 decision 5, the llm half): each
	// entry is `<s3 key>:<scale>`, which is llama.cpp's own `--lora-scaled FNAME:SCALE` spelling
	// so the sidecar joins them with commas and writes ONE preset key.
	//
	// Pinned rather than chosen per request: to the member this is a model that happens to
	// include a fine-tune, and opencode sees an ordinary model id. Choosing per request is the
	// virtual-model-id half of the same decision, and it is deliberately later (P5) because it
	// makes the gateway rewrite a request body for the first time.
	//
	// The scale is always written, `1` included: `--lora-scaled x:1` is exactly `--lora x`, and
	// one spelling is one code path in the jq that builds the preset.
	Lo []string `json:"lo,omitempty"`
}

// activeFile is one part of a SPLIT model. There is no local path: the box mirrors the
// bucket, so `image/checkpoints/x.safetensors` lands at
// `/models/image/checkpoints/x.safetensors`. That halves the document AND leaves a tree
// ComfyUI reads unchanged (ADR 0071 decision 6).
type activeFile struct {
	// Flag is the literal engine flag this file is passed to (`--vae`, `--t5xxl`).
	Flag string `json:"g"`
	Key  string `json:"k"`
}

// activeSetMaxChars is SSM's Standard-tier limit. Measured against the real API on
// 2026-09-08: 4,200 characters came back `ValidationException: Standard tier parameters
// support a maximum parameter value of 4096 characters`.
const activeSetMaxChars = 4096

// buildActiveSet turns one role's enabled rows into the document the box reads.
func buildActiveSet(key string, rows []store.EngineModel) activeSet {
	set := activeSet{V: 1, Key: key}
	for _, m := range rows {
		if !m.Enabled {
			continue
		}
		if IsLora(m) {
			for _, f := range m.Files {
				if k := strings.TrimSpace(f.S3Key); k != "" {
					set.Loras = append(set.Loras, k)
				}
			}
			continue
		}
		e := activeModel{ID: m.ID, Args: m.Args, Ctx: m.ContextTokens, Lo: lorasPinnedTo(m.ID, rows)}
		for _, f := range m.Files {
			k := strings.TrimSpace(f.S3Key)
			if k == "" {
				continue
			}
			if f.Flag == "" {
				e.Files = append(e.Files, k)
				continue
			}
			e.Files = append(e.Files, activeFile{Flag: f.Flag, Key: k})
		}
		set.Models = append(set.Models, e)
		// Selected (image) and Default (llm) are the same question asked of two roles, and the
		// store keeps each exclusive within its role, so the last writer here cannot disagree
		// with itself.
		if m.Selected || m.Default {
			set.Start = m.ID
		}
	}
	// Something has to be started with. Falling back to the first enabled model rather than
	// leaving it empty matters for the seeded case and for an administrator who enabled a
	// checkpoint but never pressed "select": an engine with models and no start flag would
	// come up as the `sleep infinity` placeholder, which reads exactly like a broken deploy.
	if set.Start == "" && len(set.Models) > 0 {
		set.Start = set.Models[0].ID
	}
	return set
}

// loraScaleArg is how a LoRA row declares the strength it is pinned at. It rides in the
// row's `args` rather than in a column of its own because a weight is meaningful for exactly one
// kind of row, and `args` is already the place a row says something only its engine understands.
// Absent, unreadable or out of range means 1 — the strength llama.cpp's own `--lora` applies.
const loraScaleArg = "--scale"

// lorasPinnedTo is the adapters a model carries, as `<key>:<scale>` entries.
//
// A LoRA names its base by ID in `base_model` — the llm role's vocabulary for that column, where
// the image role puts a ComfyUI family (decision 2). Both are "what this adapter belongs to", and
// neither is ever guessed from a name.
//
// A LoRA whose base is disabled or absent is pinned to NOTHING rather than to something else.
// That case is not silent: engineadmin.Panel.Row marks the row `lora_base_missing`, because an
// adapter that quietly does nothing looks exactly like one that is working.
func lorasPinnedTo(base string, rows []store.EngineModel) []string {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil
	}
	var out []string
	for _, l := range rows {
		if !l.Enabled || !IsLora(l) || strings.TrimSpace(l.BaseModel) != base {
			continue
		}
		scale := loraScale(l)
		for _, f := range l.Files {
			if k := strings.TrimSpace(f.S3Key); k != "" {
				out = append(out, k+":"+scale)
			}
		}
	}
	return out
}

// LoraBasePresent answers whether this adapter has something to be pinned to: an ENABLED
// model row (not another LoRA) whose id is its `base_model`.
func LoraBasePresent(lora store.EngineModel, rows []store.EngineModel) bool {
	base := strings.TrimSpace(lora.BaseModel)
	if base == "" {
		return false
	}
	for _, m := range rows {
		if m.Enabled && !IsLora(m) && strings.TrimSpace(m.ID) == base {
			return true
		}
	}
	return false
}

// loraScale reads `--scale <v>` out of a row's args, as the string the preset carries.
// Rendered from the parsed float rather than echoed, so nothing an operator typed reaches a
// command line unchecked — `--lora-scaled` splits on `:` and `,`, and a value holding either
// would silently move the boundary between two adapters.
func loraScale(m store.EngineModel) string {
	for i, a := range m.Args {
		if strings.TrimSpace(a) != loraScaleArg || i+1 >= len(m.Args) {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(m.Args[i+1]), 64)
		if err != nil || v < 0 || v > 2 {
			break // the same range the image side offers, and the same answer to nonsense: the default
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	return "1"
}

// activeSetJSON renders the document and refuses one that cannot be read back.
//
// The size check is here rather than at the call site because EVERY writer has to make it: an
// active set that is one character too long is rejected by SSM, and the failure surfaces as an
// engine that keeps loading yesterday's model — the parameter simply does not change.
func activeSetJSON(set activeSet) (string, error) {
	// The box builds a shell command line out of these keys and relies on word splitting to
	// turn `/models/cmdline` into arguments, so a key with whitespace in it becomes two
	// arguments and the engine starts with a file name it cannot open. S3 permits the
	// character; this pipeline does not, and the honest place to say so is here rather than in
	// a start failure nobody can read.
	for _, m := range set.Models {
		for _, f := range m.Files {
			if err := activeKeyOK(activeFileKey(f)); err != nil {
				return "", fmt.Errorf("model %s: %w", m.ID, err)
			}
		}
	}
	for _, k := range set.Loras {
		if err := activeKeyOK(k); err != nil {
			return "", err
		}
	}
	b, err := json.Marshal(set)
	if err != nil {
		return "", err
	}
	if len(b) > activeSetMaxChars {
		return "", fmt.Errorf("the active set for %s is %d characters, over SSM's Standard-tier limit of %d: "+
			"disable some models, or move the parameter to Advanced tier",
			set.Key, len(b), activeSetMaxChars)
	}
	return string(b), nil
}

// activeFileKey reads the key out of either form of a file entry.
func activeFileKey(f any) string {
	switch v := f.(type) {
	case string:
		return v
	case activeFile:
		return v.Key
	}
	return ""
}

func activeKeyOK(key string) error {
	if key == "" || strings.ContainsAny(key, " \t\n\r") {
		return fmt.Errorf("the S3 key %q has whitespace in it, which the engine's command line cannot carry", key)
	}
	// `,` and `:` are llama.cpp's own separators in `--lora-scaled FNAME:SCALE,...`, which is how
	// a pinned adapter reaches the preset (decision 5). A key holding either would not fail — it
	// would move the boundary between two adapters, and the engine would load a path nobody
	// named. Refused for every key rather than for LoRAs alone: one rule is one thing to know,
	// and no key this deployment writes has ever wanted them.
	if strings.ContainsAny(key, ",:") {
		return fmt.Errorf("the S3 key %q holds a ',' or ':', which llama.cpp reads as a separator between LoRA adapters", key)
	}
	return nil
}

// ActiveParamName is where one engine's active set lives, derived from the engine table's
// own parameter name so a deployment that moved that prefix moves both together. The CP task
// role's SSM write is scoped to /af-ws/*, which is the whole reason the base has to stay there.
func ActiveParamName(base, key string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/" + key + "/active"
}

// SSMWriteAPI is the narrow write port, so a test can capture what was published.
type SSMWriteAPI interface {
	PutParameter(context.Context, *ssm.PutParameterInput, ...func(*ssm.Options)) (*ssm.PutParameterOutput, error)
}

// PublishActiveSet writes one engine's active set to SSM.
//
// It is called at CP start and after every catalogue change, and it is deliberately NOT called
// from the request path: the box reads this once, when it starts, and republishing it per
// request would be an SSM write in front of every completion.
func PublishActiveSet(ctx context.Context, w SSMWriteAPI, param, key string, rows []store.EngineModel) error {
	value, err := activeSetJSON(buildActiveSet(key, rows))
	if err != nil {
		return err
	}
	_, err = w.PutParameter(ctx, &ssm.PutParameterInput{
		Name:      aws.String(param),
		Type:      "String",
		Value:     aws.String(value),
		Overwrite: aws.Bool(true),
		// Deliberately no Tier: Standard is the default and asking for Advanced would start
		// charging $0.05/month per engine for a document that fits.
	})
	if err != nil {
		return fmt.Errorf("publishing the active set to %s: %w", param, err)
	}
	log.Printf("engines: %s active set published to %s (%d bytes)", key, param, len(value))
	return nil
}

// --- the shapes the Agent and the panel read --------------------------------------

// AgentRow is one model as /internal/engine/catalog reports it. The Agent turns
// these into opencode's per-model `limit` and into generate_image's own model list, so the
// window is per MODEL here — the correction ADR 0071 had to make after P1 ("two models with
// different windows are two engines") is exactly what the catalogue removes.
//
// The window is omitted rather than zeroed when it was never declared. A zero reaches opencode
// as a context of 0, which switches auto-compaction off — the state the field exists to fix.
// warm is the id of the model the Control Plane last saw THIS engine actually answer with
// (ADR 0072 decision 7's warm_model) — "" when nothing is known warm, in which case no row ever
// gets the flag. It rides on this function rather than being read off m itself because warmth is
// an in-memory, per-CP-process fact (engineServed, package main), never a stored column: a served model column
// would say something is warm when it might not even be the CP process that watched it happen.
//
// 🔴 This is the ONLY projection of a catalogue row the Agent ever sees, and therefore the only
// one the image generation pane can be built from (ADR 0081 decision 5 — no second,
// browser-authenticated catalogue). A field `store.EngineModel` holds and this function does not
// emit is a field that does not exist downstream, and nothing goes red: the same way agentsession.Session
// silently dropped fields. `trained_words`, `license_name`, `license_url` and `source_url` were
// exactly that until ADR 0081 — the store had them, the row never carried them.
func AgentRow(m store.EngineModel, warm string) map[string]any {
	row := map[string]any{"id": m.ID}
	if m.ContextTokens > 0 {
		row["context_tokens"] = m.ContextTokens
		if m.MaxOutputTokens > 0 {
			row["max_output_tokens"] = m.MaxOutputTokens
		}
	}
	if m.Description != "" {
		row["description"] = m.Description
	}
	// What a MEMBER is shown instead of the id (ADR 0090). 🔴 Beside the id and never instead of
	// it: `id` is what a request names, what opencode keys a model by and what the gateway routes
	// on, so this relay carries a name to DRAW and changes nothing anybody sends.
	//
	// Absent for a row nobody has read a model page for, and every reader falls back to the id —
	// which is the behaviour before this existed, and therefore a safe absence.
	if label := Label(m); label != "" {
		row["label"] = label
	}
	if len(m.Sizes) > 0 {
		row["sizes"] = m.Sizes
	}
	if m.BaseModel != "" {
		row["base_model"] = m.BaseModel
	}
	// What this checkpoint's publisher says to keep out (ADR 0072 follow-up, negative prompts).
	// It reaches the sampler only on the families that have a negative branch, which is the
	// Agent's call to make and to report — the catalogue states the fact and nothing more.
	if m.NegativePrompt != "" {
		row["negative"] = m.NegativePrompt
	}
	// What this model asks to be run at, when its row says (store.EngineParams). The provider
	// reads it field by field over its family's own recipe, so a row that declares two numbers
	// changes two numbers — which is why it rides as the whole object and not as a flattened
	// set of scalars that cannot tell "declared 0" from "did not say".
	if m.Params != nil {
		row["params"] = m.Params
	}
	// The words an adapter answers to, and where the model came from (ADR 0081 decision 5). The
	// four below are what the member-facing catalogue is built from — the pane offers a trigger
	// as a chip and names the licence next to the model — and this is the only relay the Agent
	// reads, so a field absent here is a field that cannot exist there.
	//
	// Omitted rather than emitted empty, like everything else on this row: the reader treats
	// absence as "nothing was declared", and an empty licence name drawn as a licence is worse
	// than no line at all.
	if len(m.TrainedWords) > 0 {
		row["trained_words"] = m.TrainedWords
	}
	if m.LicenseName != "" {
		row["license_name"] = m.LicenseName
	}
	if m.LicenseURL != "" {
		row["license_url"] = m.LicenseURL
	}
	// The page a person can open, composed here for the reason the admin row composes it: the
	// stored `Source` is `civitai:<version>` or `hf:<repo>/<file>`, and turning either into a
	// URL is knowledge only this side has (modelsource.SourceURL, including that a Civitai source is a
	// VERSION id). Relaying the raw token under a name ending in `_url` would make every reader
	// reimplement it — and a `url:` source, which modelsource.SourceURL refuses to link because the
	// click is the weights themselves, would become a 22 GB download in a member's browser.
	if u := modelsource.SourceURL(m.Source); u != "" {
		row["source_url"] = u
	}
	if m.Selected {
		row["selected"] = true
	}
	if m.Default {
		row["default"] = true
	}
	if warm != "" && m.ID == warm {
		row["warm"] = true
	}
	// Files (ADR 0072 P2): the comfy provider is the first reader, to fill in a workflow
	// template's loader nodes. Kept in sd.cpp's own flag spelling (EngineModelFile's own
	// comment) rather than translated into a second vocabulary for the same fact.
	if len(m.Files) > 0 {
		files := make([]map[string]any, 0, len(m.Files))
		for _, f := range m.Files {
			files = append(files, map[string]any{"flag": f.Flag, "s3_key": f.S3Key})
		}
		row["files"] = files
	}
	return row
}

// syncMBps is what S3 to the box's EBS volume actually ran at, the slow end of the
// measured band (104-147 MB/s over four cold starts, ADR 0071 measurement 8 and ADR 0072 P0
// measurement 5). It turns a declared file size into the seconds enabling a model adds to the
// next cold start — an ESTIMATE, and the panel says so: the fast end is 40% quicker and a box
// that already holds the file pays nothing.
const syncMBps = 104

// syncSecs is how long this model's files take to reach the box, or 0 when nobody
// declared their size. Rounded UP: the number exists to set an expectation about a wait, and a
// 40-second sync reported as "+0 s" is worse than saying nothing.
func syncSecs(m store.EngineModel) int {
	var total int64
	for _, f := range m.Files {
		total += f.Bytes
	}
	if total <= 0 {
		return 0
	}
	per := int64(syncMBps) * 1000 * 1000
	return int((total + per - 1) / per)
}

// AdminRow is one model as the admin panel reads it: everything the catalogue holds
// except the S3 keys' bulk, plus the licence fields, which are the whole point of keeping two
// of them (Hugging Face reports `other` for both non-commercial models in ADR 0072's table).
func AdminRow(m store.EngineModel) map[string]any {
	row := map[string]any{
		"id":       m.ID,
		"kind":     m.Kind,
		"enabled":  m.Enabled,
		"selected": m.Selected,
		"default":  m.Default,
	}
	if m.Description != "" {
		row["description"] = m.Description
	}
	if m.ContextTokens > 0 {
		row["context_tokens"] = m.ContextTokens
		row["max_output_tokens"] = m.MaxOutputTokens
	}
	if m.VramMiB > 0 {
		row["vram_mib"] = m.VramMiB
	}
	// What this model would want on the card, and how well that is known (ADR 0074 decision 6).
	// Computed here rather than in the panel because the file sizes it is derived from are not
	// on the wire — and because "unknown" has to be a value the client receives, not the absence
	// of one, which is what would let it be drawn as a comfortable 0.
	if need, source := VramNeed(m); source != engine.VramUnknown {
		row["vram_need_mib"] = need
		row["vram_need_source"] = source
	} else {
		row["vram_need_source"] = engine.VramUnknown
	}
	// What the KV cache costs per 1024 tokens of window, the same figure the ingest form is
	// given (engineadmin.ResolvedRow). The panel MULTIPLIES it, so one number answers every window
	// somebody could type — and it is what lets an ALREADY REGISTERED row be judged and
	// re-fitted without going back through the ingest. Until this was here the edit dialog had
	// raw number boxes and no verdict, so correcting a window meant doing the arithmetic by
	// hand, which is the thing ADR 0089 set out to stop asking of people.
	//
	// 🔴 ABSENT, never 0, when the row has no geometry: "nobody could read it" and "it measured
	// zero" are different facts, and a 0 would be drawn as a window that costs nothing.
	//
	// kv_mib_fixed rides with it for the sliding-window layers, whose cache stops growing at
	// their cap — see modelfile.KVPricing. Absent when there are none, like its neighbour.
	if per1k, fixed := modelfile.KVPricing(modelfile.RowGeometry(m)); per1k > 0 || fixed > 0 {
		row["kv_mib_per_1k_tokens"] = per1k
		if fixed > 0 {
			row["kv_mib_fixed"] = fixed
		}
	}
	// The architecture's own limit, under the SAME name the ingest form receives it by, because
	// it is the same fact and the panel prices it the same way. 🔴 A ceiling, not a setting:
	// absent when the row was registered before it was stored, and the panel then offers no
	// one-press re-fit — a window proposed with no upper bound is one the model was never
	// trained for.
	if m.ContextCeiling > 0 {
		row["context_length"] = m.ContextCeiling
	}
	if m.License != "" {
		row["license"] = m.License
	}
	if m.LicenseName != "" {
		row["license_name"] = m.LicenseName
	}
	if m.LicenseURL != "" {
		row["license_url"] = m.LicenseURL
	}
	if m.BaseModel != "" {
		row["base_model"] = m.BaseModel
	}
	// What the publisher calls this and the example image it published (ADR 0088). The panel
	// draws the name as the card's title and keeps the id underneath — the id is the key
	// everything else is written in, so it is shown and never replaced.
	//
	// Each omitted rather than emitted empty, like the rest of this row: absence is what the
	// panel reads as "nobody recorded one", and it is the predicate the metadata button is
	// offered on. A row that would emit `display_name: ""` would be a row nothing ever offers to
	// fill in.
	if m.DisplayName != "" {
		row["display_name"] = m.DisplayName
	}
	if m.VersionName != "" {
		row["version_name"] = m.VersionName
	}
	if m.PreviewURL != "" {
		row["preview_url"] = m.PreviewURL
	}
	if m.ThumbURL != "" {
		row["thumb_url"] = m.ThumbURL
	}
	// The row's own negative prompt, so the panel can show and edit what this checkpoint is told
	// to keep out. Absent rather than empty on a row that declares none — the Agent's own
	// measured default is what such a row gets, and an empty box is how an operator says so.
	if m.NegativePrompt != "" {
		row["negative_prompt"] = m.NegativePrompt
	}
	// The words an adapter answers to. Here so the panel can show and correct them, and so that
	// reading a row and posting it back rebuilds it — the register route takes the same key.
	// Absent on a row with none, which is every checkpoint.
	if len(m.TrainedWords) > 0 {
		row["trained_words"] = m.TrainedWords
	}
	// The generation defaults this row declares (store.EngineParams). Absent when it declares
	// none, which is what the panel draws as "the family's own recipe" — an object of zeros
	// would read as "this model runs at 0 steps".
	if m.Params != nil {
		row["params"] = m.Params
	}
	// Which vendor's model of that name this is. Absent for a seeded row, which came from the
	// stack rather than from anywhere with a URL — and absent rather than "unknown", so the
	// panel omits the line instead of asserting a provenance nobody recorded.
	if m.Source != "" {
		row["source"] = m.Source
		// And the page it names, composed here because the panel cannot: `civitai:<id>` is a
		// model VERSION id and the URL that opens the right model is not `/models/<id>` (see
		// modelsource.SourceURL). ABSENT when it could not be composed — the panel then prints the
		// source as text, which is what a `url:` source and an unrecognised prefix get.
		if u := modelsource.SourceURL(m.Source); u != "" {
			row["source_url"] = u
		}
	}
	if m.Precision != "" {
		row["precision"] = m.Precision
	}
	if len(m.Sizes) > 0 {
		row["sizes"] = m.Sizes
	}
	if files := fileNames(m); len(files) > 0 {
		row["files"] = files
	}
	// 🔴 And the row as it was DECLARED — the S3 keys, the flags and the sizes, in the shape
	// `POST …/models` reads back. `files` above is base names for a person to read, which is
	// not enough to rebuild anything: since P6 the catalogue is the only declaration there is,
	// so a forgotten row was recoverable only by whoever happened to have kept a copy. One
	// file could be retyped from a note (measured on the dev deployment, ADR 0072 P6 R2); a
	// FLUX.1 row is four keys and four flags and could not.
	//
	// Super-admin only, which is what this whole map is (GET /api/admin/engines is
	// withSuperAdmin) — the Agent's catalogue is built by AgentRow and carries
	// none of this.
	if rows := FileRows(m); len(rows) > 0 {
		row["file_rows"] = rows
	}
	// The per-model flags, for the same reason: they are part of the declaration and nothing
	// else on the wire carries them.
	if len(m.Args) > 0 {
		row["args"] = m.Args
	}
	if s := syncSecs(m); s > 0 {
		row["sync_secs"] = s
	}
	// Who accepted the licence, and whether this deployment may charge for what the model
	// makes (ADR 0072 decision 10). Both are absent rather than empty when nobody recorded
	// them — a row staged before phase P4, or registered by hand.
	if m.LicenseAcceptedBy != "" {
		row["license_accepted_by"] = m.LicenseAcceptedBy
		row["license_accepted_at"] = m.LicenseAcceptedAt
		// Under whose grant it was accepted, and to what (ADR 0072 open question 11). Both
		// stay ABSENT rather than empty: no tenant means a super_admin accepted for the
		// deployment, which the panel draws differently from "a tenant did", and a blank
		// licence means nobody wrote one down rather than "no terms".
		if m.LicenseAcceptedTenant != "" {
			row["license_accepted_tenant"] = m.LicenseAcceptedTenant
		}
		if m.LicenseAcceptedLicense != "" {
			row["license_accepted_license"] = m.LicenseAcceptedLicense
		}
	}
	if m.CommercialUse != "" {
		row["commercial_use"] = m.CommercialUse
	}
	return row
}

// FileRows is the file list a MACHINE reads: the whole declaration, keyed exactly
// as `POST …/models` takes it, so the answer to "what was this row" can be posted straight
// back. `s3Key` rather than `s3_key` for that reason alone — it is the spelling the register
// route already reads, and a round trip that needed a rename would not be one.
//
// Empty fields are omitted: a flagless file is the whole checkpoint, and a size nobody
// declared must stay undeclared rather than come back as a measured 0.
func FileRows(m store.EngineModel) []map[string]any {
	out := make([]map[string]any, 0, len(m.Files))
	for _, f := range m.Files {
		k := strings.TrimSpace(f.S3Key)
		if k == "" {
			continue
		}
		row := map[string]any{"s3Key": k}
		if flag := strings.TrimSpace(f.Flag); flag != "" {
			row["flag"] = flag
		}
		if f.Bytes > 0 {
			row["bytes"] = f.Bytes
		}
		// Where THIS part came from, and its link. The row's own `source` describes the file that
		// created the row only (store.EngineModelFile.Source): a split model's parts are routinely
		// from different repositories, and one line at the top of the row reads as the provenance
		// of all four. Absent on a row taken in before this existed, which stays "nobody recorded"
		// rather than being drawn as unknown.
		if s := strings.TrimSpace(f.Source); s != "" {
			row["source"] = s
			if u := modelsource.SourceURL(s); u != "" {
				row["source_url"] = u
			}
		}
		// Whether this file bundles the VAE its family decodes with, as it was read from the
		// file's own header. Absent for everything nobody has read, which the panel draws as a
		// question not yet asked rather than as a fault.
		if v := strings.TrimSpace(f.VaeBundled); v != "" {
			row["vae_bundled"] = v
		}
		out = append(out, row)
	}
	return out
}

// fileNames is the file list a person reads — base names, not keys. The full key is
// in the bucket, in the active set and in file_rows above; a row's meta line is not where
// somebody reconstructs a path.
func fileNames(m store.EngineModel) []string {
	out := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		if k := strings.TrimSpace(f.S3Key); k != "" {
			out = append(out, path.Base(k))
		}
	}
	return out
}

// NegativeMaxRunes bounds the administrator's exclusion list. It is not a storage limit —
// the settings row would take a novel — but a wire one: this string rides on every catalogue
// answer to every workspace, and the tool description it eventually shapes is a fixed cost every
// session pays on every tools/list. A keyword list, not a policy document.
const NegativeMaxRunes = 500

// Label is what a MEMBER is shown instead of the row id (ADR 0090).
//
// The id is a key: derived from a file name, unique within one role, and what every request, S3
// path and active set is written in. A member never sees an S3 path, so for them the id buys
// nothing and costs everything — `qwen3.8-27b-ud-iq2_s` beside `qwen3.8-27b-ud-iq4_xs` in a
// picker is two strings differing by four characters with nothing to choose between them.
//
// Composed HERE, for the reason modelsource.SourceURL is: this is the only side that holds all three
// parts, and a second composition in the Agent and a third in the browser would be three
// spellings of one name. Empty for a row nobody has read a model page for, and every reader then
// falls back to the id — which is today's behaviour and therefore a safe absence.
func Label(m store.EngineModel) string {
	name := strings.TrimSpace(m.DisplayName)
	if name == "" {
		return ""
	}
	if suffix := variant(m); suffix != "" {
		return name + " " + suffix
	}
	return name
}

// variant is the part that tells two rows of the SAME model apart: the version a
// Civitai row names, or the quantisation a Hugging Face file is called.
//
// 🔴 Read off `source` and never off the id. The id is the file name lower-cased, and a row
// registered by hand or seeded has an id that was never a file name at all — un-mangling it would
// be re-deriving a transformation `source` already records exactly.
func variant(m store.EngineModel) string {
	if v := strings.TrimSpace(m.VersionName); v != "" && !strings.EqualFold(v, strings.TrimSpace(m.DisplayName)) {
		return v
	}
	repo := strings.TrimSpace(m.DisplayName)
	prefix := "hf:" + repo + "/"
	source := strings.TrimSpace(m.Source)
	if repo == "" || !strings.HasPrefix(source, prefix) {
		return ""
	}
	file := modelsource.BaseName(strings.TrimPrefix(source, prefix))
	stem := TrimFileExt(file)
	// A repository repeats the model's name on every one of its files
	// (`Qwen3.8-27B-UD-IQ2_S.gguf` in `unsloth/Qwen3.8-27B-GGUF`), so the repository's own last
	// segment is the part worth dropping. Nothing else is: a file named some other way keeps its
	// whole stem, which is longer than ideal and never wrong.
	model := strings.TrimSuffix(repo[strings.LastIndex(repo, "/")+1:], "-GGUF")
	if model != "" && len(stem) > len(model) && strings.EqualFold(stem[:len(model)], model) {
		if rest := strings.TrimLeft(stem[len(model):], "-_."); rest != "" {
			return rest
		}
	}
	return stem
}

// fileExtRe is the container format a model file's name ends in.
var fileExtRe = regexp.MustCompile(`(?i)\.(safetensors|gguf|ckpt|pt|sft|bin)$`)

// TrimFileExt is a model file's name without its container format.
func TrimFileExt(file string) string { return fileExtRe.ReplaceAllString(file, "") }

// VramNeed is what one model wants in VRAM, and how well that is known.
func VramNeed(m store.EngineModel) (int, string) {
	if m.VramMiB > 0 {
		return m.VramMiB, engine.VramDeclared
	}
	var total int64
	for _, f := range m.Files {
		total += f.Bytes
	}
	if total == 0 {
		return 0, engine.VramUnknown
	}
	weights := int(total / (1024 * 1024))
	// The KV cache, when the row knows enough to say. Both halves are required and neither is
	// guessed: the geometry comes from the GGUF header (internal/modelfile/gguf.go) and the window is the
	// operator's declared `context_tokens`, because llama.cpp allocates for the context it is
	// GIVEN, not the one the model was trained at — measured, a 1.5B whose header says 32768
	// allocated 448 MiB for the 16384 it was started with.
	if kv := modelfile.KVCacheMiB(modelfile.RowGeometry(m), m.ContextTokens); kv > 0 {
		return weights + kv, engine.VramWeightsKV
	}
	return weights, engine.VramFloor
}
