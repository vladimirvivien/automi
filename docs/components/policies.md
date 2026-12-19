# Policies & Resilience

`Policy` composes context-scoped resilience wrappers (`Timeout`, `Retry`, `CircuitBreaker`) independently of item input and output types. Pass a `Policy` directly to `FromFunc`, `TryMap`, `ParMap`, `Each`, `ParEach`, or `ToFunc`, or call `policy.Do(ctx, fn)` inside any callback.

![Three linked processing stages showing retry loop backoff, a circuit breaker shield gate, and a dead-letter side chute for failed items](../assets/images/concept-steps-resilience.png)

```go
type Policy struct { /* unexported fields */ }
```

The zero value `Policy{}` and `NewPolicy()` are valid pass-through no-ops. Every builder method returns a new immutable `Policy` wrapping the previous policy inside the new layer.

## Building and Applying a `Policy`

```go
apiPolicy := automi.NewPolicy().
	Timeout(2 * time.Second).
	Retry(3, 50*time.Millisecond, automi.Jitter(0.25), automi.MaxDelay(time.Second)).
	CircuitBreaker(5, 30*time.Second)

profiles := ids.ParMap(api.GetProfile, automi.Workers(8), apiPolicy)
sent := events.ParEach(webhook.Send, automi.Workers(4), apiPolicy)
err := sent.Into(ctx, automi.ToFunc(db.Insert, apiPolicy))
```

Order determines wrapper nesting. In the example above:

1. `Timeout(2s)` runs innermost, giving each attempt a fresh 2-second deadline.
2. `Retry(3, 50ms, ...)` retries transient errors and child timeouts up to three total attempts.
3. `CircuitBreaker(5, 30s)` runs outermost, counting a failure only when retries are exhausted.

Swap `.Timeout` and `.Retry` to enforce a single overall deadline across all attempts:

```go
overall := automi.NewPolicy().
	Retry(3, 50*time.Millisecond).
	Timeout(10 * time.Second)
```

### Shared vs. Independent Circuit Breakers

Each `.CircuitBreaker(...)` call allocates one thread-safe breaker state machine:

- **Copies of the returned `Policy` share breaker state** across workers and stages.
- **Branching from an earlier base `Policy`** creates independent breakers for unrelated dependencies.

```go
base := automi.NewPolicy().
	Timeout(2 * time.Second).
	Retry(3, 50*time.Millisecond)

userPolicy := base.CircuitBreaker(5, 30*time.Second)
billingPolicy := base.CircuitBreaker(5, 30*time.Second) // independent breaker
```

### Passing Multiple Policies to One Node

Option interfaces `FuncOption`, `TryOption`, `EachOption`, and `ParOption` accept one or more `Policy` values directly. Multiple policies passed to the same node compose in argument order: the first wraps closest to the callback and later policies wrap outside it.

```go
out := ids.TryMap(fetchProfile, base, automi.NewPolicy().CircuitBreaker(5, 30*time.Second))
```

### `FromFunc` and `io.EOF`

Inside `FromFunc(next, opts...)`, `io.EOF` translates to `ErrStop` before `Policy` evaluates the result. Clean stream termination never retries and never trips `CircuitBreaker`. Inside `TryMap`, `ParMap`, `Each`, `ParEach`, and `ToFunc`, `io.EOF` remains a normal error so transient dropped reads stay retryable.

### Why I/O Sources Omit `Policy`

`FromCSV`, `FromLines`, and `FromReader` wrap stateful `io.Reader` inputs that take no `context.Context`. A generic `Timeout` cannot interrupt a blocked `Read`, and `Retry` cannot replay a partially consumed byte stream or `*csv.ParseError`.

## Standalone Execution and Fallback Values

Use `(p Policy) Do(ctx context.Context, fn func(context.Context) error) error` for unit testing, standalone calls, or typed fallback values inside `TryMap` and `ParMap`:

```go
profileStep := func(ctx context.Context, id string) (Profile, error) {
	var profile Profile
	err := apiPolicy.Do(ctx, func(callCtx context.Context) error {
		var ferr error
		profile, ferr = fetchProfile(callCtx, id)
		return ferr
	})
	if err != nil {
		return cachedProfile(id), nil
	}
	return profile, nil
}
```

Passing a `nil` callback to `Do` returns `ErrNilFunc`. A `nil` `context.Context` normalizes to `context.Background()`.

## Resilience Method Contracts

### `Timeout`

`(p Policy) Timeout(d time.Duration) Policy` bounds each invocation with `context.WithTimeout(ctx, d)`. Values `<= 0` return `p` unchanged. If the parent context is already canceled, `Timeout` returns `ctx.Err()` before calling `fn`.

### `Retry`

`(p Policy) Retry(attempts int, initialBackoff time.Duration, opts ...RetryOption) Policy` executes up to `attempts` total tries (`attempts < 1` clamps to `1`; negative `initialBackoff` clamps to `0`). A single lazy `time.Timer` is reused across attempts and stopped cleanly when the context cancels during backoff.

`Retry` never retries `ErrSkip`, `ErrStop`, `ErrCircuitOpen`, `context.Canceled`, or errors returned after the parent context has canceled (`ctx.Err() != nil`). While the parent context remains active, child `context.DeadlineExceeded` errors from an inner `Timeout` remain retryable unless excluded by `RetryIf`.

| Option | Default | Behavior |
|---|---|---|
| `Multiplier(m float64)` | `2.0` | Scales delay by `m` after each attempt (ignored if `m <= 0`). |
| `MaxDelay(d time.Duration)` | unlimited | Caps backoff duration per retry attempt (ignored if `d <= 0`). |
| `Jitter(fraction float64)` | `0` | Applies symmetric random jitter in `[0, 1]` around delay before clamping to `MaxDelay`. |
| `RetryIf(pred func(error) bool)` | retry all others | Retries only when `pred(err)` returns `true`. |

### `CircuitBreaker`

`(p Policy) CircuitBreaker(threshold int, resetAfter time.Duration) Policy` guards calls with a three-state breaker (`threshold < 1` clamps to `1`; negative `resetAfter` clamps to `0`).

```mermaid
stateDiagram-v2
    [*] --> Closed
    Closed --> Open: threshold consecutive failures
    Open --> HalfOpen: resetAfter elapsed (1 probe allowed)
    Open --> Open: calls fail fast with ErrCircuitOpen
    HalfOpen --> Closed: probe succeeds
    HalfOpen --> Open: probe fails or panics
```

- `ErrSkip`, `ErrStop`, and canceled parent contexts (`ctx.Err() != nil`) do not increment the failure count or trip the breaker.
- While open before `resetAfter`, calls fail fast with `ErrCircuitOpen` without invoking `fn`.
- Once `resetAfter` elapses, one concurrent call enters as the half-open probe; competing calls receive `ErrCircuitOpen` until the probe finishes. A panic during a probe resets the probe flag and re-opens the breaker.

## Composing `Policy` with `Stream.ErrorInto`

When a pipeline mounts [typed auxiliary error routing](../reference/errors.md#errorinto-typed-auxiliary-error-routing) (`stream.ErrorInto(sink)`), `Policy` runs first inside `FromFunc`, `TryMap`, `ParMap`, `Each`, or `ParEach`. Errors recovered by `Retry` or replaced with a fallback inside `Do` stay inside the stage; only errors that escape the policy (such as exhausted retries or `ErrCircuitOpen`) reach matching `ErrorInto` sinks.
