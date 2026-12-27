// Package modelsourcetest holds stand-ins for Hugging Face and Civitai, for the tests of
// internal/modelsource and of package main. The ones that redirect a base URL take a pointer to
// it, so this package does not import internal/modelsource and that package's own tests can use it.
package modelsourcetest

// model-id-lint:allow-file canned Hugging Face answers for tests; no product code imports this package

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// HuggingFace answers like Hugging Face does, including the two things that decide this design:
// a GATED repository still publishes its metadata, and the licence a non-commercial model
// carries is in `license_name` while `license` says "other" (measured 2026-09-09).
func HuggingFace(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "FLUX.1-dev"):
			w.Write([]byte(`{"sha":"commit-a","gated":"auto","cardData":{"license":"other",
				"license_name":"flux-1-dev-non-commercial-license"},
				"siblings":[{"rfilename":"flux1-dev.safetensors","size":23802932552,
				"lfs":{"sha256":"4610115bb0c89560703c892c59ac2742fa821e60ef5871b33493ba544683abd7"}}]}`))
		// The diffusers layout, measured 2026-09-09 on black-forest-labs/FLUX.1-dev: nine
		// .safetensors, of which only the top-level two are anything a person can take in. Five
		// are shards of two larger files; the rest are pipeline components in subdirectories.
		case strings.Contains(r.URL.Path, "FLUX-full"):
			w.Write([]byte(`{"gated":"auto","cardData":{"license":"other",
				"license_name":"flux-1-dev-non-commercial-license"},"siblings":[
				{"rfilename":"alt/model.safetensors","size":1000,"lfs":{"sha256":"7777777777777777777777777777777777777777777777777777777777777777"}},
				{"rfilename":"vae/diffusion_pytorch_model.safetensors","size":167666902,"lfs":{"sha256":"1111111111111111111111111111111111111111111111111111111111111111"}},
				{"rfilename":"transformer/diffusion_pytorch_model-00001-of-00003.safetensors","size":9982000000,"lfs":{"sha256":"2222222222222222222222222222222222222222222222222222222222222222"}},
				{"rfilename":"text_encoder_2/model-00001-of-00002.safetensors","size":4994000000,"lfs":{"sha256":"4444444444444444444444444444444444444444444444444444444444444444"}},
				{"rfilename":"text_encoder/model.safetensors","size":246144152,"lfs":{"sha256":"5555555555555555555555555555555555555555555555555555555555555555"}},
				{"rfilename":"flux1-dev.safetensors","size":23802932552,"lfs":{"sha256":"4610115bb0c89560703c892c59ac2742fa821e60ef5871b33493ba544683abd7"}},
				{"rfilename":"ae.safetensors","size":335304388,"lfs":{"sha256":"6666666666666666666666666666666666666666666666666666666666666666"}}]}`))
		// A real GGUF repository: several quantisations to choose between, files that are not
		// the model at all, and the context length Hugging Face parses out of the GGUF header
		// (`gguf.context_length`) and publishes on this very call — measured 2026-09-09 against
		// four repositories from three publishers.
		case strings.Contains(r.URL.Path, "Qwen2.5-Coder-0.5B"):
			w.Write([]byte(`{"sha":"commit-a","gated":false,"cardData":{"license":"apache-2.0"},
				"gguf":{"context_length":32768,"architecture":"qwen2"},
				"siblings":[
				{"rfilename":"README.md","size":9000},
				{"rfilename":"qwen2.5-coder-0.5b-instruct-q8_0.gguf","size":675710848,
				 "lfs":{"sha256":"e1a77721fa97d4120000000000000000000000000000000000000000000000ff"}},
				{"rfilename":"qwen2.5-coder-0.5b-instruct-q4_k_m.gguf","size":491400064,
				 "lfs":{"sha256":"1d9614638d18024d0fbb36575a15f1302a3adf044df10345688ec4f6e1c4ff32"}},
				{"rfilename":"unversioned.gguf","size":123},
				{"rfilename":"qwen2.5-coder-0.5b-instruct-q2_k.gguf","size":415182720,
				 "lfs":{"sha256":"f9bddf294ef15c800000000000000000000000000000000000000000000000aa"}}]}`))
		case strings.Contains(r.URL.Path, "Qwen2.5-Coder"):
			w.Write([]byte(`{"sha":"commit-a","gated":false,"cardData":{"license":"apache-2.0"},
				"siblings":[{"rfilename":"qwen2.5-coder-1.5b-instruct-q4_k_m.gguf","size":1117320768,
				"lfs":{"sha256":"cc324af070c2ecbfd324a30884d2f951a7ff756aba85cb811a6ec436933bb046"}}]}`))
		case strings.Contains(r.URL.Path, "no-checksum"):
			w.Write([]byte(`{"gated":false,"cardData":{"license":"mit"},
				"siblings":[{"rfilename":"plain.bin","size":10}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// Civitai points *base at a server that answers a model VERSION and the ranged GET on its
// download URL. The download answer is the caller's, because THAT is the split this API has: the
// metadata is 200 for everybody and the bytes are per uploader (ADR 0072 P2 欠落 5).
func Civitai(t *testing.T, base *string, download int) *httptest.Server {
	t.Helper()
	var self string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/download/") {
			// A HEAD here would download nothing, but Civitai's real download URL redirects to
			// an R2 presigned URL signed for GET only — a HEAD there is always 403. The probe
			// must use GET, and must range it so this stub (and the real CDN) need not send
			// gigabytes to answer a status line.
			if r.Method != http.MethodGet {
				t.Errorf("the probe used %s, want a ranged GET", r.Method)
			}
			if r.Header.Get("Range") == "" {
				t.Error("the probe GET carried no Range header — it would download the whole asset")
			}
			w.WriteHeader(download)
			return
		}
		// `name` and `images` ride on this same document (measured live 2026-09-18) and are what
		// the catalogue row's title and example image are taken from (ADR 0088).
		w.Write([]byte(`{"baseModel":"SD 1.5","name":"v8","model":{"name":"DreamShaper","type":"Checkpoint"},
			"images":[{"url":"https://image.civitai.com/xG1nkq/3e8b/original=true/1.jpeg"}],
			"files":[{"name":"config.json","sizeKB":1.5,"type":"Config","downloadUrl":"` + self + `/c"},
			{"name":"dreamshaper_8.safetensors","sizeKB":2082642.474609375,"type":"Model",
			 "downloadUrl":"` + self + `/api/download/models/128713",
			 "hashes":{"SHA256":"879DB523C30D3B9017143D56705015E15A2CB5628762C11D086FED9538ABD7FD"}}]}`))
	}))
	self = s.URL
	t.Cleanup(s.Close)
	old := *base
	*base = s.URL
	t.Cleanup(func() { *base = old })
	return s
}

// HFSearch points *base at a server that answers /api/models the way Hugging Face does and
// records EVERY query it was asked, so a test can assert the filters as well as the answer.
//
// 🔴 Every query, not the last one: the image kind asks twice (searchFilters — the
// pipeline tag cannot reach a ComfyUI-packaged repository and the library tag cannot reach
// stock SDXL), and a recorder that keeps only the last would quietly test half of that.
func HFSearch(t *testing.T, base *string, body string) (*httptest.Server, *[]url.Values) {
	t.Helper()
	var got []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := *base
	*base = srv.URL
	t.Cleanup(func() { *base = old })
	return srv, &got
}

// AskedFor answers whether ANY lane sent this key=value, which is what "the search asked for
// X" means once a kind can ask more than once.
func AskedFor(qs *[]url.Values, key, value string) bool {
	for _, q := range *qs {
		for _, got := range q[key] {
			if got == value {
				return true
			}
		}
	}
	return false
}

// SearchBody is a page of two hits, one plain and one gated.
const SearchBody = `[
  {"id":"Qwen/Qwen2.5-Coder-7B-Instruct-GGUF","downloads":256578,"likes":435,"trendingScore":22,
   "gated":false,"lastModified":"2024-11-01T00:00:00.000Z","createdAt":"2024-09-18T09:12:03.000Z",
   "cardData":{"license":"apache-2.0","thumbnail":"https://cdn-uploads.huggingface.co/model.png",
               "extra_gated_prompt":"PROMPT-PADDING-PROMPT-PADDING"},
   "gguf":{"total":7615616512,"context_length":131072,
           "chat_template":"TEMPLATE-PADDING-TEMPLATE-PADDING"}},
  {"id":"black-forest-labs/FLUX.1-dev","downloads":790579,"likes":14538,
   "trendingScore":0.7000000000000001,
   "gated":"auto","lastModified":"2025-06-27T16:22:19.000Z","createdAt":"2024-07-31T15:04:01.000Z",
   "cardData":{"license":"other","license_name":"flux-1-dev-non-commercial-license"}}
]`
