package engineingest

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest/engineingesttest"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
)

// fill sets every field to something other than its zero value.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i))
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Map:
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k)
		fill(e)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(k, e)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	default:
		panic("no value for " + v.Type().String())
	}
}

// A Request is stored as the job's spec, and a job outlives the Control Plane that started it.
// A renamed field reads back empty: the download lands and its row is written without it. A new
// field is added to testdata/spec.json; an existing name there never changes.
func TestStoredJobSpecKeepsItsFieldNames(t *testing.T) {
	var req Request
	fill(reflect.ValueOf(&req).Elem())
	got, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/spec.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got)+"\n" != string(want) {
		t.Errorf("the stored form of a job changed:\n%s", got)
	}
	var back Request
	if err := json.Unmarshal(want, &back); err != nil || !reflect.DeepEqual(back, req) {
		t.Errorf("a stored job does not read back whole (%v): %+v", err, back)
	}
}

// An ingester nobody gave a destination check starts nothing: the upload could overwrite a file
// another row declares.
func TestStartIsRefusedWithoutADestinationCheck(t *testing.T) {
	api := &engineingesttest.ECS{}
	with, st := testIngester(t, api, nil)
	ing := New(Config{Def: with.Def(), Cluster: "c", ECS: api, Store: st, Models: st})
	if _, aerr := ing.Start(t.Context(), ingestReq()); aerr == nil || aerr.Status != 500 {
		t.Errorf("start = %+v, want a refusal", aerr)
	}
	if len(api.Run) != 0 {
		t.Errorf("%d task(s) started", len(api.Run))
	}
}

// The check is asked about this ingest's own key and role, with the bucket the table names now.
func TestStartAsksAboutItsOwnDestination(t *testing.T) {
	api := &engineingesttest.ECS{}
	with, st := testIngester(t, api, nil)
	var asked []string
	ing := New(Config{Def: with.Def(), Cluster: "c", ECS: api, Store: st, Models: st,
		DestinationUnused: func(_ context.Context, b *modelstore.Bucket, role, key string) *APIError {
			asked = append(asked, b.Scope(), role, key)
			return &APIError{Status: 409, Code: "taken", Message: "held"}
		}})
	ing.SetStorage(modelstore.New("models", nil))
	req := ingestReq()
	if _, aerr := ing.Start(t.Context(), req); aerr == nil || *aerr != (APIError{409, "taken", "held"}) {
		t.Errorf("start = %+v, want the check's own refusal", aerr)
	}
	if want := []string{"models", req.Role, req.S3Key}; !reflect.DeepEqual(asked, want) || len(api.Run) != 0 {
		t.Errorf("asked %q and started %d task(s), want %q and none", asked, len(api.Run), want)
	}
}
