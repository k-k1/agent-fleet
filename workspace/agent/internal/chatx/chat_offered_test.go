package chatx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routehealth"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// signedIn makes exactly these kinds signed in for the availability cache.
func signedIn(t *testing.T, kinds ...string) {
	t.Helper()
	have := map[string]bool{}
	for _, k := range kinds {
		have[k] = true
	}
	for _, k := range DefaultHeadlessOrder {
		t.Cleanup(SetHeadlessAvailableForTest(k, have[k]))
	}
}

func TestCursorIsNotChosenForAChat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	signedIn(t, session.KindCursor, session.KindCodex)
	if got := PreferredHeadlessAgent(); got != session.KindCodex {
		t.Errorf("a new chat gets %s", got)
	}
	for _, pinned := range []string{session.KindCursor, session.KindClaude} {
		if _, got := chatRoute(&ChatConversation{Agent: pinned}); got != session.KindCodex {
			t.Errorf("a conversation pinned to %s runs on %s", pinned, got)
		}
	}
	// The one-shots still rank cursor.
	signedIn(t, session.KindCursor)
	if got := PreferredAssistAgent(); got != session.KindCursor {
		t.Errorf("the AI assist gets %s", got)
	}
}

// With nothing else signed in the turn is refused with what to do, and no CLI runs.
func TestAChatWithOnlyCursorSaysWhatToDo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_USAGE_DIR", t.TempDir())
	signedIn(t, session.KindCursor)
	for _, pinned := range []string{"", session.KindCursor, session.KindClaude} {
		c := &ChatConversation{ID: RandUUID(), Agent: pinned}
		prov := ChatProviderFor(c)
		if _, err := prov.Send(context.Background(), c, "hi"); !errors.Is(err, ErrChatNotOffered) {
			t.Errorf("pinned %q: %v", pinned, err)
		}
	}
	if status, code := policyErrCode(ErrChatNotOffered); status != 403 || code != "chat_agent_not_offered" {
		t.Errorf("%d %q", status, code)
	}
}

func TestChatCannotBeMovedToCursor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, h := range []struct {
		handler http.HandlerFunc
		method  string
		body    string
	}{
		{HandleChatCreate, http.MethodPost, `{"agent":"cursor"}`},
		{HandleChatPatch, http.MethodPatch, `{"agent":"cursor"}`},
	} {
		w := httptest.NewRecorder()
		h.handler(w, httptest.NewRequest(h.method, "/", strings.NewReader(h.body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", h.method, w.Code, w.Body)
		}
	}
}

// A member who switched cursor off is told the same thing, and the stream names no agent.
func TestAStoredCursorChatStreamsTheRefusal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_USAGE_DIR", t.TempDir())
	signedIn(t)
	c := &ChatConversation{ID: RandUUID(), Agent: session.KindCursor}
	prov, kind := chatRoute(c)
	if kind != "" || ChatProviderKind(c, prov) != "" {
		t.Errorf("names %q", kind)
	}
	if err := SaveConv(c); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"content":"hi"}`))
	r.SetPathValue("id", c.ID)
	HandleChatStream(w, r)
	if out := w.Body.String(); !strings.Contains(out, "chat_agent_not_offered") || strings.Contains(out, `"agent":`) {
		t.Errorf("%d %s", w.Code, out)
	}
}

// A turn whose backend fails, with nothing offered left, keeps its own error.
func TestNothingIsReRunOnTheRefusal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	signedIn(t)
	c := &ChatConversation{ID: RandUUID(), Agent: session.KindCursor}
	if _, kind, _, ok := FailoverTurn(c, session.KindCodex, routehealth.Verdict{Class: routehealth.ClassRateLimit}); ok {
		t.Errorf("re-run on %q", kind)
	}
}
