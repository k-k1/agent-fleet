package auth

import (
	"context"
	"sync/atomic"
)

// entryReadFaultKey carries one judgment's fault flag in its context: a read behind the entry gate
// (the allowlist file, the tenant rules snapshot, the roster lookup, the tenant provider
// definitions) failed and was answered as "no" or from an older snapshot. The gate's bool cannot
// say so itself, and a caller that acts permanently on a "no" must not treat such a one as final.
// The flag belongs to one call: a process-wide count lets another request's failure turn a
// definitive denial into "could not tell".
type entryReadFaultKey struct{}

// WithEntryReadFault returns a context whose entry-gate reads report failures into the flag.
func WithEntryReadFault(ctx context.Context) (context.Context, *atomic.Bool) {
	failed := new(atomic.Bool)
	return context.WithValue(ctx, entryReadFaultKey{}, failed), failed
}

// NoteEntryReadFault records a failed read. Without a flag in ctx nobody is asking.
func NoteEntryReadFault(ctx context.Context) {
	if failed, ok := ctx.Value(entryReadFaultKey{}).(*atomic.Bool); ok {
		failed.Store(true)
	}
}
