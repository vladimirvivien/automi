package automi

import (
	"context"
	"iter"
	"time"
)

const defaultBatchSize = 1024

type batchConfig struct {
	maxSize int
	maxWait time.Duration
}

// BatchOption configures Batch size and idle-wait flushing limits.
type BatchOption func(*batchConfig)

// MaxSize sets the maximum number of items per emitted batch slice.
func MaxSize(n int) BatchOption {
	return func(c *batchConfig) {
		if n > 0 {
			c.maxSize = n
		}
	}
}

// MaxWait sets the maximum duration to wait after the first buffered item before flushing a partial batch.
func MaxWait(d time.Duration) BatchOption {
	return func(c *batchConfig) {
		if d > 0 {
			c.maxWait = d
		}
	}
}

// Batch groups incoming elements into bounded slices, flushing when MaxSize items
// accumulate, MaxWait elapses since the first item in the batch, or upstream ends.
func Batch[T any](s Stream[T], opts ...BatchOption) Stream[[]T] {
	cfg := batchConfig{maxSize: defaultBatchSize}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.maxWait <= 0 {
		return batchBySize(s, cfg.maxSize)
	}
	return batchBySizeOrWait(s, cfg.maxSize, cfg.maxWait)
}

func batchBySize[T any](s Stream[T], maxSize int) Stream[[]T] {
	return Stream[[]T]{seq: func(ctx context.Context) iter.Seq2[[]T, error] {
		return func(yield func([]T, error) bool) {
			var buf []T
			for v, err := range s.iter(ctx) {
				if err != nil {
					if len(buf) > 0 && !yield(buf, nil) {
						return
					}
					yield(nil, err)
					return
				}
				if buf == nil {
					buf = make([]T, 0, min(maxSize, 64))
				}
				buf = append(buf, v)
				if len(buf) >= maxSize {
					out := buf
					buf = nil
					if !yield(out, nil) {
						return
					}
				}
			}
			if len(buf) > 0 {
				yield(buf, nil)
			}
		}
	}}
}

func batchBySizeOrWait[T any](s Stream[T], maxSize int, maxWait time.Duration) Stream[[]T] {
	return Stream[[]T]{seq: func(ctx context.Context) iter.Seq2[[]T, error] {
		return func(yield func([]T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			in, wg := pumpStream(innerCtx, s, 0)

			defer func() {
				cancel()
				wg.Wait()
			}()

			var buf []T
			var timer *time.Timer
			var timerCh <-chan time.Time

			stopTimer := func() {
				if timer != nil {
					timer.Stop()
					timer = nil
					timerCh = nil
				}
			}
			defer stopTimer()

			flush := func() bool {
				stopTimer()
				if len(buf) == 0 {
					return true
				}
				out := buf
				buf = nil
				return yield(out, nil)
			}

			for {
				select {
				case msg, ok := <-in:
					if !ok {
						if !flush() {
							return
						}
						if cerr := innerCtx.Err(); cerr != nil {
							yield(nil, cerr)
						}
						return
					}
					if msg.hasErr {
						if !flush() {
							return
						}
						yield(nil, msg.err)
						return
					}
					if len(buf) == 0 {
						buf = make([]T, 0, min(maxSize, 64))
						timer = time.NewTimer(maxWait)
						timerCh = timer.C
					}
					buf = append(buf, msg.val)
					if len(buf) >= maxSize {
						if !flush() {
							return
						}
					}
				case <-timerCh:
					timer = nil
					timerCh = nil
					if !flush() {
						return
					}
				case <-innerCtx.Done():
					stopTimer()
					yield(nil, innerCtx.Err())
					return
				}
			}
		}
	}}
}
