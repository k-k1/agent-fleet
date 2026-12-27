package modelstore_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore/modelstoretest"
)

// The bound is on the storage value and not on one request: several verify callers at once
// (reuse, plan, file move) must never become more simultaneous SDK calls on the shared CP task
// than headSlots allows.
func TestEngineStorageBoundsHeadConcurrencyAcrossRequests(t *testing.T) {
	head := &modelstoretest.Metadata{States: map[string]string{}, BlockDelay: 20 * time.Millisecond}
	var keys []string
	for i := range 24 {
		key := "image/models/" + string(rune('a'+i))
		keys = append(keys, key)
		head.States[key] = modelstore.Present
	}
	storage := modelstore.New("models", head)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if got := storage.Verify(t.Context(), key); got.State != modelstore.Present {
				t.Errorf("verify(%s) = %+v", key, got)
			}
		}()
	}
	close(start)
	wg.Wait()
	head.Mu.Lock()
	defer head.Mu.Unlock()
	if head.MaxActive > modelstore.Concurrency || head.MaxActive < 2 {
		t.Fatalf("maximum cross-request metadata concurrency = %d, want 2..%d", head.MaxActive, modelstore.Concurrency)
	}
}

// A caller whose request ends gets "unknown" back promptly, both while its HeadObject is in
// flight and while it is still queued behind the slots — never a verdict it did not read.
func TestEngineStorageVerifyStopsWhenTheRequestEnds(t *testing.T) {
	head := &modelstoretest.Metadata{States: map[string]string{}, BlockDelay: 5 * time.Second}
	var held []string
	for i := range modelstore.Concurrency {
		key := "image/models/" + string(rune('a'+i))
		held = append(held, key)
		head.States[key] = modelstore.Present
	}
	queued := "image/models/queued"
	head.States[queued] = modelstore.Present
	storage := modelstore.New("models", head)

	inflight, cancelInflight := context.WithCancel(t.Context())
	defer cancelInflight()
	got := make([]modelstore.Check, len(held))
	var wg sync.WaitGroup
	for i, key := range held {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = storage.Verify(inflight, key)
		}()
	}
	for deadline := time.Now().Add(2 * time.Second); ; {
		head.Mu.Lock()
		active := head.Active
		head.Mu.Unlock()
		if active == modelstore.Concurrency {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d HeadObject calls started", active)
		}
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	started := time.Now()
	if check := storage.Verify(ctx, queued); check.State != modelstore.Unknown {
		t.Errorf("queued verify after its request ended = %+v", check)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("queued verify returned after %s", elapsed)
	}

	started = time.Now()
	cancelInflight()
	wg.Wait()
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("in-flight verify returned %s after cancellation", elapsed)
	}
	for i, key := range held {
		if got[i].State != modelstore.Unknown {
			t.Errorf("%s after cancellation = %+v", key, got[i])
		}
	}
	head.Mu.Lock()
	defer head.Mu.Unlock()
	if n := head.Calls[queued]; n != 0 {
		t.Errorf("the queued key reached HeadObject %d times, want 0", n)
	}
}

// Reuse writes the catalogue, so every verify must ask the bucket again: a present answer from a
// moment ago says nothing about an object a delete or move task has since removed. The plain case
// calls nothing between the two reads, so a cache that only markDeleting clears still fails it.
func TestEngineStorageVerifyAsksTheBucketEveryTime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		between func(*modelstore.Bucket, string)
	}{
		{"back to back", func(*modelstore.Bucket, string) {}},
		{"after markDeleting", func(s *modelstore.Bucket, key string) { s.MarkDeleting(key) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "image/models/a.safetensors"
			head := &modelstoretest.Metadata{States: map[string]string{key: modelstore.Present}, Bytes: map[string]int64{key: 42}}
			storage := modelstore.New("models", head)
			if got := storage.Verify(t.Context(), key); got.State != modelstore.Present || got.Bytes != 42 || got.CheckedAt == "" {
				t.Fatalf("first verify = %+v", got)
			}
			tc.between(storage, key)
			head.Mu.Lock()
			head.States[key] = modelstore.Missing
			head.Mu.Unlock()
			if got := storage.Verify(t.Context(), key); got.State != modelstore.Missing {
				t.Fatalf("verify after the object went = %+v, want missing", got)
			}
			head.Mu.Lock()
			defer head.Mu.Unlock()
			if head.Calls[key] != 2 {
				t.Fatalf("HeadObject calls = %d, want 2", head.Calls[key])
			}
		})
	}
}

func TestEngineStorageWithoutConfigurationIsUnknown(t *testing.T) {
	got := (*modelstore.Bucket)(nil).Verify(t.Context(), "image/models/a.safetensors")
	if got.State != modelstore.Unknown || got.CheckedAt != "" {
		t.Fatalf("unconfigured storage check = %+v", got)
	}
}
