package automi

import (
	"context"
	"errors"
	"iter"
	"sync"
)

const defaultErrSinkBuf = 16

type errRouterKey struct{}

type errRouter func(context.Context, error) (handled bool, resErr error)

func errRouterFromCtx(ctx context.Context) errRouter {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(errRouterKey{}).(errRouter)
	return r
}

func stripErrRouter(ctx context.Context) context.Context {
	if errRouterFromCtx(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, errRouterKey{}, errRouter(nil))
}

func routeErr(ctx context.Context, err error) (bool, error) {
	if err == nil || (ctx != nil && ctx.Err() != nil) {
		return false, nil
	}
	r := errRouterFromCtx(ctx)
	if r == nil {
		return false, nil
	}
	handled, rerr := r(ctx, err)
	if handled && rerr == nil {
		return true, ErrSkip
	}
	return handled, rerr
}

// resolveErr routes err through any attached ErrorInto sink unless it is a control sentinel
// or ctx has already terminated.
func resolveErr(ctx context.Context, err error) error {
	if errors.Is(err, ErrSkip) || errors.Is(err, ErrStop) {
		return err
	}
	if handled, rerr := routeErr(ctx, err); handled {
		return rerr
	}
	return err
}

func matchErr[E error](err error) (E, bool) {
	if v, ok := err.(E); ok {
		return v, true
	}
	var target E
	if errors.As(err, &target) {
		return target, true
	}
	var zero E
	return zero, false
}

// ErrorInto mounts an auxiliary sink that intercepts recoverable per-item errors
// matching type E via errors.As across upstream stages. Matched errors are sent to sink
// while healthy stream items keep flowing; unmatched errors continue fail-fast.
func (s Stream[T]) ErrorInto[E error](sink Sink[E]) Stream[T] {
	if sink == nil {
		return errStream[T](ErrNilSink)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			defer cancel()

			errCh := make(chan E, defaultErrSinkBuf)
			sinkDone := make(chan struct{})

			var (
				mu      sync.Mutex
				sinkErr error
			)
			setSinkErr := func(err error) {
				mu.Lock()
				if sinkErr == nil || (errors.Is(sinkErr, context.Canceled) && !errors.Is(err, context.Canceled)) {
					sinkErr = err
				}
				mu.Unlock()
			}
			getSinkErr := func() error {
				mu.Lock()
				defer mu.Unlock()
				return sinkErr
			}

			var sinkWG sync.WaitGroup
			sinkWG.Go(func() {
				defer close(sinkDone)
				// Strip outer routers so sub-pipelines inside sink cannot hijack or recurse into ErrorInto.
				sinkCtx := stripErrRouter(innerCtx)
				if err := sink.Consume(sinkCtx, FromChan(errCh).iter(sinkCtx)); err != nil {
					setSinkErr(err)
					cancel()
				}
			})

			parent := errRouterFromCtx(ctx)
			router := func(callCtx context.Context, err error) (bool, error) {
				if matched, ok := matchErr[E](err); ok {
					select {
					case <-sinkDone:
						if serr := getSinkErr(); serr != nil {
							return true, serr
						}
						if cerr := ctx.Err(); cerr != nil {
							return true, cerr
						}
						return true, ErrStop
					default:
					}
					select {
					case errCh <- matched:
						return true, ErrSkip
					case <-sinkDone:
						if serr := getSinkErr(); serr != nil {
							return true, serr
						}
						if cerr := ctx.Err(); cerr != nil {
							return true, cerr
						}
						return true, ErrStop
					case <-innerCtx.Done():
						if serr := getSinkErr(); serr != nil {
							return true, serr
						}
						return true, innerCtx.Err()
					case <-callCtx.Done():
						if serr := getSinkErr(); serr != nil {
							return true, serr
						}
						return true, callCtx.Err()
					}
				}
				if parent != nil {
					return parent(callCtx, err)
				}
				return false, nil
			}

			routedCtx := context.WithValue(innerCtx, errRouterKey{}, errRouter(router))

			var (
				upstreamErr   error
				downstreamOut bool
			)
			for v, err := range s.iter(routedCtx) {
				if err != nil {
					upstreamErr = err
					break
				}
				if !yield(v, nil) {
					downstreamOut = true
					break
				}
			}

			if downstreamOut {
				close(errCh)
				cancel()
				sinkWG.Wait()
				return
			}

			close(errCh)
			sinkWG.Wait()

			finalErr := upstreamErr
			if serr := getSinkErr(); serr != nil {
				if finalErr == nil || (errors.Is(finalErr, context.Canceled) && !errors.Is(serr, context.Canceled)) {
					finalErr = serr
				}
			}
			if finalErr == nil {
				finalErr = ctx.Err()
			}
			if finalErr != nil {
				var zero T
				yield(zero, finalErr)
			}
		}
	}}
}
