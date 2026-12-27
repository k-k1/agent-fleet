package chatx

import (
	"strings"
	"testing"
)

// The list reads without the conversation's lock, so a save must never show a cut file.
func TestSaveConvIsNeverSeenTorn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := &ChatConversation{ID: RandUUID(), Title: "x"}
	for range 100 {
		c.Messages = append(c.Messages, ChatMessage{Role: "user", Content: strings.Repeat("a", 2000)})
	}
	if err := SaveConv(c); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		var err error
		for i := 0; i < 30 && err == nil; i++ {
			err = SaveConv(c)
		}
		done <- err
	}()
	for {
		l, err := ListConvs()
		if err != nil || len(l) != 1 {
			t.Errorf("ListConvs during a save: %d conversations, err %v", len(l), err)
			<-done
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
}
