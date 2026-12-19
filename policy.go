package automi

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"
)

// ErrCircuitOpen is returned when a CircuitBreaker-wrapped Policy is open.
var ErrCircuitOpen = errors.New("automi: circuit breaker open")

type funcConfig struct {
	policy Policy
}

type tryConfig struct {
	policy Policy
}

type eachConfig struct {
	policy Policy
}

// FuncOption configures FromFunc and ToFunc callback execution.
type FuncOption interface {
	applyFunc(*funcConfig)
}

// TryOption configures TryMap callback execution.
type TryOption interface {
	applyTry(*tryConfig)
}

// EachOption configures Each callback execution.
type EachOption interface {
	applyEach(*eachConfig)
}

// ParOption configures ParMap and ParEach concurrency, ordering, buffering, and Policy execution.
type ParOption interface {
	applyPar(*parConfig)
}

// Policy composes context-scoped resilience wrappers (Timeout, Retry, CircuitBreaker)
// independently of item input and output types. The zero value is a valid pass-through no-op.
type Policy struct {
	run func(ctx context.Context, fn func(context.Context) error) error
}

// NewPolicy returns a zero pass-through Policy.
func NewPolicy() Policy {
	return Policy{}
}

func (p Policy) isZero() bool {
	return p.run == nil
}

func (p Policy) applyFunc(c *funcConfig) {
	c.policy = c.policy.combine(p)
}

func (p Policy) applyTry(c *tryConfig) {
	c.policy = c.policy.combine(p)
}

func (p Policy) applyEach(c *eachConfig) {
	c.policy = c.policy.combine(p)
}

func (p Policy) applyPar(c *parConfig) {
	c.policy = c.policy.combine(p)
}

func (p Policy) compose(outer func(context.Context, func(context.Context) error) error) Policy {
	if p.run == nil {
		return Policy{run: outer}
	}
	inner := p.run
	return Policy{run: func(ctx context.Context, fn func(context.Context) error) error {
		return outer(ctx, func(callCtx context.Context) error {
			return inner(callCtx, fn)
		})
	}}
}

func (p Policy) combine(other Policy) Policy {
	if p.run == nil {
		return other
	}
	if other.run == nil {
		return p
	}
	return p.compose(other.run)
}

// Do executes fn under p. A nil fn returns ErrNilFunc.
func (p Policy) Do(ctx context.Context, fn func(context.Context) error) error {
	if fn == nil {
		return ErrNilFunc
	}
	ctx = normalizeCtx(ctx)
	if p.run == nil {
		return fn(ctx)
	}
	return p.run(ctx, fn)
}

type retryConfig struct {
	jitter     float64
	maxDelay   time.Duration
	multiplier float64
	retryIf    func(error) bool
}

// RetryOption configures Policy.Retry backoff and error-matching behavior.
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

// Timeout bounds each invocation with a child context deadline of d.
// Values <= 0 return p unchanged.
func (p Policy) Timeout(d time.Duration) Policy {
	if d <= 0 {
		return p
	}
	return p.compose(func(ctx context.Context, fn func(context.Context) error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		tctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return fn(tctx)
	})
}

// Retry wraps execution with up to attempts total tries and exponential backoff.
func (p Policy) Retry(attempts int, initialBackoff time.Duration, opts ...RetryOption) Policy {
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

	return p.compose(func(ctx context.Context, fn func(context.Context) error) error {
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
				return cerr
			}

			err := fn(ctx)
			if err == nil {
				return nil
			}
			lastErr = err

			if attempt == attempts || !isRetryable(ctx, err, cfg.retryIf) {
				return err
			}

			wait := jitterDelay(delay, cfg.jitter, cfg.maxDelay)
			if wait > 0 {
				select {
				case <-resetTimer(&timer, wait):
				case <-ctx.Done():
					return ctx.Err()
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

		return lastErr
	})
}

type breakerState uint8

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

type circuitBreaker struct {
	mu            sync.Mutex
	state         breakerState
	failures      int
	openedAt      time.Time
	probeInFlight bool
	threshold     int
	resetAfter    time.Duration
}

func (cb *circuitBreaker) execute(ctx context.Context, fn func(context.Context) error) error {
	cb.mu.Lock()
	isProbe := false
	switch cb.state {
	case breakerOpen:
		if time.Since(cb.openedAt) < cb.resetAfter {
			cb.mu.Unlock()
			return ErrCircuitOpen
		}
		cb.state = breakerHalfOpen
		cb.probeInFlight = true
		isProbe = true
	case breakerHalfOpen:
		if cb.probeInFlight {
			cb.mu.Unlock()
			return ErrCircuitOpen
		}
		cb.probeInFlight = true
		isProbe = true
	}
	cb.mu.Unlock()

	completed := false
	defer func() {
		// Ensure a panic during a half-open probe does not leave probeInFlight stuck true.
		if !completed && isProbe {
			cb.mu.Lock()
			cb.state = breakerOpen
			cb.openedAt = time.Now()
			cb.probeInFlight = false
			cb.mu.Unlock()
		}
	}()

	err := fn(ctx)

	cb.mu.Lock()
	completed = true
	switch {
	case err == nil:
		cb.state = breakerClosed
		cb.failures = 0
		cb.probeInFlight = false
	case errors.Is(err, ErrSkip) || errors.Is(err, ErrStop) || ctx.Err() != nil:
		if isProbe {
			cb.probeInFlight = false
		}
	case isProbe:
		cb.state = breakerOpen
		cb.openedAt = time.Now()
		cb.probeInFlight = false
	default:
		cb.failures++
		if cb.failures >= cb.threshold {
			cb.state = breakerOpen
			cb.openedAt = time.Now()
		}
	}
	cb.mu.Unlock()

	return err
}

// CircuitBreaker wraps execution with a failure-threshold state machine.
// After threshold consecutive failures, calls fail fast with ErrCircuitOpen for resetAfter
// before allowing a single half-open probe. Copies of the returned Policy share the
// breaker; branching from an earlier base Policy allocates an independent breaker.
func (p Policy) CircuitBreaker(threshold int, resetAfter time.Duration) Policy {
	if threshold < 1 {
		threshold = 1
	}
	if resetAfter < 0 {
		resetAfter = 0
	}
	cb := &circuitBreaker{
		threshold:  threshold,
		resetAfter: resetAfter,
	}
	return p.compose(cb.execute)
}
