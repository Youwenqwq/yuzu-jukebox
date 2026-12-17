package lyrics

import (
	"context"
	"fmt"
	"sync"
)

type flightCall[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// flightGroup 是轻量级并发安全 singleflight，支持每个等待者独立感知 ctx 取消，
// 而不会中断正在为其他等待者执行的底层任务。
type flightGroup[T any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[T]
}

func (g *flightGroup[T]) Do(ctx context.Context, key string, fn func() (T, error)) (T, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*flightCall[T])
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		return awaitFlight(ctx, c)
	}
	c := &flightCall[T]{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				c.err = fmt.Errorf("singleflight panic: %v", r)
			}
			g.mu.Lock()
			delete(g.calls, key)
			g.mu.Unlock()
			close(c.done)
		}()
		c.val, c.err = fn()
	}()

	return awaitFlight(ctx, c)
}

func awaitFlight[T any](ctx context.Context, c *flightCall[T]) (T, error) {
	select {
	case <-c.done:
		return c.val, c.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}
