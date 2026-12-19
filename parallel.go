package automi

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"sync"
)

type parConfig struct {
	workers    int
	ordered    bool
	bufferSize int
	policy     Policy
}

type parOptionFunc func(*parConfig)

func (f parOptionFunc) applyPar(c *parConfig) {
	f(c)
}

// Workers sets the number of concurrent worker goroutines used by ParMap and ParEach.
func Workers(n int) ParOption {
	return parOptionFunc(func(c *parConfig) {
		if n > 0 {
			c.workers = n
		}
	})
}

// Ordered configures ParMap and ParEach to emit items in their original input order
// using a bounded in-flight window.
func Ordered() ParOption {
	return parOptionFunc(func(c *parConfig) {
		c.ordered = true
	})
}

// BufferSize sets the maximum number of buffered or in-flight items in ParMap and ParEach.
func BufferSize(n int) ParOption {
	return parOptionFunc(func(c *parConfig) {
		if n > 0 {
			c.bufferSize = n
		}
	})
}

type workerPanicError struct {
	val any
}

func (e workerPanicError) Error() string {
	return fmt.Sprintf("automi: worker panic: %v", e.val)
}

func isWorkerPanic(err error) bool {
	var pe workerPanicError
	return errors.As(err, &pe)
}

func callSafe[In, Out any](ctx context.Context, fn func(context.Context, In) (Out, error), in In) (out Out, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero Out
			out = zero
			err = workerPanicError{val: r}
		}
	}()
	return fn(ctx, in)
}

func callSafeErr[In any](ctx context.Context, fn func(context.Context, In) error, in In) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = workerPanicError{val: r}
		}
	}()
	return fn(ctx, in)
}

// ParMap applies fn across a bounded pool of worker goroutines.
// When configured with Workers(1) and no BufferSize, it runs inline without spawning goroutines.
// Returning ErrSkip from fn drops that item; any other error or panic cancels siblings and halts the stream.
func (s Stream[T]) ParMap[U any](fn func(context.Context, T) (U, error), opts ...ParOption) Stream[U] {
	if fn == nil {
		return errStream[U](ErrNilFunc)
	}
	cfg := parConfig{workers: max(runtime.GOMAXPROCS(0), 1)}
	for _, opt := range opts {
		if opt != nil {
			opt.applyPar(&cfg)
		}
	}
	if !cfg.policy.isZero() {
		pol := cfg.policy
		raw := fn
		fn = func(ctx context.Context, v T) (U, error) {
			var out U
			err := pol.Do(ctx, func(callCtx context.Context) error {
				var ferr error
				out, ferr = raw(callCtx, v)
				return ferr
			})
			return out, err
		}
	}
	if cfg.workers == 1 && cfg.bufferSize == 0 {
		return parMapSerial(s, fn)
	}
	if cfg.ordered {
		return parMapOrdered(s, fn, cfg)
	}
	return parMapUnordered(s, fn, cfg)
}

func parMapSerial[T, U any](s Stream[T], fn func(context.Context, T) (U, error)) Stream[U] {
	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		ctx = normalizeCtx(ctx)
		cbCtx := stripErrRouter(ctx)
		return func(yield func(U, error) bool) {
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero U
					yield(zero, err)
					return
				}
				if cerr := ctx.Err(); cerr != nil {
					var zero U
					yield(zero, cerr)
					return
				}
				out, ferr := callSafe(cbCtx, fn, v)
				if ferr != nil {
					if !isWorkerPanic(ferr) {
						ferr = resolveErr(ctx, ferr)
					}
					if errors.Is(ferr, ErrSkip) {
						continue
					}
					if errors.Is(ferr, ErrStop) {
						return
					}
					var zero U
					yield(zero, ferr)
					return
				}
				if !yield(out, nil) {
					return
				}
			}
			if cerr := ctx.Err(); cerr != nil {
				var zero U
				yield(zero, cerr)
			}
		}
	}}
}

type parResult[U any] struct {
	val  U
	err  error
	stop bool
}

func parMapUnordered[T, U any](s Stream[T], fn func(context.Context, T) (U, error), cfg parConfig) Stream[U] {
	bufCap := cfg.workers
	if cfg.bufferSize > 0 {
		bufCap = cfg.bufferSize
	}

	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			jobs := make(chan T, bufCap)
			results := make(chan parResult[U], bufCap)

			var feederWG sync.WaitGroup
			var workerWG sync.WaitGroup
			var closerWG sync.WaitGroup

			defer func() {
				cancel()
				closerWG.Wait()
			}()

			feederWG.Go(func() {
				defer close(jobs)
				for item, err := range s.iter(innerCtx) {
					if err != nil {
						select {
						case results <- parResult[U]{err: err}:
						case <-innerCtx.Done():
						}
						return
					}
					select {
					case jobs <- item:
					case <-innerCtx.Done():
						return
					}
				}
			})

			cbCtx := stripErrRouter(innerCtx)
			workerWG.Add(cfg.workers)
			for range cfg.workers {
				go func() {
					defer workerWG.Done()
					for {
						if innerCtx.Err() != nil {
							return
						}
						select {
						case <-innerCtx.Done():
							return
						case item, ok := <-jobs:
							if !ok {
								return
							}
							out, err := callSafe(cbCtx, fn, item)
							if err != nil && !isWorkerPanic(err) {
								err = resolveErr(innerCtx, err)
							}
							if errors.Is(err, ErrSkip) {
								continue
							}
							if errors.Is(err, ErrStop) {
								select {
								case results <- parResult[U]{stop: true}:
								case <-innerCtx.Done():
								}
								return
							}
							select {
							case results <- parResult[U]{val: out, err: err}:
							case <-innerCtx.Done():
								return
							}
						}
					}
				}()
			}

			closerWG.Go(func() {
				feederWG.Wait()
				workerWG.Wait()
				close(results)
			})

			for res := range results {
				if res.err != nil {
					var zero U
					yield(zero, res.err)
					return
				}
				if res.stop {
					if cerr := ctx.Err(); cerr != nil {
						var zero U
						yield(zero, cerr)
					}
					return
				}
				if !yield(res.val, nil) {
					return
				}
			}
			if cerr := innerCtx.Err(); cerr != nil {
				var zero U
				yield(zero, cerr)
			}
		}
	}}
}

type orderedJob[T any] struct {
	seq uint64
	val T
}

type orderedResult[U any] struct {
	seq  uint64
	val  U
	err  error
	skip bool
	stop bool
}

func parMapOrdered[T, U any](s Stream[T], fn func(context.Context, T) (U, error), cfg parConfig) Stream[U] {
	maxInFlight := max(cfg.workers*2, 16)
	if cfg.bufferSize > 0 {
		maxInFlight = cfg.bufferSize
	}

	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			// Semaphore bounds total in-flight jobs + buffered out-of-order results to maxInFlight.
			sem := make(chan struct{}, maxInFlight)
			jobs := make(chan orderedJob[T], cfg.workers)
			results := make(chan orderedResult[U], maxInFlight)

			var feederWG sync.WaitGroup
			var workerWG sync.WaitGroup
			var closerWG sync.WaitGroup

			defer func() {
				cancel()
				closerWG.Wait()
			}()

			feederWG.Go(func() {
				defer close(jobs)
				var seqNo uint64
				for item, err := range s.iter(innerCtx) {
					select {
					case sem <- struct{}{}:
					case <-innerCtx.Done():
						return
					}
					if err != nil {
						select {
						case results <- orderedResult[U]{seq: seqNo, err: err}:
						case <-innerCtx.Done():
						}
						return
					}
					select {
					case jobs <- orderedJob[T]{seq: seqNo, val: item}:
						seqNo++
					case <-innerCtx.Done():
						return
					}
				}
			})

			cbCtx := stripErrRouter(innerCtx)
			workerWG.Add(cfg.workers)
			for range cfg.workers {
				go func() {
					defer workerWG.Done()
					for {
						if innerCtx.Err() != nil {
							return
						}
						select {
						case <-innerCtx.Done():
							return
						case job, ok := <-jobs:
							if !ok {
								return
							}
							out, err := callSafe(cbCtx, fn, job.val)
							if err != nil && !isWorkerPanic(err) {
								err = resolveErr(innerCtx, err)
							}
							res := orderedResult[U]{seq: job.seq}
							switch {
							case errors.Is(err, ErrSkip):
								res.skip = true
							case errors.Is(err, ErrStop):
								res.stop = true
							default:
								res.val = out
								res.err = err
							}
							select {
							case results <- res:
							case <-innerCtx.Done():
								return
							}
							if res.stop {
								return
							}
						}
					}
				}()
			}

			closerWG.Go(func() {
				feederWG.Wait()
				workerWG.Wait()
				close(results)
			})

			pending := make(map[uint64]orderedResult[U])
			var nextSeq uint64

			emit := func(r orderedResult[U]) bool {
				<-sem
				nextSeq++
				if r.err != nil {
					var zero U
					yield(zero, r.err)
					return false
				}
				if r.stop {
					if cerr := ctx.Err(); cerr != nil {
						var zero U
						yield(zero, cerr)
					}
					return false
				}
				if r.skip {
					return true
				}
				return yield(r.val, nil)
			}

			for res := range results {
				if res.seq == nextSeq {
					if !emit(res) {
						return
					}
					for {
						queued, ok := pending[nextSeq]
						if !ok {
							break
						}
						delete(pending, nextSeq)
						if !emit(queued) {
							return
						}
					}
					continue
				}
				pending[res.seq] = res
			}
			if cerr := innerCtx.Err(); cerr != nil {
				var zero U
				yield(zero, cerr)
			}
		}
	}}
}

// ParEach invokes fn across a bounded pool of concurrent worker goroutines and blocks until
// all items are processed, the stream errors, or ctx is canceled.
// If workers <= 0, it defaults to GOMAXPROCS. Returning ErrSkip ignores that item;
// any other error or panic cancels sibling workers and returns the error.
func (s Stream[T]) ParEach(ctx context.Context, workers int, fn func(context.Context, T) error) error {
	if fn == nil {
		return ErrNilFunc
	}
	ctx = normalizeCtx(ctx)
	if workers <= 0 {
		workers = max(runtime.GOMAXPROCS(0), 1)
	}
	if workers == 1 {
		for v, err := range s.iter(ctx) {
			if err != nil {
				return err
			}
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			if ferr := callSafeErr(ctx, fn, v); ferr != nil {
				if errors.Is(ferr, ErrSkip) {
					continue
				}
				if errors.Is(ferr, ErrStop) {
					return ctx.Err()
				}
				return ferr
			}
		}
		return ctx.Err()
	}

	innerCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan T, workers)
	var (
		mu       sync.Mutex
		firstErr error
		stopped  bool
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if stopped && ctx.Err() == nil && errors.Is(err, context.Canceled) {
			return
		}
		if firstErr == nil || (errors.Is(firstErr, context.Canceled) && !errors.Is(err, context.Canceled)) {
			firstErr = err
		}
		cancel()
	}
	recordStop := func() {
		mu.Lock()
		stopped = true
		mu.Unlock()
		cancel()
	}

	var workerWG sync.WaitGroup
	for range workers {
		workerWG.Go(func() {
			for {
				if innerCtx.Err() != nil {
					return
				}
				select {
				case <-innerCtx.Done():
					return
				case item, ok := <-jobs:
					if !ok {
						return
					}
					if err := callSafeErr(innerCtx, fn, item); err != nil {
						if errors.Is(err, ErrSkip) {
							continue
						}
						if errors.Is(err, ErrStop) {
							recordStop()
							return
						}
						recordErr(err)
						return
					}
				}
			}
		})
	}

	for item, err := range s.iter(innerCtx) {
		if err != nil {
			recordErr(err)
			break
		}
		if innerCtx.Err() != nil {
			break
		}
		select {
		case jobs <- item:
		case <-innerCtx.Done():
		}
		if innerCtx.Err() != nil {
			break
		}
	}

	close(jobs)
	workerWG.Wait()

	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}
