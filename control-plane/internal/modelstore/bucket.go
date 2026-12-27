// Package modelstore is the read-only S3 view behind the model catalogue.
//
// The bucket is not the catalogue: S3 says whether bytes exist, while the database says which
// keys this deployment knows and which models use them (ADR 0072 decision 2). What is here is the
// port — HeadObject for one key, ListObjectsV2 for one role's prefix, and a Range
// GetObject of one file's first bytes. The database half every reuse decision is made against is
// `engineadmin.KnownArtifacts`. No key here comes straight from a
// request: the callers are the ledger (internal/engineadmin/objects.go) and the plan (internal/engineadmin/plan.go), which
// decide which keys are asked about, each inside the grant its caller holds.
package modelstore

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

// The three answers about one object. Unknown is "nobody could ask", and never absence.
const (
	Present = "present"
	Missing = "missing"
	Unknown = "unknown"
)

const (
	headTimeout = 8 * time.Second
	// ListTimeout bounds one listing of a prefix.
	ListTimeout = 20 * time.Second
	// concurrency is how many HeadObject calls and prefix reads run at once, whoever asks.
	concurrency = 4
	// A prefix read is a transfer and not a metadata call: up to 16 MiB
	// (safetensorsHeadMax in internal/modelfile) of a file whose body is gigabytes, so it gets the
	// listing's budget rather than HeadObject's.
	prefixTimeout = 20 * time.Second
)

// MetadataPort is the deployment-neutral object metadata boundary. Implementations
// classify absence themselves because a cloud provider's permission model is part of that
// classification, not something the catalogue or reuse policy should know.
//
// List is the ledger's read (ADR 0085 decision 2) and is the one operation here that answers
// about keys the server does not already know. It returns an error rather than an empty list
// because the two are opposite facts: "this prefix is empty" is a ledger a person can act on,
// and "the listing was refused" must never be drawn as one — an operator who reads an empty
// bucket forgets bytes that are still being paid for.
//
// Prefix is the one operation here that reads object BYTES, and it reads only the first n of
// them. It exists because the facts a file's own header states — does this checkpoint bundle the
// VAE its family decodes with (modelfile.SafetensorsVae) — are otherwise readable only at the
// upstream URL, so a row REGISTERED from bytes already in the bucket had no way to learn them at
// all (ADR 0085 P3 dropped the routes that re-read them). It returns an error rather than a short
// buffer for the same reason List does: "the file starts like this" and "the read was refused"
// must not be the same answer, because only the first may be parsed as a verdict.
type MetadataPort interface {
	Stat(context.Context, string) ObjectMetadata
	List(ctx context.Context, prefix string) ([]Object, error)
	Prefix(ctx context.Context, key string, n int) ([]byte, error)
}

// Object is one object as the bucket lists it. Deliberately three fields: a listing
// carries no checksum and no provenance, and everything else the ledger says about an object
// comes from the database beside it.
type Object struct {
	Key          string
	Bytes        int64
	LastModified time.Time
}

// ObjectMetadata is what a MetadataPort says about one key.
type ObjectMetadata struct {
	State          string
	Bytes          int64
	ChecksumSHA256 string
	VersionID      string
}

// Check is one answer about a key, with when it was asked.
type Check struct {
	State          string
	Bytes          int64
	ChecksumSHA256 string
	VersionID      string
	CheckedAt      string
}

// Bucket is deployment-neutral: the route and reuse logic depend on the narrow port,
// while AWS wiring supplies an s3.Client only when the engine table declares its bucket.
type Bucket struct {
	scope     string
	metadata  MetadataPort
	headSlots chan struct{}

	mu sync.Mutex
	// deletes is the keys a MODE=delete task was started for and when, so the ledger can draw the
	// press before the bucket answers differently (ADR 0085 decision 7).
	deletes map[string]time.Time
}

// New is the only way to make a Bucket: the slots every read waits for are made here.
func New(scope string, metadata MetadataPort) *Bucket {
	return &Bucket{
		scope: strings.TrimSpace(scope), metadata: metadata,
		headSlots: make(chan struct{}, concurrency),
	}
}

// Scope is the name of the bucket this looks into, empty when there is none.
func (s *Bucket) Scope() string {
	if s == nil {
		return ""
	}
	return s.scope
}

func (s *Bucket) Configured() bool {
	return s != nil && s.metadata != nil && strings.TrimSpace(s.scope) != ""
}

// deleteTTL is how long a key started deleting is still drawn as deleting.
//
// 🔴 A ceiling and not a lifetime. The deletion is an ECS task the CP does not watch — it writes
// no job row (the CP has no s3:DeleteObject, so the task is the principal that acts, ADR 0072
// decision 7) — so nothing here ever learns that it FAILED. Without the ceiling one refused task
// would draw an object as "deleting" until the Control Plane is replaced, and the operator could
// never press 消す again. The measured task takes seconds; fifteen minutes is generous.
const deleteTTL = 15 * time.Minute

// MarkDeleting records that a MODE=delete task was started for these keys, so the ledger can show
// the press doing something. In memory on purpose: it is progress, not truth — the bucket is the
// truth, and a Control Plane that restarts simply re-reads it.
func (s *Bucket) MarkDeleting(keys ...string) {
	if s == nil {
		return
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		if s.deletes == nil {
			s.deletes = map[string]time.Time{}
		}
		s.deletes[key] = now
	}
}

// Deleting is the keys whose deletion was started and has not aged out, with when it was pressed.
func (s *Bucket) Deleting() map[string]time.Time {
	if s == nil {
		return nil
	}
	cutoff := time.Now().Add(-deleteTTL)
	out := map[string]time.Time{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, at := range s.deletes {
		if at.Before(cutoff) {
			delete(s.deletes, key)
			continue
		}
		out[key] = at
	}
	return out
}

// list enumerates one prefix, and it is the only read here that does not start from a key the
// server already wrote down.
func (s *Bucket) List(ctx context.Context, prefix string) ([]Object, error) {
	if !s.Configured() {
		return nil, ErrUnconfigured
	}
	ctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	objects, err := s.metadata.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	return objects, nil
}

var ErrUnconfigured = errors.New("this deployment declares no model bucket")

// prefix reads the first n bytes of one object, for the parsers that answer a question from a
// file's own header.
//
// Uncached on purpose, and it shares the HeadObject slots rather than getting its own: the answer
// is written into a catalogue row once and never refreshed from here, while the cost of the call
// is a transfer the shared CP task pays — so what matters is that two of these and two HeadObjects
// cannot become four simultaneous S3 calls, not that a second reader gets the bytes free.
func (s *Bucket) Prefix(ctx context.Context, key string, n int) ([]byte, error) {
	if !s.Configured() {
		return nil, ErrUnconfigured
	}
	if n <= 0 {
		return nil, errors.New("a prefix read of no bytes answers nothing")
	}
	ctx, cancel := context.WithTimeout(ctx, prefixTimeout)
	defer cancel()
	select {
	case s.headSlots <- struct{}{}:
		defer func() { <-s.headSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.metadata.Prefix(ctx, key, n)
}

// verify is uncached on purpose. Reuse is a write to the catalogue and must prove the object
// exists now; an earlier present result is not that proof.
func (s *Bucket) Verify(ctx context.Context, key string) Check {
	if !s.Configured() {
		return Check{State: Unknown}
	}
	return s.head(ctx, key)
}

func (s *Bucket) head(ctx context.Context, key string) Check {
	c, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	select {
	case s.headSlots <- struct{}{}:
		defer func() { <-s.headSlots }()
	case <-c.Done():
		return Check{State: Unknown}
	}
	meta := s.metadata.Stat(c, key)
	if c.Err() != nil {
		meta = ObjectMetadata{State: Unknown}
	}
	switch meta.State {
	case Present, Missing, Unknown:
	default:
		meta = ObjectMetadata{State: Unknown}
	}
	return Check{
		State: meta.State, Bytes: meta.Bytes, ChecksumSHA256: meta.ChecksumSHA256,
		VersionID: meta.VersionID, CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}
}
