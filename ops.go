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

// TryMap transforms each element using a context-aware fallible function.
// Returning ErrSkip drops the item; any other error halts the stream.
func (s Stream[T]) TryMap[U any](fn func(context.Context, T) (U, error)) Stream[U] {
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
				out, terr := fn(ctx, v)
				if terr != nil {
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

// Through applies a reusable pipeline transformation stage to the stream.
func (s Stream[T]) Through[U any](stage func(Stream[T]) Stream[U]) Stream[U] {
	if stage == nil {
		return errStream[U](ErrNilFunc)
	}
	return stage(s)
}
