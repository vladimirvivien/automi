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
func ToFunc[T any](fn func(context.Context, T) error) Sink[T] {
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
