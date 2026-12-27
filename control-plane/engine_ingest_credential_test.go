package main

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
)

// Only the hf and civitai resolvers mark a fetch as credentialed, and the marker reaches the
// fetch container as CREDENTIAL_FOR; a plain url sends it empty.
func TestEngineIngestCredentialMarkerReachesTheFetchTask(t *testing.T) {
	hf, aerr := engineResolveHFFile(context.Background(), engineIngestHF{}) // refused: no repo
	_ = hf
	if aerr == nil {
		t.Fatal("an empty hf source was accepted")
	}

	srv := hfStub(t)
	old := modelsource.HFBase
	modelsource.HFBase = srv.URL
	t.Cleanup(func() { modelsource.HFBase = old })
	got, aerr := engineResolveHFFile(context.Background(), engineIngestHF{Repo: "Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF",
		File: "qwen2.5-coder-1.5b-instruct-q4_k_m.gguf"})
	if aerr != nil {
		t.Fatalf("resolve hf: %v", aerr.message)
	}
	if got.CredentialFor != "hf" {
		t.Errorf("hf CredentialFor = %q", got.CredentialFor)
	}

	civitaiStub(t, 200)
	cv, aerr := engineResolveCivitaiVersion(context.Background(), engineIngestCivitai{VersionID: 128713})
	if aerr != nil {
		t.Fatalf("resolve civitai: %v", aerr.message)
	}
	if cv.CredentialFor != "civitai" {
		t.Errorf("civitai CredentialFor = %q", cv.CredentialFor)
	}

	fetchEnv := func(r engineResolved) map[string]string {
		t.Helper()
		api := &fakeIngestECS{}
		ing, _ := testIngester(t, api, nil)
		req := ingestReq()
		req.Resolved = r
		if _, aerr := ing.Start(t.Context(), req); aerr != nil {
			t.Fatalf("start: %v", aerr.Message)
		}
		env := map[string]string{}
		for _, c := range api.Run[0].Overrides.ContainerOverrides {
			if aws.ToString(c.Name) != "fetch" {
				continue
			}
			for _, kv := range c.Environment {
				env[aws.ToString(kv.Name)] = aws.ToString(kv.Value)
			}
		}
		return env
	}
	if e := fetchEnv(got); e["CREDENTIAL_FOR"] != "hf" {
		t.Errorf("hf fetch env = %v", e)
	}
	plain, _ := engineIngestResolve(context.Background(), engineIngestSource{URL: "https://example.com/m.gguf", SHA256: strings.Repeat("a", 64)})
	if e := fetchEnv(plain); e["CREDENTIAL_FOR"] != "" {
		t.Errorf("plain url fetch env = %v", e)
	}
}
