// Package modelsource reads the two places a model is taken in from, Hugging Face and Civitai:
// what they offer, what one file is, and what may not be done with it (ADR 0072). It only ever
// reads, and anonymously: no function here takes or sends the operator's token. Starting the
// download is internal/engineingest's.
package modelsource

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
)

// The APIs' base URLs. Variables rather than constants so a test can answer them locally: what
// this package does with a gated repository's metadata is exactly what has to be pinned, and
// reaching the real Hugging Face from a unit test would pin nothing and fail offline.
//
// CivitaiRedBase is civitai.red, the sister domain Civitai split off 2026-04-15 for NSFW
// browsing (same account, database and model/version ids as civitai.com — "Two Front Doors").
// Measured 2026-09-14: the anonymous `/api/v1/models` search omits NSFW-flagged results on
// EITHER host unless the request also carries `nsfw=true` — the domain itself gates nothing.
// So this only exists to point the search UI's "include NSFW" tab at the host Civitai's own
// site now treats as canonical for that content; resolve/ingest/download stay on
// CivitaiBase, which already answers a chosen NSFW version's metadata and file
// identically to civitai.red (same measurement).
var (
	HFBase         = "https://huggingface.co"
	CivitaiBase    = "https://civitai.com"
	CivitaiRedBase = "https://civitai.red"
)

// Source is where a file comes from, exactly one of the three.
type Source struct {
	HF      *HF      `json:"hf"`
	Civitai *Civitai `json:"civitai"`
	// URL is the escape hatch for a file neither API describes. sha256 is REQUIRED with it: a
	// download nobody can verify is the one thing this route exists to stop being normal.
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type HF struct {
	Repo     string `json:"repo"`
	File     string `json:"file"`
	Revision string `json:"revision"`
}

type Civitai struct {
	VersionID int    `json:"versionId"`
	File      string `json:"file"`
}

// Resolved is what the source turned out to be. Everything here is written into the
// catalogue row when the task succeeds, so the row says where its bytes came from without
// anybody retyping it.
type Resolved struct {
	DownloadURL string
	// CredentialFor names the service whose deployment-wide token the fetch task may send:
	// "hf", "civitai", or empty. Set ONLY by the hf and civitai resolvers; a plain url never
	// carries one, so an admin-chosen host cannot receive the operator's token. The fetch
	// script still checks the host (and every redirect hop) against its own allowlist.
	CredentialFor string
	SHA256        string
	Bytes         int64
	License       string
	LicenseName   string
	LicenseURL    string
	BaseModel     string
	Gated         bool
	// LoginRequired is Civitai's answer to "may anybody download this", and it is a DIFFERENT
	// fact from Gated: gating is a repository's terms, which an operator's token satisfies,
	// while this is a per-uploader switch with no token to satisfy it here at all (ADR 0072 P2
	// 欠落 5). Measured on af-sandbox: five assets split 200 / 401 / 403, and the metadata call
	// that says everything else about them answers 200 for all five.
	LoginRequired bool
	// Restrictions is the same closed vocabulary the search list uses (restrict*). The
	// resolve sees strictly more than the list does — the per-version document carries
	// `usageControl`, which `/api/v1/models` does not — so a row can pick up a mark here that
	// the card it was chosen from could not show.
	Restrictions []string
	// TrainedWords is a LoRA's trigger. Without it an adapter loads, changes nothing visible,
	// and looks like a broken ingest.
	TrainedWords []string
	// BaseModelSuggest is BaseModel translated into the provider's family vocabulary, or "".
	// A suggestion for the form — ADR 0072 decision 2 keeps the declaration with the operator.
	BaseModelSuggest string
	// What the publisher calls this, which version of it this is, and one example image at the
	// card and lightbox sizes (ADR 0088). Stored on the row, unlike ParamsHint above: the id is
	// derived from a FILE name and is therefore not a name anybody chose, so without these the
	// catalogue can only draw a key.
	//
	// 🔴 They cost no upstream read of their own. Civitai answers all four in the version
	// document this already decodes for the sha256 and the licence (measured live 2026-09-18:
	// `model.name`, `name` and ten `images[]`), and Hugging Face's `cardData.thumbnail` rides on
	// the model document the resolve has already fetched.
	DisplayName, VersionName string
	PreviewURL, ThumbURL     string
	// ParamsHint is what the author's own description says about how to run this, read out of
	// prose (internal/modelfile/params_hint.go). Offered to the form, never stored from here.
	ParamsHint modelfile.ParamsHint
	Source     string // what a person reads in the job list
	// ArtifactIdentity is the immutable machine answer to "are these the same bytes from the
	// same selected source". It is persisted per S3 object and compared verbatim on reuse;
	// Source remains the backwards-compatible human label and is never promoted into this.
	ArtifactIdentity string
	// The model's OWN maximum, straight off the GGUF header Hugging Face has already parsed
	// (`gguf.context_length` on the same call this reads everything else from). 🔴 It is a
	// suggestion, never the value: unsloth/Qwen3-Coder-30B-A3B-Instruct-GGUF says 262144 and
	// this deployment runs it at 32768, because what the architecture allows and what fits in
	// an L4 are different questions. The panel offers it and says whose number it is.
	ContextLength int
}

// Candidate is one file a repository offers. The list exists because a filename is
// something a person retypes from another window, and 🔴 a name one letter short (measured
// 2026-09-09: `flux1-dev.safetensor`) is indistinguishable from a name that is simply not there.
// Everything here comes from the same answer the resolve reads.
type Candidate struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	// Role says whether this file is a MODEL somebody can take in on its own, or one of the
	// three things a quantisation repository keeps beside its models (ADR 0089). Measured on
	// unsloth/Qwen3.8-27B-GGUF, 2026-09-18: thirty `.gguf` files, of which one is an importance
	// matrix, two are vision projectors and one is the second half of a split — so a plain list
	// of "every .gguf" buries the fourteen quantisations that are the point of the repository.
	//
	// 🔴 Classified, never filtered. This route is also the manual file picker, where hiding a
	// file is how somebody ends up comparing two strings across two windows (the fault the list
	// exists to fix). The panel folds what it does not need and can always open it again.
	Role string `json:"role,omitempty"`
}

// The three values Candidate.Role takes. Read off the NAME, which is a convention and not
// a header fact — the cost of being wrong is one row folded into the wrong group on a screen that
// can unfold it, and the alternative is one ranged read per file of a thirty-file repository.
//
// Shards are not among them: wanted drops every `-00002-of-00003` before this is
// reached, and has since ADR 0072, because taking one in downloads gigabytes and builds a row
// nothing can load.
const (
	CandidateModel     = "model"
	candidateProjector = "projector"
	candidateImatrix   = "imatrix"
)

func candidateRole(name string) string {
	base := strings.ToLower(BaseName(name))
	switch {
	case strings.HasPrefix(base, "imatrix"):
		return candidateImatrix
	case strings.HasPrefix(base, "mmproj"):
		return candidateProjector
	}
	return CandidateModel
}

// wantedExts says which files are worth offering for a role. A repository holds READMEs,
// configs and preview images too, and a list that includes them buries the two or three lines
// that are actually the model.
func wantedExts(kind string) []string {
	if kind == "gguf" {
		return []string{".gguf"}
	}
	return []string{".safetensors", ".ckpt", ".pt", ".sft"}
}

func wanted(name string, exts []string) bool {
	l := strings.ToLower(name)
	if isShard(l) {
		return false
	}
	for _, e := range exts {
		if strings.HasSuffix(l, e) {
			return true
		}
	}
	return false
}

// isShard spots one piece of a file split across several
// (`…-00001-of-00003.safetensors`, Hugging Face's convention for a repository stored in the
// diffusers layout). 🔴 Measured 2026-09-09 on black-forest-labs/FLUX.1-dev: nine .safetensors,
// five of them shards. A single shard is not a model — taking one in downloads gigabytes and
// produces a catalogue row nothing can load, which is the dead end this list exists to avoid.
// Whole multi-part staging is its own job (ADR 0072 open questions), not one entry in a picker.
var shardRe = regexp.MustCompile(`-\d{5}-of-\d{5}\.[a-z]+$`)

func isShard(lower string) bool { return shardRe.MatchString(lower) }

// Resolve turns a source into something the task can be told to fetch.
func Resolve(ctx context.Context, src Source) (Resolved, *APIError) {
	switch {
	case src.HF != nil:
		return resolveHF(ctx, *src.HF)
	case src.Civitai != nil:
		return resolveCivitai(ctx, *src.Civitai)
	case strings.TrimSpace(src.URL) != "":
		u := strings.TrimSpace(src.URL)
		if aerr := checkDirectURL(u); aerr != nil {
			return Resolved{}, aerr
		}
		// ⚠️ Not optional here, unlike on the two APIs that publish one. Nothing else in this
		// path can tell a truncated download from a complete one.
		if len(strings.TrimSpace(src.SHA256)) != 64 {
			return Resolved{}, &APIError{http.StatusBadRequest, codeBadSource,
				"a plain url needs its sha256 (64 hex characters) — nothing else can verify the download"}
		}
		hash := strings.ToLower(strings.TrimSpace(src.SHA256))
		return Resolved{
			DownloadURL: u, SHA256: hash, Source: u,
			ArtifactIdentity: "url:" + u + "#sha256:" + hash,
		}, nil
	}
	return Resolved{}, &APIError{http.StatusBadRequest, codeBadSource, "one of hf, civitai or url is required"}
}

// checkDirectURL refuses a plain url the fetch task must never be pointed at: not
// https, carrying userinfo, or naming a destination that resolves to loopback / link-local
// (cloud metadata) / unspecified — the same rule the egress proxy applies (egresssrv.InternalDest).
// The resolve step itself fetches nothing from a plain url; this is the one place the
// destination is judged before a task is launched.
func checkDirectURL(raw string) *APIError {
	bad := func(msg string) *APIError {
		return &APIError{http.StatusBadRequest, codeBadSource, msg}
	}
	if !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return bad("the url must be https")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return bad("the url is not valid")
	}
	if u.User != nil {
		return bad("the url must not carry a user name or password")
	}
	if egresssrv.InternalDest(u.Hostname()) {
		return bad("the url points at an internal address")
	}
	return nil
}

func HFArtifactIdentity(repo, file, revision, sha256 string) string {
	return "hf:" + repo + "@" + revision + "/" + file + "#sha256:" + strings.ToLower(sha256)
}

func civitaiArtifactIdentity(versionID int, file, sha256 string) string {
	return "civitai:" + strconv.Itoa(versionID) + "/" + file + "#sha256:" + strings.ToLower(sha256)
}

// SourceURL turns a recorded source back into the page a person can open, and is the
// inverse of the two `Source:` lines above. Empty when it cannot be composed, which the panel
// draws as plain text — a broken link in an operator's console is worse than a string.
//
// It is composed HERE and not in the panel for the same reason a search hit's `url` is (see
// civitaiModelURL): the two vendors spell it differently, and Civitai's needs a fact the
// source string does not look like it carries.
//
// 🔴 `civitai:<id>` is a model VERSION id, NOT the model id in the page's URL. The two are
// different numbers, so `civitai.com/models/<id>` opens A DIFFERENT MODEL. The version-only form
// is the one Civitai resolves, and it is already what this file hands to LicenseURL.
//
// 🔴 A plain URL is deliberately NOT linked. `url:` sources are the direct download of the
// weights — 22 GB in ADR 0072's table — and a text link in a panel that says "where this came
// from" must not be a click that starts one.
//
// ⚠️ Hugging Face keeps no revision in the source string, so the file link is `main`: if the
// repository moved the file, a 404 is the honest answer and the repository root is one click up.
// A two-segment source is left unlinked rather than guessed at — `hf:gpt2/model.gguf` is
// indistinguishable from a legacy single-segment repository whose file happens to be named like
// a repository, and the row cannot tell which it is.
func SourceURL(source string) string {
	s := strings.TrimSpace(source)
	switch {
	case strings.HasPrefix(s, "hf:"):
		parts := strings.SplitN(strings.TrimPrefix(s, "hf:"), "/", 3)
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return ""
		}
		return HFBase + "/" + parts[0] + "/" + parts[1] + "/blob/main/" + parts[2]
	case strings.HasPrefix(s, "civitai:"):
		id := strings.TrimPrefix(s, "civitai:")
		if _, err := strconv.Atoi(id); err != nil {
			return ""
		}
		// 🔴 `/model-versions/<id>` and NOT `/models/?modelVersionId=<id>`. A recorded source
		// carries the VERSION id and nothing else — the model id and its slug are a different
		// number and a different string — and the query form answers 200 with the model LIST,
		// which reads as a working link that goes to the wrong page (reported from the panel,
		// 2026-09-15). Measured the same day: `/model-versions/5038` answers 308 to
		// `/models/4451?modelVersionId=5038`, which 307s on to the slug. The redirect knows the
		// two facts this end does not, so it is the link to hand out.
		return CivitaiBase + "/model-versions/" + id
	}
	return ""
}

// hfDoc is the part of a model's API answer this file reads. One call serves both the
// listing and the resolve, so a person who picks a file from the list is choosing from the same
// answer the sha256 and the licence are then taken out of — the alternative is two reads that
// can disagree across a push to the repository.
type hfDoc struct {
	// SHA is the repository commit the requested revision resolved to. `main` is mutable, so the
	// literal request spelling cannot be the identity of bytes saved for later reuse.
	SHA      string `json:"sha"`
	Gated    any    `json:"gated"` // false, or "auto" / "manual" — a string is still gated
	CardData struct {
		License     any    `json:"license"` // a string, or a list on some cards
		LicenseName string `json:"license_name"`
		LicenseLink string `json:"license_link"`
		// What this repository was built from — a quantisation names the model it quantised, a
		// fine-tune the checkpoint it started from. Same shape problem as License: a string on
		// most cards and a list on some. It is read for ONE purpose, suggesting the family in
		// the ingest form, and is never stored as the family itself (decision 2).
		BaseModel any `json:"base_model"`
		// The picture the author put on the model card, when there is one (ADR 0088). The same
		// field the search list reads, on a document this route has already fetched. Hugging
		// Face offers no resizing, so it is the one size there is — the panel falls back to the
		// preview wherever it would draw a thumbnail.
		Thumbnail string `json:"thumbnail"`
	} `json:"cardData"`
	// Hugging Face parses the GGUF header itself and publishes the result here. Absent for
	// every repository that holds no GGUF, which is why the field is optional everywhere it
	// is read rather than a reason to fail.
	GGUF struct {
		ContextLength int    `json:"context_length"`
		Architecture  string `json:"architecture"`
	} `json:"gguf"`
	Siblings []struct {
		Name string `json:"rfilename"`
		Size int64  `json:"size"`
		LFS  struct {
			SHA256 string `json:"sha256"`
		} `json:"lfs"`
	} `json:"siblings"`
}

// readHF fetches a model's metadata, returning the revision it settled on so callers can
// build a download URL against the same one.
func readHF(ctx context.Context, repo, revision string) (hfDoc, string, *APIError) {
	rev := strings.TrimSpace(revision)
	if rev == "" {
		rev = "main"
	}
	api := HFBase + "/api/models/" + repo + "?blobs=true"
	if rev != "main" {
		api = HFBase + "/api/models/" + repo + "/revision/" + url.PathEscape(rev) + "?blobs=true"
	}
	var doc hfDoc
	if aerr := getJSON(ctx, api, &doc); aerr != nil {
		return hfDoc{}, rev, aerr
	}
	return doc, rev, nil
}

// resolveHF reads the model card and the file's LFS metadata.
//
// The licence is taken as TWO fields on purpose (ADR 0072 decision 10, review R8): Hugging Face
// answers `license: "other"` for both non-commercial models in the ADR's table and puts the real
// terms in `license_name`, so a catalogue that copies only the first shows them as "other".
func resolveHF(ctx context.Context, hf HF) (Resolved, *APIError) {
	repo := strings.Trim(strings.TrimSpace(hf.Repo), "/")
	file := strings.TrimPrefix(strings.TrimSpace(hf.File), "/")
	if repo == "" || file == "" {
		return Resolved{}, &APIError{http.StatusBadRequest, codeBadSource, "hf needs a repo and a file"}
	}
	doc, rev, aerr := readHF(ctx, repo, hf.Revision)
	if aerr != nil {
		return Resolved{}, aerr
	}
	var found bool
	out := Resolved{
		License:       firstString(doc.CardData.License),
		LicenseName:   strings.TrimSpace(doc.CardData.LicenseName),
		LicenseURL:    strings.TrimSpace(doc.CardData.LicenseLink),
		Gated:         hfGated(doc.Gated),
		Restrictions:  hfRestrictions(doc.Gated),
		BaseModel:     firstString(doc.CardData.BaseModel),
		ContextLength: doc.GGUF.ContextLength,
		Source:        "hf:" + repo + "/" + file,
		// The repository id IS the name here, and it is still worth storing (ADR 0088): the row
		// id is the file's stem, so `qwen3_coder_30b_q4` loses both the owner and the
		// quantiser that `unsloth/Qwen3-Coder-30B-A3B-Instruct-GGUF` names.
		DisplayName: repo,
		PreviewURL:  safeHTTPURL(strings.TrimSpace(doc.CardData.Thumbnail)),
	}
	// The model card, as text. It is the one place a Hugging Face author writes down how to run
	// the thing, and reading it costs one more GET on a route that has already made two.
	out.ParamsHint = modelfile.ParamsFromText(modelfile.ReadText(ctx,
		HFBase+"/"+repo+"/raw/"+url.PathEscape(rev)+"/README.md"))
	for _, s := range doc.Siblings {
		if s.Name != file {
			continue
		}
		found, out.Bytes, out.SHA256 = true, s.Size, strings.ToLower(s.LFS.SHA256)
		break
	}
	if !found {
		return Resolved{}, &APIError{http.StatusNotFound, codeFileUnknown,
			"the repository does not list " + file}
	}
	if out.LicenseURL == "" {
		out.LicenseURL = HFBase + "/" + repo
	}
	out.CredentialFor = "hf"
	out.DownloadURL = HFBase + "/" + repo + "/resolve/" + url.PathEscape(rev) + "/" + file
	// A repository may list a file with no LFS pointer (a small config, or a plain upload). The
	// download would still work; the verification would not, and that is the half that matters.
	if len(out.SHA256) != 64 {
		return Resolved{}, &APIError{http.StatusBadGateway, codeNoChecksum,
			"Hugging Face publishes no sha256 for " + file + " — take it in with an explicit url and sha256"}
	}
	// Only the API's resolved commit is immutable. A missing SHA must not be replaced by the
	// request spelling (`main`, a tag, or a branch): the ingest may proceed for compatibility,
	// but that object is deliberately unavailable for verified reuse.
	if resolvedRevision := strings.TrimSpace(doc.SHA); resolvedRevision != "" {
		out.ArtifactIdentity = HFArtifactIdentity(repo, file, resolvedRevision, out.SHA256)
	}
	return out, nil
}

// List answers "what does this source offer", so a filename is picked rather than
// retyped. Only files that can actually be taken in are returned: one with no sha256 would fail
// the resolve a moment later, and offering it is offering a dead end.
//
// A plain url addresses one file and has no listing — the caller keeps its own field for that.
func List(ctx context.Context, src Source, kind string) ([]Candidate, *APIError) {
	exts := wantedExts(kind)
	switch {
	case src.HF != nil:
		repo := strings.Trim(strings.TrimSpace(src.HF.Repo), "/")
		if repo == "" {
			return nil, &APIError{http.StatusBadRequest, codeBadSource, "hf needs a repo"}
		}
		doc, _, aerr := readHF(ctx, repo, src.HF.Revision)
		if aerr != nil {
			return nil, aerr
		}
		out := []Candidate{}
		for _, s := range doc.Siblings {
			if len(s.LFS.SHA256) != 64 || !wanted(s.Name, exts) {
				continue
			}
			out = append(out, Candidate{Name: s.Name, Bytes: s.Size,
				SHA256: strings.ToLower(s.LFS.SHA256), Role: candidateRole(s.Name)})
		}
		return sortCandidates(out), nil
	case src.Civitai != nil:
		if src.Civitai.VersionID <= 0 {
			return nil, &APIError{http.StatusBadRequest, codeBadSource, "civitai needs a versionId"}
		}
		doc, aerr := readCivitai(ctx, src.Civitai.VersionID)
		if aerr != nil {
			return nil, aerr
		}
		out := []Candidate{}
		for _, f := range doc.Files {
			if len(f.Hashes.SHA256) != 64 || !strings.EqualFold(f.Type, "Model") {
				continue
			}
			out = append(out, Candidate{
				Name: f.Name, Bytes: int64(f.SizeKB * 1024), SHA256: strings.ToLower(f.Hashes.SHA256),
				Role: candidateRole(f.Name),
			})
		}
		return sortCandidates(out), nil
	}
	return nil, &APIError{http.StatusBadRequest, codeBadSource,
		"only a Hugging Face repository or a Civitai version can be listed"}
}

// sortCandidates puts them in the order a person reads them: the repository's own top
// level first, then by name.
//
// Top level first because that is where the single-file checkpoint lives — FLUX.1-dev keeps
// `flux1-dev.safetensors` beside a whole diffusers tree of components, and the components are
// legitimate to stage one day (ADR 0072 decision 2's `text_encoders/` and `vae/`) but are never
// what somebody opening this picker came for. Within a level, by name, which for a GGUF
// repository groups the quantisations (…-q4_k_m, …-q5_k_m, …-q8_0) into the sequence somebody
// is choosing along.
func sortCandidates(c []Candidate) []Candidate {
	sort.SliceStable(c, func(i, j int) bool {
		ti, tj := !strings.Contains(c[i].Name, "/"), !strings.Contains(c[j].Name, "/")
		if ti != tj {
			return ti
		}
		return c[i].Name < c[j].Name
	})
	return c
}

// civitaiDoc is one model VERSION. Shared by the listing and the resolve for the same
// reason as the Hugging Face one.
type civitaiDoc struct {
	BaseModel string `json:"baseModel"`
	// What this version costs and whether it may be fetched at all. 🔴 `usageControl` is here
	// and NOT in `/api/v1/models` (measured 2026-09-12), so a model that Civitai will only run
	// on its own site looks ordinary in the search list and is caught at exactly this point.
	civitaiVersionFacts
	// ModelID is what the model's own document is read by, for the description the recommended
	// settings are usually in — a VERSION description is a changelog ("less flat, more
	// details"), the MODEL description is the page people write their settings on.
	ModelID int `json:"modelId"`
	// Description is the version's own, in HTML. Read first because when it does carry settings
	// they are this version's, which beats the model's older ones.
	Description string `json:"description"`
	// Name is the VERSION's name ("Meina V11", "Hard"), beside Model.Name below, which is the
	// model's ("MeinaMix"). The pair is what tells two rows of the same model apart — the one
	// thing a row id derived from a file name cannot express (ADR 0088).
	Name         string   `json:"name"`
	TrainedWords []string `json:"trainedWords"`
	Model        struct {
		Name string `json:"name"`
		Type string `json:"type"`
		NSFW bool   `json:"nsfw"`
		POI  bool   `json:"poi"`
	} `json:"model"`
	// The version's example images, the same list the search answer carries. Only the URL is
	// read: an example can be a video, and the transform the panel's URL asks for answers a
	// still frame for one (civitaiImageVariant), so `type` decides nothing here.
	Images []struct {
		URL string `json:"url"`
	} `json:"images"`
	Files []struct {
		civitaiFileFacts
		Name        string  `json:"name"`
		SizeKB      float64 `json:"sizeKB"`
		Type        string  `json:"type"`
		DownloadURL string  `json:"downloadUrl"`
		Hashes      struct {
			SHA256 string `json:"SHA256"`
		} `json:"hashes"`
	} `json:"files"`
}

// civitaiModelDoc is the model behind a version, read for one thing only: the description
// its author wrote the recommended settings into.
type civitaiModelDoc struct {
	Description string `json:"description"`
	civitaiLicenceFacts
}

func readCivitai(ctx context.Context, versionID int) (civitaiDoc, *APIError) {
	var doc civitaiDoc
	id := strconv.Itoa(versionID)
	if aerr := getJSON(ctx, CivitaiBase+"/api/v1/model-versions/"+id, &doc); aerr != nil {
		return civitaiDoc{}, aerr
	}
	return doc, nil
}

// resolveCivitai reads a model VERSION, which is what a Civitai download URL addresses.
//
// Measured 2026-09-09 (ADR 0072 open question 4, which the draft could not answer because the
// developer site was 404): `api/v1/model-versions/<id>` answers anonymously with
// `files[].hashes.SHA256` (upper-case hex), `files[].sizeKB` (kilobytes, fractional),
// `files[].downloadUrl`, `baseModel` and `model.type`.
func resolveCivitai(ctx context.Context, c Civitai) (Resolved, *APIError) {
	if c.VersionID <= 0 {
		return Resolved{}, &APIError{http.StatusBadRequest, codeBadSource, "civitai needs a versionId"}
	}
	doc, aerr := readCivitai(ctx, c.VersionID)
	if aerr != nil {
		return Resolved{}, aerr
	}
	id := strconv.Itoa(c.VersionID)
	want := strings.TrimSpace(c.File)
	for _, f := range doc.Files {
		if want != "" && f.Name != want {
			continue
		}
		if want == "" && !strings.EqualFold(f.Type, "Model") {
			continue // the version also carries config files and preview images
		}
		if len(f.Hashes.SHA256) != 64 {
			continue
		}
		// The model document, for the licence matrix and for the description the settings are
		// written in. One more read on a route that has already made one, and a failure is
		// silence rather than a refusal: neither of the two things it carries is worth losing
		// an ingest over.
		var model civitaiModelDoc
		if doc.ModelID > 0 {
			if aerr := getJSON(ctx, CivitaiBase+"/api/v1/models/"+strconv.Itoa(doc.ModelID), &model); aerr == nil {
				model.civitaiLicenceFacts = model.with(true)
			}
		}
		model.NSFW = model.NSFW || doc.Model.NSFW
		model.POI = model.POI || doc.Model.POI
		// The version's own description first: when it states settings they are this version's.
		hint := modelfile.ParamsFromText(modelfile.StripHTML(doc.Description))
		if hint.Empty() {
			hint = modelfile.ParamsFromText(modelfile.StripHTML(model.Description))
		}
		hash := strings.ToLower(f.Hashes.SHA256)
		images := make([]string, 0, len(doc.Images))
		for _, image := range doc.Images {
			images = append(images, image.URL)
		}
		preview, thumb := civitaiPreviewPair(images)
		return Resolved{
			DownloadURL:   f.DownloadURL,
			CredentialFor: "civitai",
			SHA256:        hash,
			Bytes:         int64(f.SizeKB * 1024),
			LoginRequired: !civitaiAnonymous(ctx, f.DownloadURL),
			Restrictions: civitaiRestrictions(model.civitaiLicenceFacts,
				doc.civitaiVersionFacts, []civitaiFileFacts{f.civitaiFileFacts}),
			TrainedWords: TrimStrings(doc.TrainedWords),
			ParamsHint:   hint,
			// Civitai publishes no licence field of the kind Hugging Face does — the terms are
			// per model on the site. Saying "unknown" is the honest answer; guessing one would
			// put a made-up licence in the panel next to the real ones.
			LicenseName: "see civitai model page",
			// The SAME redirect SourceURL hands out, and for the same reason: from here
			// the version id is all there is, and the query form lands on the model list. A
			// "see the model page" link that opens a list is the one kind of broken link nobody
			// reports, because it opens something.
			LicenseURL:       CivitaiBase + "/model-versions/" + id,
			BaseModel:        strings.TrimSpace(doc.BaseModel),
			Source:           "civitai:" + id,
			ArtifactIdentity: civitaiArtifactIdentity(c.VersionID, f.Name, hash),
			// What a person recognises this by (ADR 0088), off the same document.
			DisplayName: strings.TrimSpace(doc.Model.Name),
			VersionName: strings.TrimSpace(doc.Name),
			PreviewURL:  preview,
			ThumbURL:    thumb,
		}, nil
	}
	return Resolved{}, &APIError{http.StatusNotFound, codeFileUnknown,
		"that version publishes no file with a sha256" + named(want)}
}

// civitaiAnonymous asks the one question the metadata call cannot answer: may these bytes
// be fetched by somebody with no account?
//
// 🔴 ADR 0072 P2 欠落 5. `api/v1/model-versions/<id>` answers 200 with the hash, the size and
// the download URL for assets whose uploader has switched "you must be logged in to download"
// on — so `resolve` said `can_ingest: true`, the job ran, and the Fargate task died nine
// minutes later with `curl: (22) … error: 401`. What reaches the operator is an exit code.
// Measured on af-sandbox: five assets, answers split 200 / 401 / 403, per uploader.
//
// 🔥 Measured 2026-09-15: this used to be a HEAD, and that is wrong now. Civitai's download URL
// redirects (307) to a Cloudflare R2 presigned URL, and R2 signs the presigned URL for GET only
// — a HEAD against it comes back 403 no matter who uploaded the file or what they restricted.
// Confirmed live against a completely unwalled, 200k-download asset: HEAD 403, `GET` with
// `Range: bytes=0-0` 206. A HEAD-based probe therefore reads *every* Civitai asset as needing an
// account. A ranged GET costs one byte and is answered the same way the real download is.
//
// Short timeout, and it FAILS OPEN in every direction but the two it can read: a probe that
// could not run must not stop an ingest that would have worked, and a CDN that dislikes ranged
// GETs (405) is not a login wall. Only 401 and 403 — the two Civitai actually answers with —
// are read as "not anonymously".
func civitaiAnonymous(ctx context.Context, target string) bool {
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		return true
	}
	// Its own budget, well under modelfile.HTTP's: this rides on the admin path while
	// somebody is typing, and the answer is a status line.
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodGet, target, nil)
	if err != nil {
		return true
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := modelfile.HTTP.Do(req)
	if err != nil {
		return true
	}
	defer resp.Body.Close()
	return resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden
}

func named(f string) string {
	if f == "" {
		return ""
	}
	return " called " + f
}

// hfGated reads the gating flag, which is `false` or a string ("auto" / "manual").
func hfGated(v any) bool {
	switch g := v.(type) {
	case bool:
		return g
	case string:
		return strings.TrimSpace(g) != "" && !strings.EqualFold(g, "false")
	}
	return false
}

// firstString reads a card field that is a string on most models and a list on some.
func firstString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		if len(t) > 0 {
			if s, ok := t[0].(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// getJSON deliberately makes ONE round trip and never retries a 503: it backs the reads of one
// chosen model, and each of those callers has its own answer to a source that refused. A 503 that
// clears in under a second is retried where it is safe to, on the search path (searchGetJSON),
// because that is one request per user keystroke.
func getJSON(ctx context.Context, target string, out any) *APIError {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return &APIError{http.StatusBadRequest, codeBadSource, err.Error()}
	}
	resp, err := modelfile.HTTP.Do(req)
	if err != nil {
		// The CP reaches these through the NAT. A deployment that blocks outbound traffic gets
		// this, and the answer is the manual `run-task`, so say which way the call was going.
		return &APIError{http.StatusBadGateway, codeUnreachable,
			"could not reach " + hostOf(target) + ": " + err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &APIError{http.StatusBadGateway, codeForbidden,
			hostOf(target) + " refused the lookup (" + resp.Status + ")"}
	}
	if resp.StatusCode != http.StatusOK {
		return &APIError{http.StatusBadGateway, codeSourceError,
			hostOf(target) + " answered " + resp.Status}
	}
	if err := json.Unmarshal(body, out); err != nil {
		// 🔴 The panel gets the host and nothing else — an administrator can do nothing with a
		// decoder's complaint — so without this line the ONE thing worth knowing is written
		// down nowhere: "unreadable answer from huggingface.co" is the same sentence whatever
		// upstream changed shape. Measured 2026-09-10: a fractional `trendingScore` emptied
		// every text-to-image search and the field had to be found by re-fetching the API by
		// hand. encoding/json names the field, the value and the Go type it would not fit; the
		// target rides along because that is what makes the row fetchable again, and it
		// carries no token (decision 6: the CP only ever reads the source anonymously).
		log.Printf("engines: unreadable answer from %s: %v", target, err)
		return &APIError{http.StatusBadGateway, codeSourceError, "unreadable answer from " + hostOf(target)}
	}
	return nil
}

func hostOf(target string) string {
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		return u.Host
	}
	return target
}

// CommercialUse answers "may THIS DEPLOYMENT use it for a paid service" from the licence
// (ADR 0072 decision 10). Three values, and `unknown` is a real answer — the alternative is a
// list of every licence in the world, and a wrong "yes" is the expensive direction.
func CommercialUse(r Resolved) string {
	name := strings.ToLower(r.LicenseName + " " + r.License)
	switch {
	case strings.Contains(name, "non-commercial"), strings.Contains(name, "noncommercial"),
		strings.Contains(name, "-nc"), strings.Contains(name, "cc-by-nc"),
		// 🔴 A NAME, not a word: nothing in "qwen-research" says non-commercial, and the needles
		// above therefore answered `unknown` for it. Measured 2026-09-21 — Hugging Face's cardData
		// for Qwen/Qwen-Image-2.1 is `license: other`, `license_name: qwen-research`, and the
		// LICENSE file in that repository grants rights "FOR NON-COMMERCIAL PURPOSES ONLY"
		// (Qwen RESEARCH LICENSE AGREEMENT §2a). `unknown` is a real answer for a licence nobody
		// read; it is the wrong answer for one somebody did.
		strings.Contains(name, "qwen-research"), strings.Contains(name, "qwen research"):
		return "no"
	case strings.Contains(name, "apache-2.0"), strings.Contains(name, "mit"),
		strings.Contains(name, "openrail++"), strings.Contains(name, "creativeml-openrail-m"),
		strings.Contains(name, "bsd"):
		return "yes"
	}
	return "unknown"
}

// BaseName is the file's own name with every directory above it dropped. The layout is flat
// on purpose: each ComfyUI loader enumerates ONE directory and the Agent names a file by its base
// name, so a key that kept the upstream's `split_files/…` is a name no loader can ever offer.
func BaseName(file string) string {
	name := strings.TrimSpace(file)
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// LicenceLabel is the licence as an acceptance records it.
func LicenceLabel(res Resolved) string {
	return firstNonEmpty(res.LicenseName, res.License, "unstated")
}
