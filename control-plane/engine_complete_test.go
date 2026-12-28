package main

// The row as the subject, through the panel's routes (ADR 0085 decision 3). The planner's own table is
// pinned in internal/engineadmin/complete_test.go.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// ledgerOf builds a ledger from a bucket listing alone, which is every case below except the ones
// that are about a declaration.
func ledgerOf(keys ...string) *engineadmin.Ledger {
	objects := make([]modelstore.Object, 0, len(keys))
	for _, key := range keys {
		objects = append(objects, modelstore.Object{Key: key, Bytes: 1_000})
	}
	return engineadmin.LedgerJoin("image", objects, nil, nil)
}

func planActions(t *testing.T, m store.EngineModel, l *engineadmin.Ledger, b engineadmin.CompleteBody) map[string]engineadmin.CompleteFile {
	t.Helper()
	steps, aerr := engineadmin.CompletePlan(t.Context(), "image", "comfy", true, m, l, b)
	if aerr != nil {
		t.Fatalf("plan refused: %v", aerr.Message)
	}
	out := map[string]engineadmin.CompleteFile{}
	for _, s := range steps {
		out[s.Wire.Flag] = s.Wire
	}
	return out
}

// A pick on a slot the row already fills is the swap, and it is refused without `replace` —
// with the act that gets past it on the refusal (ADR 0085 decision 5).
func TestCompleteRefusesToTakeAFilledSlotWithoutReplace(t *testing.T) {
	m := store.EngineModel{Role: "image", ID: "krea2", Kind: "checkpoint", BaseModel: "krea2",
		Files: []store.EngineModelFile{
			{Flag: "--diffusion-model", S3Key: "image/diffusion_models/krea2_raw.safetensors"},
			{Flag: "--clip_l", S3Key: "image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors"},
			{Flag: "--vae", S3Key: "image/vae/qwen_image_vae.safetensors"},
		}}
	l := ledgerOf("image/diffusion_models/krea2_raw.safetensors",
		"image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors",
		"image/vae/qwen_image_vae.safetensors", "image/vae/ae.safetensors")
	body := engineadmin.CompleteBody{Choices: map[string]string{"--vae": "image/vae/ae.safetensors"}}
	_, aerr := engineadmin.CompletePlan(t.Context(), "image", "comfy", true, m, l, body)
	if aerr == nil || aerr.Status != http.StatusConflict {
		t.Fatalf("swapping a filled slot = %v, want 409", aerr)
	}
	if aerr.Code != errCodeEngineSlotFilled || aerr.Next == nil || aerr.Next.Act != "replace" ||
		aerr.Holder == nil || aerr.Holder.ID != "krea2" {
		t.Fatalf("the refusal carries %+v / %+v, want the row and the act that gets past it",
			aerr.Holder, aerr.Next)
	}
	body.Replace = true
	files := planActions(t, m, l, body)
	if got := files["--vae"]; got.Action != engineadmin.CompleteActDeclare || got.Key != "image/vae/ae.safetensors" {
		t.Fatalf("the swap = %+v", got)
	}
}

// End to end through the route: the row gains what the bucket holds, and pressing again is a
// no-op rather than a second set of files.
func TestCompleteRouteAttachesWhatIsAlreadyHereAndThenSaysNone(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/diffusion_models/anima_v1.safetensors", 4_180_000_000)
	h.put("image/text_encoders/qwen_3_06b_base.safetensors", 1_190_000_000)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	h.row(t, store.EngineModel{ID: "anima_v1", Kind: "checkpoint", BaseModel: "anima",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/anima_v1.safetensors"}}})

	rec := h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/anima_v1/complete",
		`{}`, map[string]string{"id": "anima_v1"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"action":"attached"`) {
		t.Fatalf("complete = %d %s, want the parts declared and nothing downloaded", rec.Code, rec.Body.String())
	}
	if len(h.ecs.Run) != 0 {
		t.Errorf("%d tasks were started for bytes this deployment already holds", len(h.ecs.Run))
	}
	m, _ := engineadmin.CatalogModel(t.Context(), h.e, "anima_v1")
	if len(engineMissingFileFlags("comfy", m)) != 0 {
		t.Errorf("the row is still refused by the files guard: %+v", m.Files)
	}
	again := h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/anima_v1/complete",
		`{}`, map[string]string{"id": "anima_v1"})
	if !strings.Contains(again.Body.String(), `"action":"none"`) {
		t.Errorf("a second press = %s, want nothing to do", again.Body.String())
	}
}

// flux1 on a deployment that holds only the row's own weights: `check` prices all three parts as
// downloads from the repositories the table names, and one press starts all three.
func TestCompleteTakesFlux1PartsInWithOnePress(t *testing.T) {
	engineHFRepoStub(t, engineFlux1Repos())
	h := newEngineLedgerHarness(t)
	h.put("image/diffusion_models/flux1-dev-fp8.safetensors", 11_900_000_000)
	h.row(t, store.EngineModel{ID: "flux1-dev-fp8", Kind: "checkpoint", BaseModel: "flux1",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/flux1-dev-fp8.safetensors"}}})

	rec := h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/flux1-dev-fp8/complete",
		`{"check":true}`, map[string]string{"id": "flux1-dev-fp8"})
	var check engineadmin.CompleteAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &check); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("check = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	want := map[string]engineadmin.FamilyPart{}
	for _, p := range engineadmin.FamilyPartsFor("flux1") {
		want[p.Flag] = p
	}
	if len(want) != 3 || len(check.Files) != len(want) {
		t.Fatalf("check = %+v, want the three parts of %+v", check.Files, want)
	}
	for _, f := range check.Files {
		p, ok := want[f.Flag]
		if !ok || f.Action != engineadmin.CompleteActDownload || f.Bytes != 1_000_000 || f.Key != p.S3Key ||
			!strings.Contains(f.Source, p.Repo+"/"+p.File) {
			t.Errorf("%s = %+v, want a priced download of %s/%s to %s", f.Flag, f, p.Repo, p.File, p.S3Key)
		}
	}
	if len(h.ecs.Run) != 0 {
		t.Fatalf("a check started %d task(s)", len(h.ecs.Run))
	}

	rec = h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/flux1-dev-fp8/complete",
		`{"license_accepted":true}`, map[string]string{"id": "flux1-dev-fp8"})
	if rec.Code != http.StatusOK {
		t.Fatalf("press = %d %s", rec.Code, rec.Body.String())
	}
	if len(h.ecs.Run) != 3 {
		t.Errorf("the press started %d download(s), want the three parts", len(h.ecs.Run))
	}
	jobs := engineJobsOf(t, h.st, "image")
	got := map[string]bool{}
	for _, j := range jobs {
		got[j.S3Key] = true
	}
	for _, p := range want {
		if !got[p.S3Key] {
			t.Errorf("no ingest job writes %s: %+v", p.S3Key, jobs)
		}
	}
}

// The second flux1 row on a deployment the first one completed: the parts are at their canonical
// keys, so the press declares all three and downloads nothing.
func TestCompleteSecondFlux1RowReusesTheStagedParts(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/diffusion_models/flux1-schnell-fp8.safetensors", 11_900_000_000)
	h.put("image/text_encoders/clip_l.safetensors", 246_144_152)
	h.put("image/text_encoders/t5xxl_fp8_e4m3fn.safetensors", 4_893_934_904)
	h.put("image/vae/flux-vae-bf16.safetensors", 167_664_710)
	h.row(t, store.EngineModel{ID: "flux1-schnell-fp8", Kind: "checkpoint", BaseModel: "flux1",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/flux1-schnell-fp8.safetensors"}}})

	// Every upstream lookup 404s, so the answer below comes from the bucket alone: a regression
	// that fetched a part would surface as that part missing, never as a real network call.
	engineHFRepoStub(t, nil)
	rec := h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/flux1-schnell-fp8/complete",
		`{}`, map[string]string{"id": "flux1-schnell-fp8"})
	var answer engineadmin.CompleteAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	if answer.BytesToDownload != 0 || len(h.ecs.Run) != 0 {
		t.Errorf("%d byte(s) and %d task(s) for parts this deployment holds", answer.BytesToDownload, len(h.ecs.Run))
	}
	m, _ := engineadmin.CatalogModel(t.Context(), h.e, "flux1-schnell-fp8")
	if missing := engineMissingFileFlags("comfy", m); len(missing) != 0 {
		t.Errorf("the row still misses %v: %+v", missing, m.Files)
	}
}

// `check` prices the press without spending anything — the same two-step the ingest form follows.
func TestCompleteCheckActsOnNothing(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	h.row(t, store.EngineModel{ID: "krea2", Kind: "checkpoint", BaseModel: "krea2",
		Files: []store.EngineModelFile{
			{Flag: "--diffusion-model", S3Key: "image/diffusion_models/krea2.safetensors"},
			{Flag: "--clip_l", S3Key: "image/text_encoders/qwen3vl.safetensors"},
		}})
	rec := h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/krea2/complete",
		`{"check":true}`, map[string]string{"id": "krea2"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"action":"attached"`) {
		t.Fatalf("check = %d %s", rec.Code, rec.Body.String())
	}
	m, _ := engineadmin.CatalogModel(t.Context(), h.e, "krea2")
	for _, f := range m.Files {
		if f.Flag == "--vae" {
			t.Fatalf("a check wrote a declaration: %+v", m.Files)
		}
	}
}

// 🔴 Three properties the Console (ADR 0085 P2) builds directly on, pinned here because each one
// is invisible from this side until a button does nothing:
//
//  1. `choose` is only ever asked about a PART. The main file's candidates are register's to
//     resolve, so a `flag: ""` the Console has no dialog for must never come back;
//  2. a job row carries `action`, so a move is not drawn as a download that never transfers;
//  3. `job.id` is the engine_ingest_jobs id — the Console dismisses a failed one with
//     `DELETE …/ingest/{id}`, which is a different id from everything else on the row.
func TestCompleteAnswersWhatTheConsoleDrawsButtonsFrom(t *testing.T) {
	h := newEngineLedgerHarness(t)
	misplaced := "image/checkpoints/split_files/diffusion_models/anima_v1.safetensors"
	h.put(misplaced, 4_180_000_000)
	h.put("image/text_encoders/qwen_3_06b_base.safetensors", 1_190_000_000)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	rec := h.call(t, h.a.PostObjectRegister, "POST", "/api/admin/engines/image/objects/register",
		`{"key":"`+misplaced+`","base_model":"anima"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	var answer engineadmin.ObjectRegisterAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Jobs) != 1 || answer.Jobs[0]["action"] != engineadmin.PlanMove {
		t.Fatalf("jobs = %+v, want one job that says it is a move", answer.Jobs)
	}
	jobID, _ := answer.Jobs[0]["id"].(string)
	stored, err := h.st.ListEngineIngestJobs(t.Context(), "image", 10)
	if err != nil || len(stored) != 1 || stored[0].ID != jobID {
		t.Fatalf("the job row's id is not the ingest job's: %q vs %+v (%v)", jobID, stored, err)
	}
	for _, f := range answer.Complete.Files {
		if f.Action == engineadmin.CompleteActChoose && f.Flag == "" {
			t.Errorf("the whole-checkpoint slot was put to the operator as a choice: %+v", f)
		}
	}
	// And the ledger lends that same id to the object, which is what the dismiss button addresses.
	led := h.call(t, h.a.GetObjects, "GET", "/api/admin/engines/image/objects", "", nil)
	var ledger engineadmin.ObjectsResponse
	if err := json.Unmarshal(led.Body.Bytes(), &ledger); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range ledger.Objects {
		if row.Job != nil {
			found = true
			if row.Job.ID != jobID {
				t.Errorf("the ledger's job id = %q, want the ingest job's %q", row.Job.ID, jobID)
			}
		}
	}
	if !found {
		t.Error("the running move is on no object in the ledger")
	}
}

// The press leaves one audit row per act it performs, under the same action family as the other
// engine model handlers, and none when it only checked, found nothing to do, or was refused.
func TestCompleteRouteRecordsOnlyWhatItDid(t *testing.T) {
	h := newEngineLedgerHarness(t)
	h.put("image/diffusion_models/anima_v1.safetensors", 4_180_000_000)
	h.put("image/text_encoders/qwen_3_06b_base.safetensors", 1_190_000_000)
	h.put("image/vae/qwen_image_vae.safetensors", 253_800_000)
	h.row(t, store.EngineModel{ID: "anima_v1", Kind: "checkpoint", BaseModel: "anima",
		Files: []store.EngineModelFile{{Flag: "--diffusion-model", S3Key: "image/diffusion_models/anima_v1.safetensors"}}})
	press := func(id, body string) *httptest.ResponseRecorder {
		return h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/"+id+"/complete",
			body, map[string]string{"id": id})
	}
	rows := func() []store.AuditLog { return auditRowsOf(t, h.st, "", "engine.image.model.complete") }

	if rec := press("anima_v1", `{"check":true}`); rec.Code != http.StatusOK || len(rows()) != 0 {
		t.Fatalf("check = %d with %d rows, want 200 and none", rec.Code, len(rows()))
	}
	if rec := press("nope", `{}`); rec.Code != http.StatusNotFound || len(rows()) != 0 {
		t.Fatalf("unknown row = %d with %d rows, want 404 and none", rec.Code, len(rows()))
	}
	if rec := press("anima_v1", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body.String())
	}
	got := rows()
	if len(got) != 2 {
		t.Fatalf("rows after the act = %+v, want one per declared part", got)
	}
	for _, l := range got {
		if l.ActorKind != "admin" || l.ActorID != "u1" ||
			!strings.HasPrefix(l.Target, "anima_v1 declared image/") || strings.Contains(l.Detail, "{") {
			t.Errorf("row %+v: want an admin row naming the model and the declared key", l)
		}
	}
	if press("anima_v1", `{}`); len(rows()) != 2 {
		t.Errorf("a press with nothing to do recorded %d rows, want the same 2", len(rows()))
	}
}

// A move whose bytes the row does not yet declare first writes a declaration at the current key.
// That catalogue change is recorded even when the job then fails to start, and a started move
// records its own row naming the actor and both keys.
func TestCompleteMoveRecordsItsDeclarationAndItsStart(t *testing.T) {
	setup := func() *engineLedgerHarness {
		h := newEngineLedgerHarness(t)
		h.put("image/diffusion_models/krea2_raw.safetensors", 1)
		h.put("image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors", 1)
		h.put("image/vae/split_files/vae/qwen_image_vae.safetensors", 1)
		h.row(t, store.EngineModel{ID: "krea2", Kind: "checkpoint", BaseModel: "krea2",
			Files: []store.EngineModelFile{
				{Flag: "--diffusion-model", S3Key: "image/diffusion_models/krea2_raw.safetensors"},
				{Flag: "--clip_l", S3Key: "image/text_encoders/qwen3vl_4b_fp8_scaled.safetensors"},
			}})
		return h
	}
	press := func(h *engineLedgerHarness) *httptest.ResponseRecorder {
		return h.call(t, h.a.CompleteModel, "POST", "/api/admin/engines/image/models/krea2/complete",
			`{}`, map[string]string{"id": "krea2"})
	}
	const from, to = "image/vae/split_files/vae/qwen_image_vae.safetensors", "image/vae/qwen_image_vae.safetensors"

	h := setup()
	if rec := press(h); rec.Code != http.StatusOK || len(h.ecs.Run) != 1 {
		t.Fatalf("complete = %d %s with %d tasks, want one started move", rec.Code, rec.Body.String(), len(h.ecs.Run))
	}
	var moved, declared bool
	for _, l := range auditRowsOf(t, h.st, "", "engine.image.model.complete") {
		if l.ActorKind != "admin" || l.ActorID != "u1" {
			t.Errorf("row %+v: want actor admin/u1", l)
		}
		moved = moved || strings.Contains(l.Target, "krea2 moving "+from+" to "+to)
		declared = declared || strings.Contains(l.Target, "krea2 declared "+from)
	}
	if !moved || !declared {
		t.Errorf("moved=%v declared=%v, want both the declaration and the move recorded", moved, declared)
	}

	h = setup()
	h.ecs.Refuse = "capacity" // RunTask refuses after the declaration was written
	if rec := press(h); rec.Code < 400 {
		t.Fatalf("complete = %d, want the start refused", rec.Code)
	}
	rows := auditRowsOf(t, h.st, "", "engine.image.model.complete")
	if len(rows) != 1 || !strings.Contains(rows[0].Target, "krea2 declared "+from) {
		t.Errorf("rows after a failed start = %+v, want the one declaration recorded", rows)
	}
	for _, r := range rows {
		if strings.Contains(r.Target, "moving") {
			t.Errorf("row %+v: a move that never started was recorded", r)
		}
	}
}
