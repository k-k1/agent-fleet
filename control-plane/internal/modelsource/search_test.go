package modelsource

// Searching for something to take in (ADR 0072 decision 11).
//
// The fixtures are shaped from what the live APIs answered on 2026-09-09, including the two
// fields that made the narrow decode necessary: `cardData.extra_gated_prompt` and
// `gguf.chat_template`, each over a kilobyte on a real row.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource/modelsourcetest"
)

// hfLastQuery is for the assertions that do not care which lane asked — every lane carries the
// sort, the expansions and the search word identically.
func hfLastQuery(qs *[]url.Values) url.Values {
	if len(*qs) == 0 {
		return url.Values{}
	}
	return (*qs)[len(*qs)-1]
}

// 🔴 The upstream row is much bigger than the hit. `expand[]=cardData` also delivers the whole
// gating prompt and `expand[]=gguf` the whole chat template — measured, each over a kilobyte —
// and this list is drawn 20 rows at a time.
func TestSearchCopiesOnlyTheFieldsThePanelDraws(t *testing.T) {
	_, q := hfSearchStub(t, modelsourcetest.SearchBody)
	hits, aerr := searchHF(t.Context(), SearchReq{Q: "qwen", Kind: "gguf", Sort: ""})
	if aerr != nil {
		t.Fatalf("search: %v", aerr.Message)
	}
	if len(hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(hits))
	}
	b, _ := json.Marshal(hits)
	for _, leak := range []string{"PROMPT-PADDING", "TEMPLATE-PADDING", "extra_gated_prompt", "chat_template"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("%q reached the panel's answer: %s", leak, b)
		}
	}
	// What IS carried: enough to choose without resolving 20 repositories first.
	h := hits[0]
	if h.Ref != "Qwen/Qwen2.5-Coder-7B-Instruct-GGUF" || h.Downloads != 256578 ||
		h.License != "apache-2.0" || h.Bytes != 7615616512 || h.ContextLength != 131072 {
		t.Errorf("hit = %+v", h)
	}
	if h.ModelRef != h.Ref {
		t.Errorf("model_ref = %q, want the Hugging Face repository %q", h.ModelRef, h.Ref)
	}
	if h.PreviewURL != "https://cdn-uploads.huggingface.co/model.png" {
		t.Errorf("preview_url = %q, want the published model-card thumbnail", h.PreviewURL)
	}
	if hits[1].PreviewURL != "" {
		t.Errorf("preview_url = %q for a card that publishes no thumbnail", hits[1].PreviewURL)
	}
	// All three ranking numbers ride on every row, whichever one the list was ordered by:
	// sorting by one and showing only that one leaves "why is this here" unanswerable.
	if h.Likes != 435 || h.Trending != 22 {
		t.Errorf("likes/trending = %d/%v, want 435/22", h.Likes, h.Trending)
	}
	if h.Gated {
		t.Error("an ungated repository is reported as gated")
	}
	// `gated` is a bool on one row and the string "auto" on the next — the same field, two
	// types, which is why the verdict goes through hfGated rather than a typed field.
	if !hits[1].Gated {
		t.Error(`gated:"auto" was not read as gated — the refusal would arrive nine minutes into a task instead`)
	}
	if hits[1].LicenseName != "flux-1-dev-non-commercial-license" {
		t.Errorf("license_name = %q; `license:\"other\"` alone tells nobody the terms", hits[1].LicenseName)
	}
	if hfLastQuery(q).Get("expand[]") == "" || !strings.Contains(strings.Join(hfLastQuery(q)["expand[]"], ","), "gated") {
		t.Errorf("no expand[]=gated in %v — without it a row carries neither gating nor licence", *q)
	}
}

// Where a hit came FROM, and when it first appeared (ADR 0072 decision 11).
//
// The link is composed by the CP and used by the panel as an href verbatim, so what has to be
// right is here: the two sources spell a page differently, and Civitai's needs the MODEL id —
// a number the panel never otherwise sees, because `ref` is the version's.
//
// Dates are also the explicit initial rankings: updated repositories on Hugging Face and new
// model arrivals on Civitai remain separate meanings in the API.
func TestSearchHitsCarryTheirPageAndPublicationDate(t *testing.T) {
	_, q := hfSearchStub(t, modelsourcetest.SearchBody)
	hits, aerr := searchHF(t.Context(), SearchReq{Q: "qwen", Kind: "gguf", Sort: ""})
	if aerr != nil {
		t.Fatalf("search: %v", aerr.Message)
	}
	// Asked for on the same read: without the expansion the field is simply absent, and the
	// panel would show a repository with no age (measured live 2026-09-11 that this is the
	// spelling that answers it).
	if !strings.Contains(strings.Join(hfLastQuery(q)["expand[]"], ","), "createdAt") {
		t.Errorf("createdAt was not expanded: %v", hfLastQuery(q)["expand[]"])
	}
	if hits[0].PublishedAt != "2024-09-18T09:12:03.000Z" {
		t.Errorf("published_at = %q, want the repository's createdAt", hits[0].PublishedAt)
	}
	// Both dates, and they are NOT the same one twice: created a year before it was last
	// touched is the shape that says "maintained".
	if hits[0].UpdatedAt != "2024-11-01T00:00:00.000Z" {
		t.Errorf("updated_at = %q, want lastModified", hits[0].UpdatedAt)
	}
	if hits[0].URL != HFBase+"/Qwen/Qwen2.5-Coder-7B-Instruct-GGUF" {
		t.Errorf("url = %q", hits[0].URL)
	}

	// Civitai: the MODEL id is in the path and the VERSION id in the query, because
	// `/models/<model>` alone opens on whatever version is newest today — not the one this row
	// would take in. Verified against the live site 2026-09-11: the composed form answers 200.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[
		  {"id":133005,"name":"Juggernaut XL","type":"Checkpoint","allowCommercialUse":["Image"],
		   "modelVersions":[{"id":1759168,"name":"Ragnarok","baseModel":"SDXL 1.0",
		                     "publishedAt":"2025-05-07T21:02:16.940Z",
		                     "images":[{"url":"javascript:alert(1)"},
							   {"url":"https://image.civitai.com/model.jpeg"}]}]}]}`))
	}))
	defer srv.Close()
	old := CivitaiBase
	CivitaiBase = srv.URL
	defer func() { CivitaiBase = old }()

	civ, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "checkpoint", Sort: ""})
	if aerr != nil || len(civ) != 1 {
		t.Fatalf("civitai search: %v %v", civ, aerr)
	}
	if civ[0].URL != srv.URL+"/models/133005?modelVersionId=1759168" {
		t.Errorf("url = %q, want the model page pointed at this version", civ[0].URL)
	}
	// 🔴 `publishedAt` is the PUBLICATION date and it used to ride as `updated_at`. Civitai
	// answers no `updatedAt` at all here (measured live 2026-09-11), so a row that carried it
	// as both would print one date twice, under two labels, one of them wrong.
	if civ[0].PublishedAt != "2025-05-07T21:02:16.940Z" {
		t.Errorf("published_at = %q, want the version's publishedAt", civ[0].PublishedAt)
	}
	if civ[0].UpdatedAt != "" {
		t.Errorf("updated_at = %q — Civitai published no such date, so the row must not claim one",
			civ[0].UpdatedAt)
	}
	if civ[0].PreviewURL != "https://image.civitai.com/model.jpeg" {
		t.Errorf("preview_url = %q, want the first safe HTTP(S) image", civ[0].PreviewURL)
	}
	if civ[0].Name != "Juggernaut XL" {
		t.Errorf("name = %q, want the model title without a version suffix", civ[0].Name)
	}
	if got := safeCivitaiPreviewURL("https://metadata.example.invalid/private.jpeg"); got != "" {
		t.Errorf("a non-Civitai preview origin was exposed: %q", got)
	}
	for _, unsafe := range []string{"javascript:alert(1)", "https://user:password@example.com/x.png"} {
		if got := safeHTTPURL(unsafe); got != "" {
			t.Errorf("unsafe HTTP thumbnail %q was exposed as %q", unsafe, got)
		}
	}
}

// A card draws its example in a 92x108 box, so the row must not hand it the original.
//
// Measured live 2026-09-15: the URL Civitai publishes carries `original=true`, and a page of
// twenty is ~40 MB — on a phone those loads fail, and a failed <img> is the broken-image glyph.
// The same rewrite is what makes a VIDEO example drawable at all: `anim=false` answers a still
// JPEG where the published URL is an .mp4 that no <img> can render.
func TestCivitaiPreviewsAreAskedForAtTheSizeTheyAreDrawn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[
		  {"id":133005,"name":"Juggernaut XL","type":"Checkpoint",
		   "modelVersions":[{"id":1759168,"baseModel":"SDXL 1.0",
		                     "images":[{"url":"https://image.civitai.com/xG1nkq/3e8b5992-14fa/original=true/142762236.mp4"}]}]}]}`))
	}))
	defer srv.Close()
	old := CivitaiBase
	CivitaiBase = srv.URL
	defer func() { CivitaiBase = old }()

	civ, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "checkpoint", Sort: ""})
	if aerr != nil || len(civ) != 1 {
		t.Fatalf("civitai search: %v %v", civ, aerr)
	}
	if want := "https://image.civitai.com/xG1nkq/3e8b5992-14fa/anim=false,width=1024/142762236.mp4"; civ[0].PreviewURL != want {
		t.Errorf("preview_url = %q, want the lightbox size %q", civ[0].PreviewURL, want)
	}
	if want := "https://image.civitai.com/xG1nkq/3e8b5992-14fa/anim=false,width=256/142762236.mp4"; civ[0].ThumbURL != want {
		t.Errorf("thumb_url = %q, want the card size %q", civ[0].ThumbURL, want)
	}

	// A URL that carries no transform segment gets one inserted before the filename; a shape
	// flatter than the CDN's own layout is left alone rather than guessed at.
	if got, want := civitaiImageVariant("https://image.civitai.com/xG1nkq/3e8b5992-14fa/1.jpeg", civitaiThumbTransform),
		"https://image.civitai.com/xG1nkq/3e8b5992-14fa/anim=false,width=256/1.jpeg"; got != want {
		t.Errorf("variant of a transformless URL = %q, want %q", got, want)
	}
	if got := civitaiImageVariant("https://image.civitai.com/model.jpeg", civitaiThumbTransform); got != "https://image.civitai.com/model.jpeg" {
		t.Errorf("variant of an unrecognised shape = %q, want it untouched", got)
	}
}

// A model with no id still gets a page: the version-only form Civitai resolves, which is what
// the licence link has always used. Nothing measured answers that, but the id is upstream's to
// omit and a row whose link is `/models/0?…` is worse than one that is a little less precise.
func TestCivitaiModelURLFallsBackToTheVersion(t *testing.T) {
	if got := civitaiModelURL("https://civitai.example", 0, 501240); got != "https://civitai.example/models/?modelVersionId=501240" {
		t.Errorf("url with no model id = %q", got)
	}
	if got := civitaiModelURL("https://civitai.example", 4201, 501240); got != "https://civitai.example/models/4201?modelVersionId=501240" {
		t.Errorf("url = %q", got)
	}
}

// The filter is per ROLE, for the same reason the file picker has one: a repository this engine
// cannot load is a dead end that `resolve` refuses a moment later.
func TestSearchFiltersByWhatTheEngineCanLoad(t *testing.T) {
	_, q := hfSearchStub(t, `[]`)
	if _, aerr := searchHF(t.Context(), SearchReq{Q: "qwen", Kind: "gguf", Sort: ""}); aerr != nil {
		t.Fatalf("gguf: %v", aerr.Message)
	}
	// One lane for the llm role: `gguf` is a library tag every quantised repository carries, so
	// there is no second shape to reach for here.
	if len(*q) != 1 || hfLastQuery(q).Get("filter") != "gguf" || hfLastQuery(q).Get("pipeline_tag") != "" {
		t.Errorf("llm search asked %v, want one lane with filter=gguf", *q)
	}
	if hfLastQuery(q).Get("sort") != "lastModified" || hfLastQuery(q).Get("direction") != "-1" {
		t.Errorf("initial Hugging Face browse is not ordered by updated descending: %v", *q)
	}
	*q = nil
	if _, aerr := searchHF(t.Context(), SearchReq{Q: "sdxl", Kind: "checkpoint", Sort: ""}); aerr != nil {
		t.Fatalf("checkpoint: %v", aerr.Message)
	}
	// 🔴 Two lanes, and NEITHER is optional. Hugging Face has no OR, `pipeline_tag=text-to-image`
	// is a diffusers-era tag that a repository of loose safetensors does not carry, and
	// `diffusion-single-file` is not on stock SDXL. Measured 2026-09-15: with the pipeline tag
	// alone, `Comfy-Org/Krea-2` and `circlestone-labs/Anima` are absent from their own searches
	// while the gated `krea/Krea-2-*` rows are offered in their place.
	if len(*q) != 2 {
		t.Fatalf("image search asked %d times, want both lanes: %v", len(*q), *q)
	}
	if !modelsourcetest.AskedFor(q, "pipeline_tag", "text-to-image") {
		t.Errorf("no lane asked for the diffusers pipeline tag: %v", *q)
	}
	if !modelsourcetest.AskedFor(q, "filter", "diffusion-single-file") {
		t.Errorf("no lane reaches ComfyUI-packaged repositories: %v", *q)
	}
	// The chat engine's search must not ask for `gguf` on the image role: the expansion exists
	// to fill the window field, which sd-server has no use for.
	if strings.Contains(strings.Join(hfLastQuery(q)["expand[]"], ","), "gguf") {
		t.Errorf("the image search expanded gguf: %v", hfLastQuery(q)["expand[]"])
	}
}

// 🔴 A Civitai hit carries the VERSION id. The model id is what is in the page's URL, and an
// ingest given that number resolves the wrong thing or nothing at all.
func TestCivitaiSearchCarriesTheVersionIdNotTheModelId(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("types"); got != "Checkpoint" {
			t.Errorf("types = %q, want Checkpoint", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[
		  {"id":133005,"name":"Juggernaut XL","type":"Checkpoint",
		   "stats":{"downloadCount":1632949,"thumbsUpCount":36215},
		   "allowCommercialUse":["Image"],
		   "modelVersions":[{"id":1759168,"name":"Ragnarok","baseModel":"SDXL 1.0",
		                     "publishedAt":"2025-05-07T21:02:16.940Z"}]},
		  {"id":9,"name":"No published version","type":"Checkpoint","modelVersions":[]}]}`))
	}))
	defer srv.Close()
	old := CivitaiBase
	CivitaiBase = srv.URL
	defer func() { CivitaiBase = old }()

	hits, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "checkpoint", Sort: ""})
	if aerr != nil {
		t.Fatalf("search: %v", aerr.Message)
	}
	// The second item has nothing behind it: a model page with no published version is a dead
	// end, and this list exists to show none.
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1 (the version-less model must not be offered)", len(hits))
	}
	if hits[0].Ref != "1759168" {
		t.Errorf("ref = %q, want the version id 1759168 (133005 is the MODEL id)", hits[0].Ref)
	}
	if hits[0].ModelRef != "133005" {
		t.Errorf("model_ref = %q, want the model id 133005", hits[0].ModelRef)
	}
	if hits[0].BaseModel != "SDXL 1.0" || hits[0].Downloads != 1632949 {
		t.Errorf("hit = %+v", hits[0])
	}
	// Civitai is not asked for GGUFs at all: it hosts image models, and llama.cpp can load none
	// of them.
	if _, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "gguf", Sort: ""}); aerr == nil || aerr.Status != http.StatusBadRequest {
		t.Errorf("civitai for the llm role = %v, want a 400 refusal", aerr)
	}
}

// serviceUnavailableThenOK answers 503 for the first `fails` requests and 200 (with `body`)
// after that, and counts how many requests it saw.
func serviceUnavailableThenOK(t *testing.T, fails int, body string) (*httptest.Server, *int) {
	t.Helper()
	requests := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests <= fails {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, &requests
}

// 🔴 Measured on af-sandbox (2026-09-14): Civitai's search endpoint answers 503 under load and
// clears within a second, which used to fail the whole search on the FIRST bad tick — an
// operator's only recourse was to press search again by hand. searchGetJSON now retries a
// 503 in place; this is the positive control that the retry actually fires and the eventual
// success is still returned, not swallowed as an error. Deliberately NOT on getJSON
// (see its comment) — that one backs the VAE scan's own per-batch budget, and multiplying every
// probe by three would blow it silently.
func TestCivitaiSearchRetries503ThenSucceeds(t *testing.T) {
	s, requests := serviceUnavailableThenOK(t, 2, `{"items":[]}`)
	defer s.Close()
	old := CivitaiBase
	CivitaiBase = s.URL
	defer func() { CivitaiBase = old }()

	hits, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "checkpoint", Sort: ""})
	if aerr != nil {
		t.Fatalf("search: %v", aerr.Message)
	}
	if len(hits) != 0 {
		t.Fatalf("hits = %+v, want none from an empty page", hits)
	}
	if *requests != 3 {
		t.Errorf("requests = %d, want 3 (2 failures + the retry that succeeded)", *requests)
	}
}

// A 503 that never clears must still surface as an error to the panel (the "取り込み元が想定外
// の応答を返しました" banner) rather than retrying forever or reporting nothing.
func TestCivitaiSearchGivesUpAfterExhaustingRetries(t *testing.T) {
	s, requests := serviceUnavailableThenOK(t, 99, "")
	defer s.Close()
	old := CivitaiBase
	CivitaiBase = s.URL
	defer func() { CivitaiBase = old }()

	_, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "checkpoint", Sort: ""})
	if aerr == nil {
		t.Fatal("search of a permanently-503 host returned no error")
	}
	if aerr.Status != http.StatusBadGateway || !strings.Contains(aerr.Message, "503") {
		t.Errorf("error = %+v, want a 502 mentioning the upstream's 503", aerr)
	}
	if *requests != searchGetJSONRetries {
		t.Errorf("requests = %d, want exactly %d (bounded retry, not unbounded)", *requests, searchGetJSONRetries)
	}
}

// 401/403 mean the asset needs an account NOW, not "ask again in a second" — retrying would
// only make a login wall look like flakiness.
func TestCivitaiSearchDoesNotRetryAuthRefusals(t *testing.T) {
	requests := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer s.Close()
	old := CivitaiBase
	CivitaiBase = s.URL
	defer func() { CivitaiBase = old }()

	_, aerr := searchCivitai(t.Context(), SearchReq{Q: "juggernaut", Kind: "checkpoint", Sort: ""})
	if aerr == nil || aerr.Code != codeForbidden {
		t.Fatalf("error = %+v, want codeForbidden", aerr)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want exactly 1 (a 401 is not retried)", requests)
	}
}

// The civitai-red tab is the only place `nsfw=true` is ever sent, and the only place
// CivitaiRedBase is ever the host — see SearchCivitaiPage. Measured 2026-09-14
// against the live API: neither host returns an NSFW-flagged model without the parameter, so
// this is load-bearing, not a nicety. nsfwLevel rides on every hit regardless of tab.
func TestCivitaiRedSearchSetsNsfwAndUsesTheRedHost(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[
		  {"id":827184,"name":"WAI-illustrious-SDXL","type":"Checkpoint","nsfwLevel":60,
		   "stats":{"downloadCount":1511569,"thumbsUpCount":85086},
		   "allowCommercialUse":["Image"],
		   "modelVersions":[{"id":2883731,"name":"v17.0","baseModel":"Illustrious",
		                     "publishedAt":"2026-04-23T13:02:02.382Z"}]}]}`))
	}))
	defer srv.Close()
	oldRed := CivitaiRedBase
	CivitaiRedBase = srv.URL
	defer func() { CivitaiRedBase = oldRed }()
	// The plain host must not be reachable from this path — a fallback to it would defeat the
	// point of choosing the tab.
	oldPlain := CivitaiBase
	CivitaiBase = "https://civitai.example.invalid"
	defer func() { CivitaiBase = oldPlain }()

	hits, aerr := searchCivitaiRed(t.Context(), SearchReq{Q: "wai", Kind: "checkpoint", Sort: ""})
	if aerr != nil {
		t.Fatalf("civitai-red search: %v", aerr.Message)
	}
	if got.Get("nsfw") != "true" {
		t.Errorf("query = %v, want nsfw=true", got)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	if hits[0].NsfwLevel != 60 {
		t.Errorf("nsfw_level = %d, want 60", hits[0].NsfwLevel)
	}
	if hits[0].URL != srv.URL+"/models/827184?modelVersionId=2883731" {
		t.Errorf("url = %q, want the version page on the RED host", hits[0].URL)
	}
}

// Non-commercial is on screen BEFORE the acceptance, which is decision 10's rule. Civitai has
// no licence field in Hugging Face's sense, so the one thing it does say about terms is the
// empty `allowCommercialUse`.
//
// 🔴 It rides as a RESTRICTION CODE now, not as a synthesised licence name. The panel drew both
// and they said the same thing, which on a real render was two tags on one card — and the code
// is the one with a word in the locale catalogue. What must not change is that the fact reaches
// the card at all, which is what this test pins.
func TestCivitaiSearchMarksNonCommercial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"id":2,"name":"X","allowCommercialUse":[],
		  "modelVersions":[{"id":5,"baseModel":"SDXL 1.0"}]}]}`))
	}))
	defer srv.Close()
	old := CivitaiBase
	CivitaiBase = srv.URL
	defer func() { CivitaiBase = old }()

	hits, aerr := searchCivitai(t.Context(), SearchReq{Q: "x", Kind: "checkpoint", Sort: ""})
	if aerr != nil || len(hits) != 1 {
		t.Fatalf("search: %v %v", hits, aerr)
	}
	if !hasCode(hits[0].Restrictions, restrictNonCommercial) {
		t.Errorf("restrictions = %v, want the non-commercial mark", hits[0].Restrictions)
	}
	// And not twice: the licence name is left as the source gave it (nothing), because a
	// synthesised one would be a second tag saying what the code above already says.
	if hits[0].LicenseName != "" {
		t.Errorf("license_name = %q — the restriction code is where this fact lives now", hits[0].LicenseName)
	}
}

// The rankings are mapped per upstream, never passed through, and a query with no words in it
// is the point of them.
func TestSearchRanksWithoutAQuery(t *testing.T) {
	_, q := hfSearchStub(t, `[]`)
	for _, tc := range []struct{ sort, want string }{
		{"", "lastModified"},
		{sortUpdated, "lastModified"},
		{sortDownloads, "downloads"},
		{sortTrending, "trendingScore"},
		{sortLikes, "likes"},
	} {
		if _, aerr := searchHF(t.Context(), SearchReq{Q: "", Kind: "gguf", Sort: tc.sort}); aerr != nil {
			t.Fatalf("%q: %v", tc.sort, aerr.Message)
		}
		if hfLastQuery(q).Get("sort") != tc.want {
			t.Errorf("sort %q asked for %q, want %q", tc.sort, hfLastQuery(q).Get("sort"), tc.want)
		}
		// 🔴 No `search=` at all. An empty one is not the same as none on this API, and a
		// ranking is what the caller asked for.
		if _, ok := hfLastQuery(q)["search"]; ok {
			t.Errorf("a wordless ranking still sent search=%q", hfLastQuery(q).Get("search"))
		}
	}
	if _, aerr := searchHF(t.Context(), SearchReq{Q: "", Kind: "gguf", Sort: "newest"}); aerr == nil {
		t.Error("an unknown ranking was passed to the upstream, which ignores it silently")
	}
}

// Civitai has no trending score, so trending is "most downloaded THIS MONTH" — measured to be
// a genuinely different list from the all-time one.
func TestCivitaiRankingUsesThePeriodForTrending(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	old := CivitaiBase
	CivitaiBase = srv.URL
	defer func() { CivitaiBase = old }()

	if _, aerr := searchCivitai(t.Context(), SearchReq{Q: "", Kind: "checkpoint", Sort: sortTrending}); aerr != nil {
		t.Fatalf("trending: %v", aerr.Message)
	}
	if got.Get("sort") != "Most Downloaded" || got.Get("period") != "Month" {
		t.Errorf("trending asked %v, want sort=Most Downloaded&period=Month", got)
	}
	if _, aerr := searchCivitai(t.Context(), SearchReq{Q: "", Kind: "checkpoint", Sort: sortLikes}); aerr != nil {
		t.Fatalf("likes: %v", aerr.Message)
	}
	if got.Get("sort") != "Highest Rated" || got.Get("period") != "" {
		t.Errorf("likes asked %v, want sort=Highest Rated with no period", got)
	}
	// 🔴 Not passed through: this API answers 400 to a sort it does not know (measured).
	if _, aerr := searchCivitai(t.Context(), SearchReq{Q: "", Kind: "checkpoint", Sort: sortNewest}); aerr != nil {
		t.Errorf("new arrivals: %v", aerr)
	}
	if got.Get("sort") != "Newest" || got.Get("period") != "" {
		t.Errorf("new arrivals asked %v, want sort=Newest with no period", got)
	}
	if _, aerr := searchCivitai(t.Context(), SearchReq{Q: "", Kind: "checkpoint", Sort: sortUpdated}); aerr == nil {
		t.Error("Hugging Face's updated ranking reached Civitai")
	}
}

// Pagination passes only the opaque token back to the fixed upstream endpoint. In particular,
// Hugging Face's Link URL is not followed: accepting an arbitrary next URL here would turn the
// admin route into an SSRF primitive.
func TestSearchPaginationUsesOpaqueBoundedCursors(t *testing.T) {
	var got []url.Values
	requests := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		got = append(got, r.URL.Query())
		w.Header().Set("Link", "<"+srv.URL+"/api/models?cursor=next%3D%3D>; rel=\"next\"")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	old := HFBase
	HFBase = srv.URL
	t.Cleanup(func() { HFBase = old })

	// 🔴 One cursor per LANE, joined. The image kind asks twice and the two upstream cursors are
	// unrelated tokens, so a single one could only ever page one half of the union — the other
	// would restart from the top on every page and repeat rows the operator already scrolled
	// past. Each lane also asks for its own share of the page (searchLimit / lanes), which
	// is what lets its own next-cursor point exactly past what was shown.
	_, next, aerr := SearchHFPage(t.Context(), SearchReq{
		Q: "flux", Kind: "checkpoint", Sort: sortUpdated,
	})
	if aerr != nil {
		t.Fatalf("HF page: %v", aerr.Message)
	}
	if len(got) != 2 || next != "next==~next==" {
		t.Errorf("first page asked %d times and answered cursor %q, want 2 and next==~next==", len(got), next)
	}
	if lim := got[0].Get("limit"); lim != strconv.Itoa(searchLimit/2) {
		t.Errorf("lane limit = %q, want the page split between the lanes", lim)
	}
	got = nil
	if _, _, aerr = SearchHFPage(t.Context(), SearchReq{
		Q: "flux", Kind: "checkpoint", Sort: sortUpdated, Cursor: next,
	}); aerr != nil {
		t.Fatalf("HF page 2: %v", aerr.Message)
	}
	if len(got) != 2 || got[0].Get("cursor") != "next==" || got[1].Get("cursor") != "next==" {
		t.Errorf("page 2 asked %v, want each lane to carry its own token back", got)
	}
	// A lane that answered no next-cursor has run out, and its empty slot keeps the position so
	// the OTHER lane's token still lands in the right request. Asking it again from the top is
	// what would repeat rows.
	got = nil
	if _, _, aerr = SearchHFPage(t.Context(), SearchReq{
		Q: "flux", Kind: "checkpoint", Sort: sortUpdated, Cursor: "~still==",
	}); aerr != nil {
		t.Fatalf("HF page 3: %v", aerr.Message)
	}
	if len(got) != 1 || got[0].Get("cursor") != "still==" ||
		got[0].Get("filter") != "diffusion-single-file" {
		t.Errorf("an exhausted lane was asked again: %v", got)
	}

	h := http.Header{}
	h.Set("Link", `<https://metadata.example.invalid/api/models?cursor=secret>; rel="next"`)
	if cursor := hfNextCursor(h); cursor != "" {
		t.Errorf("a different origin supplied next cursor %q", cursor)
	}

	before := requests
	if _, _, aerr := SearchHFPage(t.Context(), SearchReq{
		Kind: "checkpoint", Cursor: "bad\ncursor",
	}); aerr == nil || aerr.Status != http.StatusBadRequest {
		t.Errorf("control-character cursor = %v, want 400", aerr)
	}
	if requests != before {
		t.Error("an invalid cursor reached the upstream")
	}
	if cursorValid(strings.Repeat("x", cursorMax+1)) {
		t.Error("an unbounded cursor was accepted")
	}
}

func TestCivitaiPaginationUsesMetadataCursor(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write([]byte(`{"items":[],"metadata":{"nextCursor":"2026-09-13 14:37:43.239|2935601"}}`))
	}))
	t.Cleanup(srv.Close)
	old := CivitaiBase
	CivitaiBase = srv.URL
	t.Cleanup(func() { CivitaiBase = old })

	_, next, aerr := SearchCivitaiPage(t.Context(), SearchReq{
		Kind: "checkpoint", Sort: sortNewest, Cursor: "2026-09-12 10:00:00|10",
	}, false)
	if aerr != nil {
		t.Fatalf("Civitai page: %v", aerr.Message)
	}
	if got.Get("cursor") != "2026-09-12 10:00:00|10" || next != "2026-09-13 14:37:43.239|2935601" {
		t.Errorf("cursor request/answer = %q/%q", got.Get("cursor"), next)
	}
}

// 🔴 `trendingScore` is a SCORE and it comes back fractional. Measured 2026-09-10 on a live
// search for "WAI": two rows of twenty answered 0.1 and 0.7000000000000001, an int64 field made
// encoding/json refuse the WHOLE array, and the panel said "unreadable answer from
// huggingface.co" with no results — for a search that had worked the day before, because the
// popular GGUF rows the earlier probes hit all happened to score whole numbers.
func TestSearchSurvivesAFractionalTrendingScore(t *testing.T) {
	hfSearchStub(t, `[
	  {"id":"John6666/wai-nsfw-illustrious-sdxl-v150-sdxl","downloads":2862,"likes":23,
	   "trendingScore":0.1,"gated":false,"cardData":{"license":"other","license_name":"faipl-1.0-sd"}},
	  {"id":"John6666/wai-nsfw-illustrious-v80-sdxl","downloads":1884,"likes":57,
	   "trendingScore":0.7000000000000001,"gated":false,"cardData":{"license":"other"}},
	  {"id":"martineux/waiIllustriousSDXL_v160","downloads":3134,"likes":5,"trendingScore":1,
	   "gated":false,"cardData":null}]`)

	hits, aerr := searchHF(t.Context(), SearchReq{Q: "WAI", Kind: "checkpoint", Sort: sortDownloads})
	if aerr != nil {
		t.Fatalf("a fractional score lost the whole page: %s", aerr.Message)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d, want 3", len(hits))
	}
	// By ref rather than by position: the image kind's two lanes are merged into one ranking, so
	// where a row lands is the ORDER's business and this test is about the decode.
	byRef := map[string]SearchHit{}
	for _, h := range hits {
		byRef[h.Ref] = h
	}
	// Compared through float64 so this test still COMPILES if the field is put back to an
	// integer — then it fails on the line above with the message the panel showed, which is the
	// failure worth keeping, rather than refusing to build.
	if float64(byRef["John6666/wai-nsfw-illustrious-sdxl-v150-sdxl"].Trending) != 0.1 ||
		float64(byRef["John6666/wai-nsfw-illustrious-v80-sdxl"].Trending) != 0.7000000000000001 {
		t.Errorf("scores = %v / %v, want them carried as they came",
			byRef["John6666/wai-nsfw-illustrious-sdxl-v150-sdxl"].Trending,
			byRef["John6666/wai-nsfw-illustrious-v80-sdxl"].Trending)
	}
	// A null cardData is the other shape in that same answer, and it must not take the row with
	// it: the licence is simply unknown there.
	if row, ok := byRef["martineux/waiIllustriousSDXL_v160"]; !ok || row.License != "" {
		t.Errorf("row with cardData:null = %+v (present=%v)", row, ok)
	}
	// 🔴 The same repository answered by both lanes is ONE row. Without the dedupe every
	// repository carrying both tags would be drawn twice, which is what this stub — one body for
	// every query — would produce.
	if len(byRef) != len(hits) {
		t.Errorf("hits = %d rows for %d repositories: a lane's answer was drawn twice", len(hits), len(byRef))
	}
}

// The next shape upstream changes will look EXACTLY like the one above from the panel — the
// sentence "unreadable answer from huggingface.co" is the same whatever field moved. The
// decoder's own complaint names it, so it goes to the log: without it the fractional score
// above had to be found by re-fetching the API by hand.
func TestUnreadableAnswerLogsWhichFieldItWas(t *testing.T) {
	hfSearchStub(t, `[{"id":"Qwen/Qwen2.5-Coder-7B-Instruct-GGUF","downloads":"many"}]`)

	var logged bytes.Buffer
	defer captureLog(&logged)()

	hits, aerr := searchHF(t.Context(), SearchReq{Q: "qwen", Kind: "gguf", Sort: sortDownloads})
	if aerr == nil {
		t.Fatalf("a string where a count belongs was accepted: %+v", hits)
	}
	// What reaches the administrator stays the host and nothing else: a decoder's complaint is
	// not something anybody can act on from the panel.
	if !strings.HasPrefix(aerr.Message, "unreadable answer from ") || strings.Contains(aerr.Message, "unmarshal") {
		t.Errorf("panel message = %q, want the host-only sentence", aerr.Message)
	}
	line := logged.String()
	// Go 1.27 names the field by its path in the answer (".0.downloads"), no longer by the
	// Go struct type, so the type name is not a requirement here.
	for _, want := range []string{".downloads", "/api/models"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q does not say %q — the field has to be findable from it", line, want)
		}
	}
}

// Filtering a browse by FAMILY (the answer to "show me what this engine can load, of this
// architecture" without typing a repository name).
//
// 🔴 The deployment's word is translated per upstream and never passed through. Both APIs answer
// a name they do not know with an EMPTY LIST and no error — measured 2026-09-15, `baseModels=SD
// 3.5` and `baseModels=Z-Image` both answer zero — so a pass-through would turn one typo into
// "this family has no models", which reads as an answer.
func TestSearchFiltersByFamilyInEachUpstreamsOwnWords(t *testing.T) {
	_, q := hfSearchStub(t, `[]`)
	if _, aerr := searchHF(t.Context(), SearchReq{Kind: "checkpoint", Family: "anima"}); aerr != nil {
		t.Fatalf("hf: %v", aerr.Message)
	}
	// ONE lane, not the kind's two: `base_model:` already implies an image repository, and
	// Hugging Face ANDs its filters so two bases would answer models derived from both.
	if len(*q) != 1 || !modelsourcetest.AskedFor(q, "filter", "base_model:circlestone-labs/Anima") {
		t.Errorf("hf family filter asked %v, want one lane on the family's base repository", *q)
	}
	*q = nil
	if _, aerr := searchHF(t.Context(), SearchReq{Kind: "checkpoint", Family: "anima", Lora: true}); aerr != nil {
		t.Fatalf("hf lora: %v", aerr.Message)
	}
	if !modelsourcetest.AskedFor(q, "filter", "lora") || !modelsourcetest.AskedFor(q, "filter", "base_model:circlestone-labs/Anima") {
		t.Errorf("a family LoRA search asked %v, want both filters", *q)
	}

	var civ url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		civ = r.URL.Query()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	oldCiv := CivitaiBase
	CivitaiBase = srv.URL
	t.Cleanup(func() { CivitaiBase = oldCiv })

	if _, aerr := searchCivitai(t.Context(), SearchReq{Kind: "checkpoint", Family: "sdxl"}); aerr != nil {
		t.Fatalf("civitai: %v", aerr.Message)
	}
	// Repeated, because one family is published under several names — Civitai answers the union
	// (measured: `baseModels=Pony&baseModels=Illustrious` returns both).
	got := civ["baseModels"]
	if len(got) < 2 || !strings.Contains(strings.Join(got, ","), "Illustrious") {
		t.Errorf("civitai family filter asked baseModels=%v, want the family's published names", got)
	}
	for _, name := range got {
		if strings.Contains(name, "Pony V7") {
			t.Error("Pony V7 is AuraFlow, not SDXL — the SDXL graph cannot load it")
		}
	}
}

// 🔴 A source that cannot narrow by this family REFUSES. Measured 2026-09-15: Civitai publishes
// no `baseModel` string for sd35 or zimage, so an unfiltered list (wrong: it is not this family)
// and an empty one (wrong: it reads as "none exist") are both lies the panel would draw as an
// answer.
func TestSearchRefusesAFamilyAnUpstreamCannotNarrow(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	old := CivitaiBase
	CivitaiBase = srv.URL
	t.Cleanup(func() { CivitaiBase = old })

	_, aerr := searchCivitai(t.Context(), SearchReq{Kind: "checkpoint", Family: "zimage"})
	if aerr == nil || aerr.Status != http.StatusBadRequest {
		t.Fatalf("zimage on Civitai = %v, want 400", aerr)
	}
	if !strings.Contains(aerr.Message, "zimage") || !strings.Contains(aerr.Message, "name") {
		t.Errorf("refusal = %q, want it to name the family and say what to do instead", aerr.Message)
	}
	if asked != 0 {
		t.Error("the upstream was asked anyway, which spends a request to learn nothing")
	}
	// The positive control: the same source, a family it does publish.
	if _, aerr := searchCivitai(t.Context(), SearchReq{Kind: "checkpoint", Family: "anima"}); aerr != nil {
		t.Errorf("anima on Civitai = %v, want the filter to be applied", aerr.Message)
	}
}
