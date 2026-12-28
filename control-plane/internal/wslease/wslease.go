// Package wslease is the lease on a workspace's lifecycle: one holder at a time, across every
// replica of the Control Plane, may start, stop, wipe or destroy the workspace of a membership.
// It is the same row an approved session-share operation takes, so the two exclude each other.
package wslease

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Length is how long a holder that died keeps the lease.
const Length = 30 * time.Second

const beat = 10 * time.Second

// Guard is a lease that is held. Its heartbeat renews it until Close.
type Guard struct {
	store     store.Store
	owner     string
	token     string
	ttl       time.Duration
	ctx       context.Context
	cancel    context.CancelFunc
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	lost      atomic.Bool
}

// TS writes a time the way the lease columns and the ones compared with them store it: a fixed
// width, so that the database can compare the texts.
func TS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }

// Acquire takes the lease of a membership's workspace, or fails with store.ErrSessionShareOwnerBusy
// when another start, stop, wipe or approved Agent operation holds it.
func Acquire(ctx context.Context, st store.Store, owner string) (*Guard, error) {
	return AcquireWithTiming(ctx, st, owner, Length, beat)
}

// AcquireWithTiming is Acquire with a lease of another length, for tests.
func AcquireWithTiming(ctx context.Context, st store.Store, owner string, ttl, heartbeat time.Duration) (*Guard, error) {
	now := time.Now().UTC()
	token := store.NewID()
	ok, err := st.AcquireSessionShareOwnerLease(ctx, owner, token, TS(now), TS(now.Add(ttl)))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, store.ErrSessionShareOwnerBusy
	}
	opCtx, cancel := context.WithCancel(ctx)
	guard := &Guard{store: st, owner: owner, token: token, ttl: ttl,
		ctx: opCtx, cancel: cancel, stop: make(chan struct{}), done: make(chan struct{})}
	go guard.heartbeat(heartbeat)
	return guard, nil
}

func (l *Guard) heartbeat(interval time.Duration) {
	defer close(l.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			err := l.Checkpoint(ctx)
			cancel()
			if err != nil {
				l.markLost()
				return
			}
		case <-l.stop:
			return
		case <-l.ctx.Done():
			return
		}
	}
}

func (l *Guard) markLost() {
	l.lost.Store(true)
	l.cancel()
}

// Checkpoint renews the lease now. An error means it is lost: the caller must not take its next step.
func (l *Guard) Checkpoint(ctx context.Context) error {
	if l.lost.Load() {
		return store.ErrSessionShareOwnerBusy
	}
	now := time.Now().UTC()
	ok, err := l.store.RenewSessionShareOwnerLease(ctx, l.owner, l.token, TS(now), TS(now.Add(l.ttl)))
	if err != nil || !ok {
		l.markLost()
		if err != nil {
			return err
		}
		return store.ErrSessionShareOwnerBusy
	}
	return nil
}

// Token names this hold in the store, for a write that must only pass while it is held.
func (l *Guard) Token() string { return l.token }

// Lost reports whether the lease is known to be lost, without asking the store.
func (l *Guard) Lost() bool { return l.lost.Load() }

// Context ends when the lease is lost or closed.
func (l *Guard) Context() context.Context { return l.ctx }

// Close ends the heartbeat and gives the lease back. It may be called more than once.
func (l *Guard) Close() {
	l.closeOnce.Do(func() {
		close(l.stop)
		<-l.done
		l.cancel()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = l.store.ReleaseSessionShareOwnerLease(ctx, l.owner, l.token)
	})
}
