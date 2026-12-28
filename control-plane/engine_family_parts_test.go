package main

// Taking a SPLIT family in as one act (ADR 0072 decision 2, follow-up to the VAE remedy).
//
// The fault these cover is not a crash: it is three separate downloads, in an order nobody
// documents, ending in a row that is still marked — which is what taking Anima in actually cost
// before this existed.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// 🔴 A part is not a model, and since ADR 0085 decision 1 a REQUEST cannot claim otherwise: the
// role a file plays is the family's answer, not a field on the wire. What put encoders in the
// registered list beside the checkpoints — where they can never be enabled and help nothing — was
// a form that let somebody pick `--clip_l` and "new" in the same breath.
//
// So the claim is ignored rather than refused: the plan stages Anima's weights under the role its
// template reads, and the encoder it needs arrives as a part of that row.
func TestIngestIgnoresARoleTheRequestClaims(t *testing.T) {
	engineHFRepoStub(t, engineAnimaRepos())
	a, _, st, _ := enginePlanAPI(t)

	rec := httptest.NewRecorder()
	body := enginePressBody(t, a, "image", `{"kind":"checkpoint","base_model":"anima","file_flag":"--clip_l",
	  "license_accepted":true,"source":{"hf":{"repo":"circlestone-labs/Anima",
	  "file":"split_files/diffusion_models/anima-aesthetic-v1.1.safetensors"}}}`)
	r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest", strings.NewReader(body))
	r.SetPathValue("key", "image")
	a.PostIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
	if rec.Code != http.StatusOK {
		t.Fatalf("the press = %d (%s)", rec.Code, rec.Body.String())
	}
	jobs := engineJobsOf(t, st, "image")
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	var spec engineIngestRequest
	if err := json.Unmarshal([]byte(jobs[0].Spec), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.FileFlag != "--diffusion-model" {
		t.Errorf("the request's claimed role won: %q", spec.FileFlag)
	}
	if jobs[0].S3Key != "image/diffusion_models/anima-aesthetic-v1.1.safetensors" {
		t.Errorf("staged at %q — a name no UNETLoader lists", jobs[0].S3Key)
	}
	// And the encoder is promised as a PART of this row rather than becoming a row of its own.
	var flags []string
	for _, fu := range spec.PartsFollowUp {
		flags = append(flags, fu.Flag)
	}
	if len(flags) != 2 {
		t.Errorf("the family's parts = %v, want the encoder and the VAE", flags)
	}
}

// 🔴 The mistake an operator fell into by DEFAULT, and the one that made every Anima row on
// af-sandbox useless: the form offered "whole checkpoint" first, and a split family reads no
// unflagged file at all. The row then held a 4 GB file under a role no template looks at and
// reported all three parts missing — including the one it was holding.
//
// Nobody is asked any more. The family says which of its files the weights are, and the negative
// control below is what keeps that from becoming a rule about every family: sdxl IS one whole
// checkpoint and stays one.
func TestIngestStagesASplitFamilysWeightsWhereItsLoaderLooks(t *testing.T) {
	engineHFRepoStub(t, map[string][]string{
		"circlestone-labs/Anima": {"split_files/diffusion_models/anima-aesthetic-v1.1.safetensors",
			"split_files/text_encoders/qwen_3_06b_base.safetensors",
			"split_files/vae/qwen_image_vae.safetensors"},
		"stabilityai/sdxl": {"sd_xl_base_1.0.safetensors"},
	})
	a, _, st, _ := enginePlanAPI(t)

	post := func(repo, file string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		body := enginePressBody(t, a, "image", `{"kind":"checkpoint","license_accepted":true,
		  "source":{"hf":{"repo":"`+repo+`","file":"`+file+`"}}}`)
		r := httptest.NewRequest("POST", "/api/admin/engines/image/ingest", strings.NewReader(body))
		r.SetPathValue("key", "image")
		a.PostIngest(rec, r, engineadmin.IngestGrant{Ident: store.Identity{ID: "u1"}, Super: true})
		return rec.Code, rec.Body.String()
	}

	if code, body := post("circlestone-labs/Anima",
		"split_files/diffusion_models/anima-aesthetic-v1.1.safetensors"); code != http.StatusOK {
		t.Fatalf("taking anima in = %d (%s), want 200", code, body)
	}
	// 🔴 The negative control: sdxl is one whole checkpoint, its template reads the unflagged
	// slot, and taking one in must stay the ordinary act it has always been.
	if code, body := post("stabilityai/sdxl", "sd_xl_base_1.0.safetensors"); code != http.StatusOK {
		t.Fatalf("taking an sdxl checkpoint in = %d (%s), want 200", code, body)
	}
	want := map[string]string{
		"anima-aesthetic-v1.1": "image/diffusion_models/anima-aesthetic-v1.1.safetensors",
		"sd_xl_base_1.0":       "image/checkpoints/sd_xl_base_1.0.safetensors",
	}
	for _, j := range engineJobsOf(t, st, "image") {
		if key, ok := want[j.ModelID]; ok {
			if j.S3Key != key {
				t.Errorf("%s staged at %q, want %q", j.ModelID, j.S3Key, key)
			}
			delete(want, j.ModelID)
		}
	}
	if len(want) != 0 {
		t.Errorf("no job was written for %v", want)
	}
}
