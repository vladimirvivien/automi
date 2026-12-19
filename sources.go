package automi

import (
	"context"
	"errors"
	"io"
	"iter"
)

// From constructs a Stream from a Source implementation.
func From[T any](src Source[T]) Stream[T] {
	if src == nil {
		return errStream[T](ErrNilSource)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return src.Stream(normalizeCtx(ctx))
	}}
}

// FromSlice constructs a Stream emitting elements from xs in order.
func FromSlice[T any](xs []T) Stream[T] {
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for _, v := range xs {
				if err := ctx.Err(); err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// FromChan constructs a Stream reading from ch until ch closes or ctx is canceled.
func FromChan[T any](ch <-chan T) Stream[T] {
	if ch == nil {
		return Stream[T]{seq: emptySeq[T]}
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for {
				// Check cancellation first so a pre-canceled context wins deterministically over a ready channel.
				if err := ctx.Err(); err != nil {
					var zero T
					yield(zero, err)
					return
				}
				select {
				case <-ctx.Done():
					var zero T
					yield(zero, ctx.Err())
					return
				case v, ok := <-ch:
					if !ok {
						return
					}
					if !yield(v, nil) {
						return
					}
				}
			}
		}
	}}
}

// FromSeq constructs a Stream wrapping a standard iter.Seq.
func FromSeq[T any](seq iter.Seq[T]) Stream[T] {
	if seq == nil {
		return Stream[T]{seq: emptySeq[T]}
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for v := range seq {
				if err := ctx.Err(); err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// FromSeq2 constructs a Stream wrapping a fallible iter.Seq2.
// Items paired with ErrSkip are dropped; any other error stops iteration.
func FromSeq2[T any](seq iter.Seq2[T, error]) Stream[T] {
	if seq == nil {
		return Stream[T]{seq: emptySeq[T]}
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for v, err := range seq {
				if cerr := ctx.Err(); cerr != nil {
					var zero T
					yield(zero, cerr)
					return
				}
				if err != nil {
					err = resolveErr(ctx, err)
					if errors.Is(err, ErrSkip) {
						continue
					}
					if errors.Is(err, ErrStop) {
						return
					}
					var zero T
					yield(zero, err)
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// FromFunc constructs a Stream by repeatedly invoking next until it returns io.EOF.
// Returning ErrSkip skips the current iteration without stopping the stream.
// When a Policy option is provided, io.EOF is translated to ErrStop before policy
// evaluation so clean stream termination is never retried or counted by CircuitBreaker.
func FromFunc[T any](next func(context.Context) (T, error), opts ...FuncOption) Stream[T] {
	if next == nil {
		return errStream[T](ErrNilFunc)
	}
	var cfg funcConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyFunc(&cfg)
		}
	}
	if !cfg.policy.isZero() {
		pol := cfg.policy
		raw := next
		next = func(ctx context.Context) (T, error) {
			var v T
			err := pol.Do(ctx, func(callCtx context.Context) error {
				var ferr error
				v, ferr = raw(callCtx)
				if errors.Is(ferr, io.EOF) {
					return ErrStop
				}
				return ferr
			})
			return v, err
		}
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			cbCtx := stripErrRouter(ctx)
			for {
				if err := ctx.Err(); err != nil {
					var zero T
					yield(zero, err)
					return
				}
				v, err := next(cbCtx)
				if err != nil {
					if errors.Is(err, io.EOF) {
						return
					}
					err = resolveErr(ctx, err)
					if errors.Is(err, ErrSkip) {
						continue
					}
					if errors.Is(err, ErrStop) {
						return
					}
					var zero T
					yield(zero, err)
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}
