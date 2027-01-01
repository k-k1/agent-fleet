package sessionx

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestACreateFromALapsedDraftStartsNothing(t *testing.T) {
	p := newCreateProbe(t)
	was := AssistantDraftStarting
	t.Cleanup(func() { AssistantDraftStarting = was })
	req := map[string]any{"kind": "claude", "dir": p.repo, "assistantDraft": map[string]any{"message": "m1", "key": "k1"}}
	asked := 0
	for name, gate := range map[string]func(string, string) (func(string, string), error){
		"nobody to ask": nil,
		"lapsed": func(message, key string) (func(string, string), error) {
			asked++
			if message != "m1" || key != "k1" {
				t.Errorf("asked for %q %q", message, key)
			}
			return nil, errors.New("lapsed")
		},
	} {
		AssistantDraftStarting = gate
		if rec := p.post(req, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "assistant_draft_lapsed") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
	// It is asked again right before the launch.
	AssistantDraftStarting = func(string, string) (func(string, string), error) {
		asked++
		if asked > 2 {
			return nil, errors.New("lapsed meanwhile")
		}
		return func(string, string) {}, nil
	}
	if rec := p.post(req, ""); rec.Code != http.StatusConflict {
		t.Errorf("lapsed before the launch: %d %s", rec.Code, rec.Body)
	}
}
