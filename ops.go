package automi

import (
	"context"
	"errors"
	"iter"
)

// Filter returns a Stream emitting only items for which pred returns true.
func (s Stream[T]) Filter(pred func(T) bool) Stream[T] {
	if pred == nil {
		return errStream[T](ErrNilFunc)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if !pred(v) {
					continue
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Take returns a Stream emitting at most the first n elements.
// If n <= 0, upstream is never iterated.
func (s Stream[T]) Take(n int) Stream[T] {
	if n <= 0 {
		return Stream[T]{seq: emptySeq[T]}
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			count := 0
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if !yield(v, nil) {
					return
				}
				count++
				if count >= n {
					return
				}
			}
		}
	}}
}

// TakeWhile emits elements while pred returns true and stops upstream cleanly on the first false result.
func (s Stream[T]) TakeWhile(pred func(T) bool) Stream[T] {
	if pred == nil {
		return errStream[T](ErrNilFunc)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if !pred(v) {
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Drop returns a Stream that skips the first n elements.
func (s Stream[T]) Drop(n int) Stream[T] {
	if n <= 0 {
		return s
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			skipped := 0
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if skipped < n {
					skipped++
					continue
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// DropWhile skips leading elements while pred returns true, then emits all remaining elements.
func (s Stream[T]) DropWhile(pred func(T) bool) Stream[T] {
	if pred == nil {
		return errStream[T](ErrNilFunc)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			dropping := true
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if dropping {
					if pred(v) {
						continue
					}
					dropping = false
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Dedup omits consecutive duplicate elements where eq(prev, curr) returns true.
func (s Stream[T]) Dedup(eq func(a, b T) bool) Stream[T] {
	if eq == nil {
		return errStream[T](ErrNilFunc)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			var prev T
			hasPrev := false
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if hasPrev && eq(prev, v) {
					continue
				}
				prev = v
				hasPrev = true
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Tap invokes fn as a side-effect for each element before forwarding it downstream.
func (s Stream[T]) Tap(fn func(T)) Stream[T] {
	if fn == nil {
		return errStream[T](ErrNilFunc)
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				fn(v)
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Each invokes fn for each element before forwarding it downstream.
// Returning ErrSkip drops the item; returning ErrStop ends the stream cleanly; any other error
// is routed through upstream-scoped ErrorInto sinks or halts the stream.
func (s Stream[T]) Each(fn func(context.Context, T) error, opts ...EachOption) Stream[T] {
	if fn == nil {
		return errStream[T](ErrNilFunc)
	}
	var cfg eachConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyEach(&cfg)
		}
	}
	if !cfg.policy.isZero() {
		pol := cfg.policy
		raw := fn
		fn = func(ctx context.Context, v T) error {
			return pol.Do(ctx, func(callCtx context.Context) error {
				return raw(callCtx, v)
			})
		}
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			cbCtx := stripErrRouter(ctx)
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}
				if ferr := fn(cbCtx, v); ferr != nil {
					ferr = resolveErr(ctx, ferr)
					if errors.Is(ferr, ErrSkip) {
						continue
					}
					if errors.Is(ferr, ErrStop) {
						return
					}
					var zero T
					yield(zero, ferr)
					return
				}
				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Map transforms each element using a pure mapping function.
func (s Stream[T]) Map[U any](fn func(T) U) Stream[U] {
	if fn == nil {
		return errStream[U](ErrNilFunc)
	}
	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero U
					yield(zero, err)
					return
				}
				if !yield(fn(v), nil) {
					return
				}
			}
		}
	}}
}

// Scan yields the running accumulated value for each element starting from init.
func (s Stream[T]) Scan[U any](init U, fn func(U, T) U) Stream[U] {
	if fn == nil {
		return errStream[U](ErrNilFunc)
	}
	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			acc := init
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero U
					yield(zero, err)
					return
				}
				acc = fn(acc, v)
				if !yield(acc, nil) {
					return
				}
			}
		}
	}}
}

// TryMap transforms each element using a context-aware fallible function.
// Returning ErrSkip drops the item; returning ErrStop ends the stream cleanly; any other error halts the stream.
func (s Stream[T]) TryMap[U any](fn func(context.Context, T) (U, error), opts ...TryOption) Stream[U] {
	if fn == nil {
		return errStream[U](ErrNilFunc)
	}
	var cfg tryConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyTry(&cfg)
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
	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			cbCtx := stripErrRouter(ctx)
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero U
					yield(zero, err)
					return
				}
				out, terr := fn(cbCtx, v)
				if terr != nil {
					terr = resolveErr(ctx, terr)
					if errors.Is(terr, ErrSkip) {
						continue
					}
					if errors.Is(terr, ErrStop) {
						return
					}
					var zero U
					yield(zero, terr)
					return
				}
				if !yield(out, nil) {
					return
				}
			}
		}
	}}
}

// FlatMap expands each element into zero or more downstream elements.
func (s Stream[T]) FlatMap[U any](fn func(T) iter.Seq[U]) Stream[U] {
	if fn == nil {
		return errStream[U](ErrNilFunc)
	}
	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero U
					yield(zero, err)
					return
				}
				sub := fn(v)
				if sub == nil {
					continue
				}
				for item := range sub {
					if cerr := ctx.Err(); cerr != nil {
						var zero U
						yield(zero, cerr)
						return
					}
					if !yield(item, nil) {
						// Return directly so neither inner nor outer loop calls yield after false.
						return
					}
				}
			}
		}
	}}
}

// TryFlatMap lazily expands each element using a context-aware, error-returning iterator.
// Items paired with ErrSkip are dropped; ErrStop ends the stream cleanly; any other error halts iteration.
func (s Stream[T]) TryFlatMap[U any](fn func(context.Context, T) iter.Seq2[U, error]) Stream[U] {
	if fn == nil {
		return errStream[U](ErrNilFunc)
	}
	return Stream[U]{seq: func(ctx context.Context) iter.Seq2[U, error] {
		return func(yield func(U, error) bool) {
			cbCtx := stripErrRouter(ctx)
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
				sub := fn(cbCtx, v)
				if sub == nil {
					continue
				}
				for item, serr := range sub {
					if serr != nil {
						serr = resolveErr(ctx, serr)
						if errors.Is(serr, ErrSkip) {
							continue
						}
						if errors.Is(serr, ErrStop) {
							return
						}
						var zero U
						yield(zero, serr)
						return
					}
					if cerr := ctx.Err(); cerr != nil {
						var zero U
						yield(zero, cerr)
						return
					}
					if !yield(item, nil) {
						return
					}
				}
			}
		}
	}}
}

// Through applies a reusable pipeline transformation stage to the stream.
func (s Stream[T]) Through[U any](stage func(Stream[T]) Stream[U]) Stream[U] {
	if stage == nil {
		return errStream[U](ErrNilFunc)
	}
	return stage(s)
}
