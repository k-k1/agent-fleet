package branchpr

import (
	"context"
	"sync"
)

// flights keeps at most one call out per key for callers that may stop waiting: a caller that
// gives up leaves nothing behind, so a credential store that stays locked holds one goroutine per
// kind of call rather than one per read. The zero value is ready.
type flights[T any] struct {
	mu  sync.Mutex
	seq int
	m   map[string]*flight[T]
}

type flight[T any] struct {
	n    int // start order
	done chan struct{}
	v    T
	err  error
}

// await answers f's result, or ctx's error once ctx ends; with ctx already ended f is not
// started. f itself is never cancelled: it may renew a credential, and a renewal cut off after
// the provider spent the refresh token loses the connection.
//
// The answer always comes from a call started after await was entered. A call already out is
// waited for and then followed by a new one, never taken: it may have read the store before a
// disconnect, and its token would read with a connection the member has removed.
func (g *flights[T]) await(ctx context.Context, key string, f func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	g.mu.Lock()
	arrived := g.seq
	for {
		c := g.m[key]
		if c == nil {
			g.seq++
			c = &flight[T]{n: g.seq, done: make(chan struct{})}
			if g.m == nil {
				g.m = map[string]*flight[T]{}
			}
			g.m[key] = c
			go func() {
				c.v, c.err = f()
				g.mu.Lock()
				delete(g.m, key)
				g.mu.Unlock()
				close(c.done)
			}()
		}
		g.mu.Unlock()
		select {
		case <-c.done:
		case <-ctx.Done():
			return zero, ctx.Err()
		}
		if c.n > arrived {
			return c.v, c.err
		}
		g.mu.Lock()
	}
}
