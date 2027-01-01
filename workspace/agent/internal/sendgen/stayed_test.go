package sendgen

import (
	"context"
	"testing"
	"time"
)

// Stayed follows the Control Plane's answer, so it waits for no lock.
func TestStayedTakesNoLock(t *testing.T) {
	m, err := All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	got := make(chan bool)
	go func() { got <- m.Stayed() }()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("waited for the lock")
	}
}
