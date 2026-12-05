// Package automi provides a lightweight, structured-concurrency streaming
// toolkit for Go built on generic methods and iter.Seq2.
package automi

import (
	"context"
	"errors"
	"iter"
)

var (
	// ErrSkip signals that a fallible transform or handler intentionally dropped an item.
	ErrSkip = errors.New("automi: skip item")
	// ErrStop signals that a source, transform, or handler cleanly ended the stream early.
	ErrStop = errors.New("automi: stop stream")
	// ErrNilSource indicates a nil Source was passed to From.
	ErrNilSource = errors.New("automi: nil source")
	// ErrNilSink indicates a nil Sink was passed to Into.
	ErrNilSink = errors.New("automi: nil sink")
	// ErrNilFunc indicates a nil callback was passed to a stream constructor or stage.
	ErrNilFunc = errors.New("automi: nil function")
)

// Stream is a lazy, type-safe pipeline blueprint backed by iter.Seq2.
// A zero-value Stream yields no items and returns no error.
type Stream[T any] struct {
	seq func(context.Context) iter.Seq2[T, error]
}

// Source emits typed elements and errors when iterated with a context.
type Source[T any] interface {
	Stream(context.Context) iter.Seq2[T, error]
}

// Sink consumes a typed stream and owns setup, flush, and resource teardown.
type Sink[T any] interface {
	Consume(context.Context, iter.Seq2[T, error]) error
}

// SinkFunc adapts an ordinary function into a Sink.
type SinkFunc[T any] func(context.Context, iter.Seq2[T, error]) error

// Consume implements Sink.
func (f SinkFunc[T]) Consume(ctx context.Context, seq iter.Seq2[T, error]) error {
	if f == nil {
		return ErrNilSink
	}
	return f(normalizeCtx(ctx), seq)
}

// Pair holds two typed values paired together by Zip.
type Pair[A, B any] struct {
	First  A
	Second B
}

func normalizeCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func emptySeq[T any](_ context.Context) iter.Seq2[T, error] {
	return func(func(T, error) bool) {}
}

func errStream[T any](err error) Stream[T] {
	return Stream[T]{seq: func(_ context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			var zero T
			yield(zero, err)
		}
	}}
}

func (s Stream[T]) iter(ctx context.Context) iter.Seq2[T, error] {
	if s.seq == nil {
		return emptySeq[T](ctx)
	}
	return s.seq(normalizeCtx(ctx))
}

// All returns an iter.Seq2 suitable for native Go for-range consumption.
// Breaking out of the range loop propagates cancellation to upstream concurrent stages.
func (s Stream[T]) All(ctx context.Context) iter.Seq2[T, error] {
	return s.iter(ctx)
}

// Into executes the pipeline and delivers items to sink, blocking until completion or error.
func (s Stream[T]) Into(ctx context.Context, sink Sink[T]) error {
	if sink == nil {
		return ErrNilSink
	}
	ctx = normalizeCtx(ctx)
	return sink.Consume(ctx, s.iter(ctx))
}

// Collect materializes all stream items into a slice, stopping on the first error.
func (s Stream[T]) Collect(ctx context.Context) ([]T, error) {
	var out []T
	if err := s.Into(ctx, ToSlice(&out)); err != nil {
		return nil, err
	}
	return out, nil
}

// Each invokes fn for every element emitted by the stream, ignoring ErrSkip.
func (s Stream[T]) Each(ctx context.Context, fn func(context.Context, T) error) error {
	return s.Into(ctx, ToFunc(fn))
}

// Reduce folds all stream elements into a single accumulated value starting from init.
func (s Stream[T]) Reduce[U any](ctx context.Context, init U, fn func(U, T) U) (U, error) {
	if fn == nil {
		var zero U
		return zero, ErrNilFunc
	}
	acc := init
	for v, err := range s.iter(ctx) {
		if err != nil {
			var zero U
			return zero, err
		}
		acc = fn(acc, v)
	}
	return acc, nil
}

// GroupBy collects stream elements into a map keyed by keyFn.
func (s Stream[T]) GroupBy[K comparable](ctx context.Context, keyFn func(T) K) (map[K][]T, error) {
	if keyFn == nil {
		return nil, ErrNilFunc
	}
	groups := make(map[K][]T)
	for v, err := range s.iter(ctx) {
		if err != nil {
			return nil, err
		}
		k := keyFn(v)
		groups[k] = append(groups[k], v)
	}
	return groups, nil
}

// First returns the first element emitted by the stream, stopping upstream immediately.
// When the stream completes without emitting an item, ok is false and err is nil.
func (s Stream[T]) First(ctx context.Context) (T, bool, error) {
	for v, err := range s.iter(ctx) {
		if err != nil {
			var zero T
			return zero, false, err
		}
		return v, true, nil
	}
	var zero T
	return zero, false, nil
}

// Count consumes the stream and returns the number of emitted elements.
func (s Stream[T]) Count(ctx context.Context) (int, error) {
	n := 0
	for _, err := range s.iter(ctx) {
		if err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}
