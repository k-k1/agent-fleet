package enginetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetable"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// ComfyAuthStub is a ComfyUI that records the Authorization header of every health probe.
type ComfyAuthStub struct {
	*httptest.Server
	Mu    sync.Mutex
	Auths []string
}

func NewComfyAuthStub(t *testing.T) *ComfyAuthStub {
	t.Helper()
	s := &ComfyAuthStub{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Mu.Lock()
		s.Auths = append(s.Auths, r.Header.Get("Authorization"))
		s.Mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *ComfyAuthStub) LastAuth(t *testing.T) string {
	t.Helper()
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if len(s.Auths) == 0 {
		t.Fatalf("%s was never asked anything", s.URL)
	}
	return s.Auths[len(s.Auths)-1]
}

func (s *ComfyAuthStub) Calls() int {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return len(s.Auths)
}

// ComfyObjectInfo answers ComfyUI's /object_info/<node> for exactly the three loaders
// internal/enginedial asks about, with the enum shape a real installation answers:
// {"<node>":{"input":{"required":{"<field>":[[...names...],{}]}}}}.
func ComfyObjectInfo(t *testing.T, byNode map[string][]string) *httptest.Server {
	t.Helper()
	field := map[string]string{
		"CheckpointLoaderSimple": "ckpt_name",
		"LoraLoader":             "lora_name",
		"VAELoader":              "vae_name",
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := strings.TrimPrefix(r.URL.Path, "/object_info/")
		names, ok := byNode[node]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Written as text: the wire golden reads this file too, and would take a map for an answer
		// of ours.
		list, _ := json.Marshal(names)
		fmt.Fprintf(w, `{%q:{"input":{"required":{%q:[%s,{}]}}}}`, node, field[node], list)
	}))
}

func NewExternalComfyEngine(url string) *enginerun.State {
	return &enginerun.State{
		Def: engine.Def{
			Key: "comfy-lan", API: engine.APIImages, URL: url,
			Provider: "comfy", Lifecycle: engine.LifecycleExternal,
		},
	}
}

// ComfyStub is a ComfyUI as far as the gateway is concerned: /system_stats is the health path
// the synthesised row declares, and the native API lives at the root (no /v1).
func ComfyStub() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/system_stats" {
			_, _ = w.Write([]byte(`{"system":{"comfyui_version":"0.3.0"}}`))
			return
		}
		fmt.Fprintf(w, `{"prompt_id":"p1","seen":%q}`, r.URL.Path)
	})
}

// NewExternalEngine is the row AF_COMFY_URL synthesises, wired the way newEngineRegistry
// wires it: a catalogue, a settings store, and nothing else at all.
//
// It goes through enginetable.ComfyEnvRow rather than writing the fields out, so a change to what the
// environment synthesises reaches every test that uses this instead of passing against a hand-built row.
func NewExternalEngine(t *testing.T, url string, settings store.Store) *enginerun.State {
	t.Helper()
	t.Setenv("AF_COMFY_URL", url)
	def, _, ok := enginetable.ComfyEnvRow()
	if !ok {
		t.Fatalf("enginetable.ComfyEnvRow() synthesised no row for %s", url)
	}
	e := &enginerun.State{Def: def, Catalog: enginecatalog.New(nil, def.Key)}
	if settings != nil {
		e.Settings, e.Catalog = settings, enginecatalog.New(settings, def.Key)
	}
	return e
}
