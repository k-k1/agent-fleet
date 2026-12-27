// Package modelstoretest is a model bucket in memory, for the tests of whatever reads one.
package modelstoretest

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelstore"
)

// Metadata is a modelstore.MetadataPort that answers from the maps a test fills in, and counts what
// it was asked.
type Metadata struct {
	Mu         sync.Mutex
	States     map[string]string
	Bytes      map[string]int64
	Calls      map[string]int
	Active     int
	MaxActive  int
	BlockDelay time.Duration
	// ListErr makes the bucket refuse to be listed, which is a different answer from an empty
	// bucket and the ledger has to keep them apart.
	ListErr error
	// Head is the first bytes of an object, for the header reads (internal/modelfile/safetensors.go). A key
	// with no entry reads as a refusal rather than as an empty file: "the bucket would not say"
	// and "the file starts with nothing" are the two answers those parsers keep apart.
	Head map[string][]byte
	// PrefixErr overrides that per key, so a test can make a PRESENT object unreadable — which is
	// what an AccessDenied or a timeout looks like from here.
	PrefixErr map[string]error
	// PrefixCalls is the window each read asked for, in order, per key: the two-step ladder is
	// the thing a test about a header past the ceiling has to observe.
	PrefixCalls map[string][]int
}

func (f *Metadata) Prefix(_ context.Context, key string, n int) ([]byte, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.PrefixCalls == nil {
		f.PrefixCalls = map[string][]int{}
	}
	f.PrefixCalls[key] = append(f.PrefixCalls[key], n)
	if err := f.PrefixErr[key]; err != nil {
		return nil, err
	}
	buf, ok := f.Head[key]
	if !ok {
		return nil, errors.New("no such object")
	}
	if len(buf) > n {
		buf = buf[:n]
	}
	return append([]byte(nil), buf...), nil
}

// List answers from the same fixture Stat does: every key the test declared `present` is in the
// bucket. That keeps one map as the fixture's single statement about what exists.
func (f *Metadata) List(_ context.Context, prefix string) ([]modelstore.Object, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	var out []modelstore.Object
	for key, state := range f.States {
		if state != modelstore.Present || !strings.HasPrefix(key, prefix) {
			continue
		}
		out = append(out, modelstore.Object{Key: key, Bytes: f.Bytes[key]})
	}
	return out, nil
}

func (f *Metadata) Stat(ctx context.Context, key string) modelstore.ObjectMetadata {
	f.Mu.Lock()
	if f.Calls == nil {
		f.Calls = map[string]int{}
	}
	f.Calls[key]++
	f.Active++
	if f.Active > f.MaxActive {
		f.MaxActive = f.Active
	}
	f.Mu.Unlock()
	if f.BlockDelay > 0 {
		timer := time.NewTimer(f.BlockDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	f.Mu.Lock()
	f.Active--
	state, size := f.States[key], f.Bytes[key]
	f.Mu.Unlock()
	switch state {
	case modelstore.Present:
		return modelstore.ObjectMetadata{State: modelstore.Present, Bytes: size}
	case modelstore.Missing:
		return modelstore.ObjectMetadata{State: modelstore.Missing}
	default:
		return modelstore.ObjectMetadata{State: modelstore.Unknown}
	}
}
