package automi

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync"
)

const defaultRouteBuf = 16

var (
	// ErrUnknownRoute indicates Routes.Send targeted an unregistered key with no Fallback sink.
	ErrUnknownRoute = errors.New("automi: unknown route")
	// ErrDuplicateRoute indicates SinkRoute received the same route key more than once.
	ErrDuplicateRoute = errors.New("automi: duplicate route")
)

type chanConfig struct {
	closeOnDone bool
}

// ChanOption configures ToChan sink behavior.
type ChanOption func(*chanConfig)

// CloseOnDone instructs ToChan to close the target channel when consumption ends.
func CloseOnDone() ChanOption {
	return func(c *chanConfig) {
		c.closeOnDone = true
	}
}

// ToSlice returns a Sink that appends stream elements into *dst.
func ToSlice[T any](dst *[]T) Sink[T] {
	return SinkFunc[T](func(_ context.Context, seq iter.Seq2[T, error]) error {
		if dst == nil {
			return ErrNilSink
		}
		for v, err := range seq {
			if err != nil {
				return err
			}
			*dst = append(*dst, v)
		}
		return nil
	})
}

// ToChan returns a Sink that sends stream elements onto ch while honoring ctx.Done().
func ToChan[T any](ch chan<- T, opts ...ChanOption) Sink[T] {
	var cfg chanConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if ch == nil {
			return ErrNilSink
		}
		if cfg.closeOnDone {
			defer close(ch)
		}
		for v, err := range seq {
			if err != nil {
				return err
			}
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			select {
			case ch <- v:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
}

// ToFunc returns a Sink that invokes fn for each item; ErrSkip returned by fn is ignored.
func ToFunc[T any](fn func(context.Context, T) error, opts ...FuncOption) Sink[T] {
	var cfg funcConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyFunc(&cfg)
		}
	}
	if fn != nil && !cfg.policy.isZero() {
		pol := cfg.policy
		raw := fn
		fn = func(ctx context.Context, v T) error {
			return pol.Do(ctx, func(callCtx context.Context) error {
				return raw(callCtx, v)
			})
		}
	}
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if fn == nil {
			return ErrNilFunc
		}
		for v, err := range seq {
			if err != nil {
				return err
			}
			if serr := fn(ctx, v); serr != nil {
				if errors.Is(serr, ErrSkip) {
					continue
				}
				if errors.Is(serr, ErrStop) {
					return ctx.Err()
				}
				return serr
			}
		}
		return nil
	})
}

// Discard returns a Sink that consumes all elements and returns the first stream error, if any.
func Discard[T any]() Sink[T] {
	return SinkFunc[T](func(_ context.Context, seq iter.Seq2[T, error]) error {
		for _, err := range seq {
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// SinkStream adapts a pipeline function consuming a Stream into a Sink.
func SinkStream[T any](fn func(context.Context, Stream[T]) error) Sink[T] {
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if fn == nil {
			return ErrNilFunc
		}
		return fn(ctx, FromSeq2(seq))
	})
}

// SinkIsolate wraps sink so errors returned by sink are passed to onErr (if non-nil)
// and suppressed while remaining items are drained, keeping sibling sinks in SinkRoute
// and upstream stages in ErrorInto running. Passing a nil sink returns ErrNilSink;
// upstream stream errors and parent context cancellation are not suppressed.
func SinkIsolate[T any](sink Sink[T], onErr func(error)) Sink[T] {
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if sink == nil {
			return ErrNilSink
		}
		next, stop := iter.Pull2(seq)
		defer stop()

		var upstreamErr error
		var exhausted bool
		pullSeq := func(yield func(T, error) bool) {
			for {
				v, err, ok := next()
				if !ok {
					exhausted = true
					return
				}
				if err != nil {
					upstreamErr = err
					exhausted = true
					yield(v, err)
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}

		err := sink.Consume(ctx, pullSeq)
		if err == nil {
			return nil
		}
		if upstreamErr != nil && errors.Is(err, upstreamErr) {
			return err
		}
		if cerr := ctx.Err(); cerr != nil && errors.Is(err, cerr) {
			return err
		}
		if onErr != nil {
			onErr(err)
		}
		for !exhausted {
			_, uerr, ok := next()
			if !ok {
				break
			}
			if uerr != nil {
				return uerr
			}
		}
		return nil
	})
}

type routeEntry[T any] struct {
	key  string
	sink Sink[T]
}

type routeConfig[T any] struct {
	routes      []routeEntry[T]
	index       map[string]int
	fallback    Sink[T]
	hasFallback bool
	router      func(context.Context, Routes[T], T) error
	hasRouter   bool
	err         error
}

// RouteOption configures SinkRoute destinations, fallback behavior, and routing logic.
type RouteOption[T any] func(*routeConfig[T])

// Route registers a named destination sink. Passing a nil sink yields ErrNilSink;
// registering a duplicate key yields ErrDuplicateRoute.
func Route[T any](key string, sink Sink[T]) RouteOption[T] {
	return func(c *routeConfig[T]) {
		if c.err != nil {
			return
		}
		if sink == nil {
			c.err = ErrNilSink
			return
		}
		if c.index == nil {
			c.index = make(map[string]int)
		}
		if _, exists := c.index[key]; exists {
			c.err = fmt.Errorf("%w: %q", ErrDuplicateRoute, key)
			return
		}
		c.index[key] = len(c.routes)
		c.routes = append(c.routes, routeEntry[T]{key: key, sink: sink})
	}
}

// Fallback registers a destination sink for Routes.Send calls whose key is not registered.
// Passing a nil sink yields ErrNilSink.
func Fallback[T any](sink Sink[T]) RouteOption[T] {
	return func(c *routeConfig[T]) {
		if c.err != nil {
			return
		}
		if sink == nil {
			c.err = ErrNilSink
			return
		}
		c.fallback = sink
		c.hasFallback = true
	}
}

// Router installs a dynamic routing callback invoked per item. When omitted, SinkRoute
// broadcasts every item to all registered routes. Passing nil yields ErrNilFunc.
func Router[T any](fn func(context.Context, Routes[T], T) error) RouteOption[T] {
	return func(c *routeConfig[T]) {
		if c.err != nil {
			return
		}
		if fn == nil {
			c.err = ErrNilFunc
			return
		}
		c.router = fn
		c.hasRouter = true
	}
}

type routeRuntime[T any] struct {
	ctx    context.Context
	index  map[string]int
	chs    []chan T
	dones  []chan struct{}
	fbCh   chan T
	fbDone chan struct{}
}

// Routes provides read-only delivery access to the sinks registered with SinkRoute.
// A zero value is safe to inspect and returns ErrUnknownRoute from Send.
type Routes[T any] struct {
	rt *routeRuntime[T]
}

// Has reports whether key names a registered route (excluding Fallback).
func (r Routes[T]) Has(key string) bool {
	if r.rt == nil {
		return false
	}
	_, ok := r.rt.index[key]
	return ok
}

// Send delivers item to the named route, falling back to Fallback if configured,
// or returning ErrUnknownRoute when key is unregistered and no Fallback exists.
func (r Routes[T]) Send(key string, item T) error {
	if r.rt == nil {
		return fmt.Errorf("%w: %q", ErrUnknownRoute, key)
	}
	if cerr := r.rt.ctx.Err(); cerr != nil {
		return cerr
	}
	if idx, ok := r.rt.index[key]; ok {
		select {
		case r.rt.chs[idx] <- item:
			return nil
		case <-r.rt.dones[idx]:
			return r.rt.ctx.Err()
		case <-r.rt.ctx.Done():
			return r.rt.ctx.Err()
		}
	}
	if r.rt.fbCh != nil {
		select {
		case r.rt.fbCh <- item:
			return nil
		case <-r.rt.fbDone:
			return r.rt.ctx.Err()
		case <-r.rt.ctx.Done():
			return r.rt.ctx.Err()
		}
	}
	return fmt.Errorf("%w: %q", ErrUnknownRoute, key)
}

func (r Routes[T]) sendAllCount(item T) (int, error) {
	if r.rt == nil {
		return 0, nil
	}
	if cerr := r.rt.ctx.Err(); cerr != nil {
		return 0, cerr
	}
	active := 0
	for i := range r.rt.chs {
		select {
		case r.rt.chs[i] <- item:
			active++
		case <-r.rt.dones[i]:
		case <-r.rt.ctx.Done():
			return 0, r.rt.ctx.Err()
		}
	}
	return active, nil
}

// SendAll broadcasts item to all registered routes in registration order (excluding Fallback).
func (r Routes[T]) SendAll(item T) error {
	_, err := r.sendAllCount(item)
	return err
}

// SinkRoute returns a Sink that broadcasts items across all registered routes concurrently,
// or routes each item dynamically when a Router option is supplied.
// Any upstream or sink error cancels sibling routes and awaits teardown before returning.
func SinkRoute[T any](opts ...RouteOption[T]) Sink[T] {
	var cfg routeConfig[T]
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if cfg.err != nil {
			return cfg.err
		}
		if len(cfg.routes) == 0 && !cfg.hasFallback && !cfg.hasRouter {
			for _, err := range seq {
				if err != nil {
					return err
				}
			}
			return nil
		}

		innerCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		chs := make([]chan T, len(cfg.routes))
		dones := make([]chan struct{}, len(cfg.routes))
		for i := range cfg.routes {
			chs[i] = make(chan T, defaultRouteBuf)
			dones[i] = make(chan struct{})
		}
		var (
			fbCh   chan T
			fbDone chan struct{}
		)
		if cfg.hasFallback {
			fbCh = make(chan T, defaultRouteBuf)
			fbDone = make(chan struct{})
		}

		var (
			mu       sync.Mutex
			firstErr error
		)
		recordErr := func(err error) {
			if err == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if firstErr == nil || (errors.Is(firstErr, context.Canceled) && !errors.Is(err, context.Canceled)) {
				firstErr = err
			}
		}

		var wg sync.WaitGroup
		for i, entry := range cfg.routes {
			wg.Go(func() {
				defer close(dones[i])
				if err := entry.sink.Consume(innerCtx, FromChan(chs[i]).iter(innerCtx)); err != nil {
					if !errors.Is(err, context.Canceled) && (innerCtx.Err() == nil || !errors.Is(err, innerCtx.Err())) {
						err = fmt.Errorf("automi: route %q: %w", entry.key, err)
					}
					recordErr(err)
					cancel()
				}
			})
		}
		if cfg.hasFallback {
			wg.Go(func() {
				defer close(fbDone)
				if err := cfg.fallback.Consume(innerCtx, FromChan(fbCh).iter(innerCtx)); err != nil {
					if !errors.Is(err, context.Canceled) && (innerCtx.Err() == nil || !errors.Is(err, innerCtx.Err())) {
						err = fmt.Errorf("automi: fallback route: %w", err)
					}
					recordErr(err)
					cancel()
				}
			})
		}

		routes := Routes[T]{rt: &routeRuntime[T]{
			ctx:    innerCtx,
			index:  cfg.index,
			chs:    chs,
			dones:  dones,
			fbCh:   fbCh,
			fbDone: fbDone,
		}}

		closeAll := func() {
			for _, ch := range chs {
				close(ch)
			}
			if fbCh != nil {
				close(fbCh)
			}
		}

		func() {
			defer closeAll()
			for v, err := range seq {
				if err != nil {
					recordErr(err)
					cancel()
					return
				}
				if !cfg.hasRouter {
					active, serr := routes.sendAllCount(v)
					if serr != nil {
						recordErr(serr)
						cancel()
						return
					}
					if active == 0 {
						return
					}
					continue
				}
				if rerr := cfg.router(innerCtx, routes, v); rerr != nil {
					if errors.Is(rerr, ErrSkip) {
						continue
					}
					if errors.Is(rerr, ErrStop) {
						return
					}
					recordErr(rerr)
					cancel()
					return
				}
			}
		}()

		wg.Wait()

		mu.Lock()
		defer mu.Unlock()
		return firstErr
	})
}
