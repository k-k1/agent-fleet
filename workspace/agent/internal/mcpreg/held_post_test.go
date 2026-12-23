package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func holdOne(ctx context.Context) <-chan HoldEnd {
	ch := make(chan HoldEnd, 1)
	r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	go func() {
		end, _, err := HoldPost(r, ServerDef{ID: BuiltinTeams, Name: "teams"}, "post_message", json.RawMessage(`{"text":"hi"}`), HeldPost{TeamID: "t", Text: "hi"})
		if err != nil {
			end = -1
		}
		ch <- end
	}()
	return ch
}

func wantEnd(t *testing.T, ch <-chan HoldEnd, want HoldEnd) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Errorf("ended %d, want %d", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the card did not end")
	}
	waitPending(t, 0)
}

func TestAHeldPostEndsOnce(t *testing.T) {
	resetElicitations(t)
	setElicitTimes(t, time.Minute, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := holdOne(ctx)
	p := waitPending(t, 1)[0]
	if p.Post == nil || p.Post.Text != "hi" || p.ServerID != BuiltinTeams || p.Inputs == nil {
		t.Fatalf("listed %+v", p)
	}
	got, err := AnswerElicitation(p.ID, ElicitAnswer{})
	if err != nil || got.Post == nil || got.Post.TeamID != "t" || got.Post.Text != "" {
		t.Errorf("the answer carries %+v, %v", got.Post, err)
	}
	wantEnd(t, ch, HoldApproved)
	if _, err := AnswerElicitation(p.ID, ElicitAnswer{}); err == nil {
		t.Error("answered twice")
	}

	ch = holdOne(ctx)
	if _, err := AnswerElicitation(waitPending(t, 1)[0].ID, ElicitAnswer{Decline: true}); err != nil {
		t.Error(err)
	}
	wantEnd(t, ch, HoldDeclined)

	ch = holdOne(ctx)
	waitPending(t, 1)
	CloseHeld("another")
	waitPending(t, 1)
	CloseHeld(BuiltinTeams)
	wantEnd(t, ch, HoldClosed)

	ch = holdOne(ctx)
	id := waitPending(t, 1)[0].ID
	cancel()
	wantEnd(t, ch, HoldGone)
	if _, err := AnswerElicitation(id, ElicitAnswer{}); err == nil {
		t.Error("a caller that left was answered")
	}

	setElicitTimes(t, 30*time.Millisecond, time.Minute)
	wantEnd(t, holdOne(context.Background()), HoldTimedOut)
	elicitations.mu.Lock()
	defer elicitations.mu.Unlock()
	if elicitations.bytes != 0 {
		t.Errorf("%d bytes still counted", elicitations.bytes)
	}
}

// A page that does not know of files approves without naming them, and must not send what it never showed.
func TestAnApprovalNamesTheFilesItSaw(t *testing.T) {
	resetElicitations(t)
	setElicitTimes(t, time.Minute, time.Minute)
	ch := make(chan HoldEnd, 1)
	go func() {
		end, _, _ := HoldPost(httptest.NewRequest(http.MethodPost, "/", nil), ServerDef{ID: BuiltinTeams, Name: "teams"}, "post_message",
			json.RawMessage(`{}`), HeldPost{TeamID: "t", Files: []HeldFile{{Name: "r.pdf", Path: "out/r.pdf", Size: 3}}})
		ch <- end
	}()
	id := waitPending(t, 1)[0].ID
	for _, n := range []int{0, 2} {
		if _, err := AnswerElicitation(id, ElicitAnswer{Files: n}); !errors.Is(err, ErrElicitationFiles) {
			t.Errorf("%d files: %v", n, err)
		}
	}
	got, err := AnswerElicitation(id, ElicitAnswer{Files: 1})
	if err != nil || got.Post.FileCount != 1 || got.Post.Files != nil {
		t.Errorf("answered %+v, %v", got.Post, err)
	}
	wantEnd(t, ch, HoldApproved)
}
