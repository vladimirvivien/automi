package automi

import (
	"context"
	"errors"
	"iter"
	"sync"
	"time"
)

type streamMsg[T any] struct {
	val    T
	err    error
	hasErr bool
}

func pumpStream[T any](ctx context.Context, s Stream[T], bufSize int) (<-chan streamMsg[T], *sync.WaitGroup) {
	in := make(chan streamMsg[T], bufSize)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer close(in)
		for v, err := range s.iter(ctx) {
			msg := streamMsg[T]{val: v, err: err, hasErr: err != nil}
			select {
			case in <- msg:
			case <-ctx.Done():
				return
			}
			if msg.hasErr {
				return
			}
		}
	})
	return in, &wg
}

func resetTimer(t **time.Timer, d time.Duration) <-chan time.Time {
	if *t == nil {
		*t = time.NewTimer(d)
	} else {
		(*t).Stop()
		(*t).Reset(d)
	}
	return (*t).C
}

// ErrInvalidRate indicates a non-positive rate was passed to RateLimit.
var ErrInvalidRate = errors.New("automi: rate limit must be positive")

type overflowMode uint8

const (
	overflowBlock overflowMode = iota
	overflowDropOldest
	overflowDropNewest
)

type bufferConfig struct {
	mode overflowMode
}

// BufferOption configures Buffer and BufferDrop overflow behavior.
type BufferOption func(*bufferConfig)

// Block instructs Buffer to apply backpressure by blocking upstream when full (default).
func Block() BufferOption {
	return func(c *bufferConfig) {
		c.mode = overflowBlock
	}
}

// DropOldest instructs Buffer to overwrite the oldest queued item when full.
func DropOldest() BufferOption {
	return func(c *bufferConfig) {
		c.mode = overflowDropOldest
	}
}

// DropNewest instructs Buffer to discard incoming items when full.
func DropNewest() BufferOption {
	return func(c *bufferConfig) {
		c.mode = overflowDropNewest
	}
}

// Buffer decouples upstream production from downstream consumption with a bounded buffer of size.
func (s Stream[T]) Buffer(size int, opts ...BufferOption) Stream[T] {
	return s.BufferDrop(size, nil, opts...)
}

// BufferDrop behaves like Buffer and invokes onDrop with each discarded item under DropOldest or DropNewest.
func (s Stream[T]) BufferDrop(size int, onDrop func(T), opts ...BufferOption) Stream[T] {
	if size < 1 {
		size = 1
	}
	var cfg bufferConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.mode == overflowBlock {
		return s.bufferBlocking(size)
	}
	return s.bufferDropping(size, cfg.mode, onDrop)
}

func (s Stream[T]) bufferBlocking(size int) Stream[T] {
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			ch, wg := pumpStream(innerCtx, s, size)

			defer func() {
				cancel()
				wg.Wait()
			}()

			for {
				select {
				case msg, ok := <-ch:
					if !ok {
						if cerr := innerCtx.Err(); cerr != nil {
							var zero T
							yield(zero, cerr)
						}
						return
					}
					if msg.hasErr {
						var zero T
						yield(zero, msg.err)
						return
					}
					if !yield(msg.val, nil) {
						return
					}
				case <-innerCtx.Done():
					var zero T
					yield(zero, innerCtx.Err())
					return
				}
			}
		}
	}}
}

func (s Stream[T]) bufferDropping(size int, mode overflowMode, onDrop func(T)) Stream[T] {
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			var (
				mu        sync.Mutex
				ring      = make([]T, size)
				head      int
				count     int
				closed    bool
				streamErr error
			)
			notify := make(chan struct{}, 1)
			signal := func() {
				select {
				case notify <- struct{}{}:
				default:
				}
			}

			var wg sync.WaitGroup
			defer func() {
				cancel()
				wg.Wait()
			}()

			wg.Go(func() {
				var finalErr error
				defer func() {
					mu.Lock()
					closed = true
					if streamErr == nil {
						streamErr = finalErr
					}
					mu.Unlock()
					signal()
				}()

				for v, err := range s.iter(innerCtx) {
					if err != nil {
						finalErr = err
						return
					}

					var (
						dropped T
						hasDrop bool
					)
					mu.Lock()
					if count == size {
						hasDrop = true
						if mode == overflowDropOldest {
							dropped = ring[head]
							ring[head] = v
							head = (head + 1) % size
						} else {
							dropped = v
						}
					} else {
						tail := (head + count) % size
						ring[tail] = v
						count++
					}
					mu.Unlock()

					if hasDrop && onDrop != nil {
						onDrop(dropped)
					}
					signal()
				}
			})

			for {
				mu.Lock()
				if count > 0 {
					v := ring[head]
					var zero T
					ring[head] = zero
					head = (head + 1) % size
					count--
					mu.Unlock()
					if !yield(v, nil) {
						return
					}
					continue
				}
				done := closed
				serr := streamErr
				mu.Unlock()

				if done {
					if serr != nil {
						var zero T
						yield(zero, serr)
						return
					}
					if cerr := innerCtx.Err(); cerr != nil {
						var zero T
						yield(zero, cerr)
					}
					return
				}

				select {
				case <-notify:
				case <-innerCtx.Done():
					var zero T
					yield(zero, innerCtx.Err())
					return
				}
			}
		}
	}}
}

type rateConfig struct {
	burst int
}

// RateOption configures RateLimit burst allowance.
type RateOption func(*rateConfig)

// Burst sets the token bucket burst capacity for RateLimit.
func Burst(n int) RateOption {
	return func(c *rateConfig) {
		if n > 0 {
			c.burst = n
		}
	}
}

// RateLimit paces stream emission to at most perSec items per second using a token bucket.
func (s Stream[T]) RateLimit(perSec float64, opts ...RateOption) Stream[T] {
	if perSec <= 0 {
		return errStream[T](ErrInvalidRate)
	}
	cfg := rateConfig{burst: 1}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			capacity := float64(cfg.burst)
			tokens := capacity
			last := time.Now()
			var timer *time.Timer
			defer func() {
				if timer != nil {
					timer.Stop()
				}
			}()

			for v, err := range s.iter(ctx) {
				if err != nil {
					var zero T
					yield(zero, err)
					return
				}

				now := time.Now()
				if elapsed := now.Sub(last); elapsed > 0 {
					tokens = min(capacity, tokens+elapsed.Seconds()*perSec)
					last = now
				}

				if tokens >= 1.0 {
					tokens -= 1.0
				} else {
					wait := time.Duration((1.0 - tokens) / perSec * float64(time.Second))
					if wait <= 0 {
						wait = time.Nanosecond
					}
					select {
					case <-resetTimer(&timer, wait):
						tokens = 0
						last = time.Now()
					case <-ctx.Done():
						var zero T
						yield(zero, ctx.Err())
						return
					}
				}

				if !yield(v, nil) {
					return
				}
			}
		}
	}}
}

// Debounce emits an element only after d has elapsed without a subsequent upstream item,
// flushing any final pending item when upstream completes cleanly.
func (s Stream[T]) Debounce(d time.Duration) Stream[T] {
	if d <= 0 {
		return s
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			in, wg := pumpStream(innerCtx, s, 0)

			defer func() {
				cancel()
				wg.Wait()
			}()

			var (
				pending    T
				hasPending bool
				timer      *time.Timer
				timerCh    <-chan time.Time
			)

			stopTimer := func() {
				if timer != nil {
					timer.Stop()
					timerCh = nil
				}
			}
			defer stopTimer()

			flushPending := func() bool {
				stopTimer()
				if !hasPending {
					return true
				}
				val := pending
				var zero T
				pending = zero
				hasPending = false
				return yield(val, nil)
			}

			for {
				select {
				case msg, ok := <-in:
					if !ok {
						if !flushPending() {
							return
						}
						if cerr := innerCtx.Err(); cerr != nil {
							var zero T
							yield(zero, cerr)
						}
						return
					}
					if msg.hasErr {
						if !flushPending() {
							return
						}
						var zero T
						yield(zero, msg.err)
						return
					}
					pending = msg.val
					hasPending = true
					timerCh = resetTimer(&timer, d)
				case <-timerCh:
					timerCh = nil
					if !flushPending() {
						return
					}
				case <-innerCtx.Done():
					stopTimer()
					var zero T
					yield(zero, innerCtx.Err())
					return
				}
			}
		}
	}}
}

// Sample emits at most the most recently received element on each tick of interval d,
// flushing any final pending item when upstream completes cleanly.
// Values <= 0 return s unchanged.
func (s Stream[T]) Sample(d time.Duration) Stream[T] {
	if d <= 0 {
		return s
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			in, wg := pumpStream(innerCtx, s, 0)
			ticker := time.NewTicker(d)

			defer func() {
				ticker.Stop()
				cancel()
				wg.Wait()
			}()

			var (
				latest    T
				hasLatest bool
			)

			flushLatest := func() bool {
				if !hasLatest {
					return true
				}
				val := latest
				var zero T
				latest = zero
				hasLatest = false
				return yield(val, nil)
			}

			for {
				select {
				case msg, ok := <-in:
					if !ok {
						if !flushLatest() {
							return
						}
						if cerr := innerCtx.Err(); cerr != nil {
							var zero T
							yield(zero, cerr)
						}
						return
					}
					if msg.hasErr {
						if !flushLatest() {
							return
						}
						var zero T
						yield(zero, msg.err)
						return
					}
					latest = msg.val
					hasLatest = true
				case <-ticker.C:
					if !flushLatest() {
						return
					}
				case <-innerCtx.Done():
					var zero T
					yield(zero, innerCtx.Err())
					return
				}
			}
		}
	}}
}
