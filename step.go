package automi

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

// ErrCircuitOpen is returned when a CircuitBreaker-wrapped Step is open.
var ErrCircuitOpen = errors.New("automi: circuit breaker open")

// Step represents a fallible per-item transform that composes resilience policies and sequential step chains.
type Step[In, Out any] func(context.Context, In) (Out, error)

// Do wraps a fallible function as a composable Step.
func Do[In, Out any](fn func(context.Context, In) (Out, error)) Step[In, Out] {
	if fn == nil {
		return func(context.Context, In) (Out, error) {
			var zero Out
			return zero, ErrNilFunc
		}
	}
	return fn
}

// DoErr wraps a side-effect callback into a composable Step.
func DoErr[T any](fn func(context.Context, T) error) Step[T, struct{}] {
	if fn == nil {
		return func(context.Context, T) (struct{}, error) {
			return struct{}{}, ErrNilFunc
		}
	}
	return func(ctx context.Context, in T) (struct{}, error) {
		return struct{}{}, fn(ctx, in)
	}
}

// Run executes the step and discards its output value, adapting Step for Each, ParEach, and ToFunc.
func (st Step[In, Out]) Run(ctx context.Context, in In) error {
	if st == nil {
		return ErrNilFunc
	}
	_, err := st(ctx, in)
	return err
}

type retryConfig struct {
	jitter     float64
	maxDelay   time.Duration
	multiplier float64
	retryIf    func(error) bool
}

// RetryOption configures Step.Retry backoff and error-matching behavior.
type RetryOption func(*retryConfig)

// Jitter applies symmetric random jitter in [0, 1] around each backoff delay.
func Jitter(fraction float64) RetryOption {
	return func(c *retryConfig) {
		c.jitter = min(max(fraction, 0), 1)
	}
}

// MaxDelay caps the backoff delay between retry attempts.
func MaxDelay(d time.Duration) RetryOption {
	return func(c *retryConfig) {
		if d > 0 {
			c.maxDelay = d
		}
	}
}

// Multiplier sets the exponential growth factor applied after each failed attempt.
func Multiplier(m float64) RetryOption {
	return func(c *retryConfig) {
		if m > 0 {
			c.multiplier = m
		}
	}
}

// RetryIf restricts retries to errors for which pred returns true.
func RetryIf(pred func(error) bool) RetryOption {
	return func(c *retryConfig) {
		c.retryIf = pred
	}
}

func isRetryable(ctx context.Context, err error, pred func(error) bool) bool {
	if errors.Is(err, ErrSkip) ||
		errors.Is(err, ErrStop) ||
		errors.Is(err, ErrCircuitOpen) {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if pred != nil {
		return pred(err)
	}
	return true
}

func jitterDelay(base time.Duration, fraction float64, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	d := base
	if maxDelay > 0 && d > maxDelay {
		d = maxDelay
	}
	if fraction > 0 {
		scale := 1 + fraction*(2*rand.Float64()-1)
		d = max(time.Duration(float64(d)*scale), 0)
		if maxDelay > 0 && d > maxDelay {
			d = maxDelay
		}
	}
	return d
}

// Retry executes the step up to attempts total executions with exponential backoff.
func (st Step[In, Out]) Retry(attempts int, initialBackoff time.Duration, opts ...RetryOption) Step[In, Out] {
	if attempts < 1 {
		attempts = 1
	}
	if initialBackoff < 0 {
		initialBackoff = 0
	}
	cfg := retryConfig{multiplier: 2.0}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	return func(ctx context.Context, in In) (Out, error) {
		if st == nil {
			var zero Out
			return zero, ErrNilFunc
		}
		ctx = normalizeCtx(ctx)
		delay := initialBackoff
		var lastErr error
		var timer *time.Timer
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()

		for attempt := 1; attempt <= attempts; attempt++ {
			if cerr := ctx.Err(); cerr != nil {
				var zero Out
				return zero, cerr
			}

			out, err := st(ctx, in)
			if err == nil {
				return out, nil
			}
			lastErr = err

			if attempt == attempts || !isRetryable(ctx, err, cfg.retryIf) {
				var zero Out
				return zero, err
			}

			wait := jitterDelay(delay, cfg.jitter, cfg.maxDelay)
			if wait > 0 {
				select {
				case <-resetTimer(&timer, wait):
				case <-ctx.Done():
					var zero Out
					return zero, ctx.Err()
				}
			}

			if delay > 0 {
				next := time.Duration(float64(delay) * cfg.multiplier)
				if cfg.maxDelay > 0 && next > cfg.maxDelay {
					next = cfg.maxDelay
				}
				delay = next
			}
		}

		var zero Out
		return zero, lastErr
	}
}

type breakerState uint8

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

// CircuitBreaker wraps the step with a failure-threshold state machine.
// After threshold consecutive failures, calls fail fast with ErrCircuitOpen for resetAfter
// before allowing a single half-open probe.
func (st Step[In, Out]) CircuitBreaker(threshold int, resetAfter time.Duration) Step[In, Out] {
	if threshold < 1 {
		threshold = 1
	}
	if resetAfter < 0 {
		resetAfter = 0
	}

	var (
		mu            sync.Mutex
		state         = breakerClosed
		failures      int
		openedAt      time.Time
		probeInFlight bool
	)

	return func(ctx context.Context, in In) (Out, error) {
		if st == nil {
			var zero Out
			return zero, ErrNilFunc
		}

		mu.Lock()
		isProbe := false
		switch state {
		case breakerOpen:
			if time.Since(openedAt) < resetAfter {
				mu.Unlock()
				var zero Out
				return zero, ErrCircuitOpen
			}
			state = breakerHalfOpen
			probeInFlight = true
			isProbe = true
		case breakerHalfOpen:
			if probeInFlight {
				mu.Unlock()
				var zero Out
				return zero, ErrCircuitOpen
			}
			probeInFlight = true
			isProbe = true
		}
		mu.Unlock()

		completed := false
		defer func() {
			// Ensure a panic during a half-open probe does not wedge probeInFlight forever.
			if !completed && isProbe {
				mu.Lock()
				state = breakerOpen
				openedAt = time.Now()
				probeInFlight = false
				mu.Unlock()
			}
		}()

		out, err := st(ctx, in)

		mu.Lock()
		completed = true
		switch {
		case err == nil:
			state = breakerClosed
			failures = 0
			probeInFlight = false
		case errors.Is(err, ErrSkip) || errors.Is(err, ErrStop) || ctx.Err() != nil:
			if isProbe {
				probeInFlight = false
			}
		case isProbe:
			state = breakerOpen
			openedAt = time.Now()
			probeInFlight = false
		default:
			failures++
			if failures >= threshold {
				state = breakerOpen
				openedAt = time.Now()
			}
		}
		mu.Unlock()

		if err != nil {
			var zero Out
			return zero, err
		}
		return out, nil
	}
}

// OnError intercepts non-skip errors returned by the step and routes them to handler
// along with the typed input item. Returning nil or ErrSkip drops the item and continues.
func (st Step[In, Out]) OnError(handler func(context.Context, In, error) error) Step[In, Out] {
	return func(ctx context.Context, in In) (Out, error) {
		if st == nil {
			var zero Out
			return zero, ErrNilFunc
		}
		out, err := st(ctx, in)
		if err == nil || errors.Is(err, ErrSkip) || errors.Is(err, ErrStop) || handler == nil {
			return out, err
		}
		if herr := handler(ctx, in, err); herr != nil && !errors.Is(herr, ErrSkip) {
			var zero Out
			return zero, herr
		}
		var zero Out
		return zero, ErrSkip
	}
}

// Timeout bounds each execution of st with a child context deadline of d.
// Values <= 0 return st unchanged.
func (st Step[In, Out]) Timeout(d time.Duration) Step[In, Out] {
	if st == nil {
		return func(context.Context, In) (Out, error) {
			var zero Out
			return zero, ErrNilFunc
		}
	}
	if d <= 0 {
		return st
	}
	return func(ctx context.Context, in In) (Out, error) {
		ctx = normalizeCtx(ctx)
		if cerr := ctx.Err(); cerr != nil {
			var zero Out
			return zero, cerr
		}
		tctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return st(tctx, in)
	}
}

// Recover intercepts non-skip, non-stop errors returned by st and invokes fn
// to supply a fallback output value, return ErrSkip or ErrStop, or propagate an error.
func (st Step[In, Out]) Recover(fn func(context.Context, In, error) (Out, error)) Step[In, Out] {
	return func(ctx context.Context, in In) (Out, error) {
		if st == nil {
			var zero Out
			return zero, ErrNilFunc
		}
		out, err := st(ctx, in)
		if err == nil || errors.Is(err, ErrSkip) || errors.Is(err, ErrStop) || fn == nil {
			return out, err
		}
		return fn(ctx, in, err)
	}
}

// Then chains next after st into a single composite Step, short-circuiting on any error or ErrSkip.
func (st Step[In, Out]) Then[Next any](next func(context.Context, Out) (Next, error)) Step[In, Next] {
	if st == nil || next == nil {
		return func(context.Context, In) (Next, error) {
			var zero Next
			return zero, ErrNilFunc
		}
	}
	return func(ctx context.Context, in In) (Next, error) {
		ctx = normalizeCtx(ctx)
		if cerr := ctx.Err(); cerr != nil {
			var zero Next
			return zero, cerr
		}
		mid, err := st(ctx, in)
		if err != nil {
			var zero Next
			return zero, err
		}
		if cerr := ctx.Err(); cerr != nil {
			var zero Next
			return zero, cerr
		}
		return next(ctx, mid)
	}
}

// Chain composes steps sequentially from left to right into a single Step,
// short-circuiting on the first non-nil error or ErrSkip.
func Chain[T any](steps ...Step[T, T]) Step[T, T] {
	if len(steps) == 0 {
		return func(ctx context.Context, in T) (T, error) {
			if ctx != nil {
				if cerr := ctx.Err(); cerr != nil {
					var zero T
					return zero, cerr
				}
			}
			return in, nil
		}
	}
	for _, st := range steps {
		if st == nil {
			return func(context.Context, T) (T, error) {
				var zero T
				return zero, ErrNilFunc
			}
		}
	}
	if len(steps) == 1 {
		return steps[0]
	}
	cloned := slices.Clone(steps)
	return func(ctx context.Context, in T) (T, error) {
		ctx = normalizeCtx(ctx)
		cur := in
		for _, st := range cloned {
			if cerr := ctx.Err(); cerr != nil {
				var zero T
				return zero, cerr
			}
			var err error
			cur, err = st(ctx, cur)
			if err != nil {
				var zero T
				return zero, err
			}
		}
		return cur, nil
	}
}
