package automi

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"
)

// ErrCircuitOpen is returned when a CircuitBreaker-wrapped Step is open.
var ErrCircuitOpen = errors.New("automi: circuit breaker open")

// Step represents a fallible per-item transform that composes resilience policies.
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
		if fraction < 0 {
			fraction = 0
		} else if fraction > 1 {
			fraction = 1
		}
		c.jitter = fraction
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

func isRetryable(err error, pred func(error) bool) bool {
	if errors.Is(err, ErrSkip) ||
		errors.Is(err, ErrCircuitOpen) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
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
		d = time.Duration(float64(d) * scale)
		if d < 0 {
			d = 0
		}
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
		delay := initialBackoff
		var lastErr error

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

			if attempt == attempts || !isRetryable(err, cfg.retryIf) {
				var zero Out
				return zero, err
			}

			wait := jitterDelay(delay, cfg.jitter, cfg.maxDelay)
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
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
		case errors.Is(err, ErrSkip) || ctx.Err() != nil:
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
		if err == nil || errors.Is(err, ErrSkip) || handler == nil {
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
