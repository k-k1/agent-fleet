package branchpr

import (
	"context"
	"sync"
)

// maxWaitedCalls bounds the calls of one kind out at once, those nobody waits for any more
// included, so a credential store that stays locked does not gather one per read.
const maxWaitedCalls = 8

// waited runs calls a caller may stop waiting for. The zero value is ready.
type waited[T any] struct {
	once  sync.Once
	slots chan struct{}
}

// await answers f's result, or ctx's error once ctx ends; with ctx ended f is not started.
//
// Every caller gets a call of its own, never one another caller started: that one may have read
// the store before a disconnect, or still be renewing a connection since replaced. f itself is
// never cancelled: it may renew a credential, and a renewal cut off after the provider spent
// the refresh token loses the connection.
func (w *waited[T]) await(ctx context.Context, f func() (T, error)) (T, error) {
	var zero T
	w.once.Do(func() { w.slots = make(chan struct{}, maxWaitedCalls) })
	select {
	case w.slots <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		// Asked here, right before f: select picks at random when a slot and ctx were both
		// ready, and ctx may end before this goroutine runs.
		if r.err = ctx.Err(); r.err == nil {
			r.v, r.err = f()
		}
		<-w.slots
		done <- r
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
