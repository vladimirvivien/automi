package automi

import (
	"context"
	"errors"
	"iter"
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
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if fn == nil {
			return ErrNilFunc
		}
		for v, err := range seq {
			if err != nil {
				return err
			}
			var serr error
			if cfg.policy.isZero() {
				serr = fn(ctx, v)
			} else {
				serr = cfg.policy.Do(ctx, func(callCtx context.Context) error {
					return fn(callCtx, v)
				})
			}
			if serr != nil {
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

// MapSink transforms each incoming element with fn before delivering it to sink.
func MapSink[In, Out any](fn func(In) Out, sink Sink[Out]) Sink[In] {
	return SinkFunc[In](func(ctx context.Context, seq iter.Seq2[In, error]) error {
		if fn == nil {
			return ErrNilFunc
		}
		if sink == nil {
			return ErrNilSink
		}
		return FromSeq2(seq).Map(fn).Into(ctx, sink)
	})
}

// StreamSink adapts a pipeline function consuming a Stream into a Sink.
func StreamSink[T any](fn func(context.Context, Stream[T]) error) Sink[T] {
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if fn == nil {
			return ErrNilFunc
		}
		return fn(ctx, FromSeq2(seq))
	})
}

// BufferSink decouples upstream delivery to sink with a bounded buffer of size.
// Use DropOldest or DropNewest to prevent slow sinks from stalling FanOut or ErrorInto.
func BufferSink[T any](sink Sink[T], size int, opts ...BufferOption) Sink[T] {
	return SinkFunc[T](func(ctx context.Context, seq iter.Seq2[T, error]) error {
		if sink == nil {
			return ErrNilSink
		}
		return FromSeq2(seq).Buffer(size, opts...).Into(ctx, sink)
	})
}

// IsolateErrors wraps sink so errors returned by sink are passed to onErr (if non-nil)
// and suppressed while remaining items are drained, keeping sibling sinks in FanOut
// and upstream stages in ErrorInto running. Passing a nil sink returns ErrNilSink;
// upstream stream errors and parent context cancellation are not suppressed.
func IsolateErrors[T any](sink Sink[T], onErr func(error)) Sink[T] {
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
