package branchpr

import (
	"context"
	"sync"
)

// flights lets callers that stop waiting share one call: a waiter that gives up leaves nothing
// behind, so a credential store that stays locked holds one goroutine per kind of call rather
// than one per read. The zero value is ready.
type flights[T any] struct {
	mu sync.Mutex
	m  map[string]*flight[T]
}

type flight[T any] struct {
	done chan struct{}
	v    T
	err  error
}

// await answers f's result, or ctx's error once ctx ends; with ctx already ended f is not
// started. A call still out under key is joined instead of repeated. f itself is never
// cancelled: it may renew a credential, and a renewal cut off after the provider spent the
// refresh token loses the connection.
func (g *flights[T]) await(ctx context.Context, key string, f func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	g.mu.Lock()
	c := g.m[key]
	if c == nil {
		c = &flight[T]{done: make(chan struct{})}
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
		return c.v, c.err
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
