# Errors & Cancellation

## Sentinel Errors

| Variable | Message | Returned / Emitted By |
|---|---|---|
| `ErrSkip` | `"automi: skip item"` | User callbacks (`FromFunc`, `FromSeq2`, `TryMap`, `TryFlatMap`, `ParMap`, `Each`, `ParEach`, `ToFunc`, `Router`) to drop an item without halting the pipeline. |
| `ErrStop` | `"automi: stop stream"` | User callbacks (`FromFunc`, `FromSeq2`, `TryMap`, `TryFlatMap`, `ParMap`, `Each`, `ParEach`, `ToFunc`, `Router`) to end the stream cleanly early without returning an error. |
| `ErrNilSource` | `"automi: nil source"` | `From(nil)` |
| `ErrNilSink` | `"automi: nil sink"` | `Into(ctx, nil)`, `ToSlice(nil)`, `ToChan(nil)`, `SinkFunc[T](nil).Consume(...)`, `SinkIsolate(nil, ...)`, `Route(k, nil)`, `Fallback(nil)` |
| `ErrNilFunc` | `"automi: nil function"` | `FromFunc`, `Filter`, `TakeWhile`, `DropWhile`, `Dedup`, `Tap`, `Each`, `Map`, `Scan`, `TryMap`, `FlatMap`, `TryFlatMap`, `Through`, `ParMap`, `ParEach`, `Reduce`, `GroupBy`, `ToFunc`, `SinkStream`, `Router`, `Policy.Do` |
| `ErrNilReader` | `"automi: nil reader"` | `FromCSV(nil)`, `FromLines(nil)`, `FromReader(nil)` |
| `ErrNilWriter` | `"automi: nil writer"` | `ToCSV(nil)`, `ToWriter(nil)` |
| `ErrCircuitOpen` | `"automi: circuit breaker open"` | `Policy.CircuitBreaker` while the breaker is open or a single half-open probe is already active |
| `ErrInvalidRate` | `"automi: rate limit must be positive"` | `RateLimit(perSec)` with `perSec <= 0` |
| `ErrUnknownRoute` | `"automi: unknown route"` | `Routes.Send` when the key is unregistered and no `Fallback` sink is configured |
| `ErrDuplicateRoute` | `"automi: duplicate route"` | `SinkRoute` when `Route` registers the same key more than once |

## `ErrSkip` Contract

`ErrSkip` uses `errors.Is(err, ErrSkip)` matching across all stages:

- **`FromSeq2`, `FromFunc`**: Drops item and pulls next item.
- **`TryMap`, `TryFlatMap`, `Each`, `ParMap`, `ParEach`**: Drops item; in `Ordered()` mode, advances sequence tracking cleanly.
- **`ToFunc`, `SinkRoute` `Router`**: Ignores `ErrSkip` for the item and continues.
- **`Policy.Retry`**: Never retries `ErrSkip`.
- **`Policy.CircuitBreaker`**: Does not increment failure counter or trip breaker; clears `probeInFlight` if a half-open probe returns `ErrSkip`.

## `ErrStop` Contract

`ErrStop` uses `errors.Is(err, ErrStop)` matching to signal clean early completion (no error returned to the terminal):

- **`FromSeq2`, `FromFunc`, `TryMap`, `TryFlatMap`, `Each`**: Stops iteration cleanly and triggers upstream unwinding. In `FromFunc` with a `Policy`, `io.EOF` is translated to `ErrStop` before policy evaluation so clean stream EOF never retries or trips `CircuitBreaker`.
- **`ParMap`, `ParEach` (serial, unordered, `Ordered()`)**: Cancels sibling workers and awaits teardown cleanly. In `Ordered()` mode, items prior to the lowest `ErrStop` sequence index emit in order before stopping.
- **`ToFunc`, `SinkRoute` `Router`**: Stops consumption cleanly and drains/tears down active route sinks.
- **`Policy.Retry`**: Never retries `ErrStop`.
- **`Policy.CircuitBreaker`**: Does not increment failure counter or trip breaker; clears `probeInFlight` if a half-open probe returns `ErrStop`.

## Route Error Wrapping (`SinkRoute`)

Non-cancellation errors returned by named route sinks or `Fallback` are wrapped with route context while preserving `errors.Is` and `errors.As`:

- Named route: `automi: route "<key>": <err>`
- Fallback sink: `automi: fallback route: <err>`

Wrap an optional or non-critical destination with `SinkIsolate` to log and suppress sink-owned failures without canceling sibling routes.

## Worker Panic Recovery

`ParMap` and `ParEach` (`Workers(1)` inline fast-path, unordered, and ordered) wrap callback invocations (including `Policy` execution) in `recover()`.

A panic converts to an error formatted as:

```text
automi: worker panic: <recovered value>
```

Concurrent stages then cancel their child context, await sibling worker exit, and deliver the panic error to the terminal caller. `Policy.CircuitBreaker` guards half-open probe state with a `defer` so a panic during a probe re-opens the breaker rather than leaving probes permanently blocked.

## `ErrorInto` Typed Auxiliary Error Routing

`(s Stream[T]) ErrorInto[E error](sink Sink[E]) Stream[T]` attaches a typed auxiliary sink that intercepts recoverable per-item errors across stages upstream of `ErrorInto` while keeping the main `Stream[T]` pure:

- **Typed triage and stacking (`errors.As`):** Each `ErrorInto` matches errors of type `E` (including wrapped errors via `errors.As`). Stack multiple `ErrorInto` mounts from specific to general (such as `Sink[*csv.ParseError]`, then `Sink[*ValidationErr]`, and optionally `Sink[error]` as a catch-all); the first matching sink receives the error on its bounded serialized channel (`cap 16`, race-free across `ParMap` and `ParEach` workers) and the producing stage continues via `ErrSkip`. Unmatched errors continue fail-fast.
- **Upstream scoping and `Policy` precedence:** `ErrorInto` governs only stages upstream of its mount point. Inside a stage, `Policy` (`Timeout`, `Retry`, `CircuitBreaker`) runs first; only errors that escape the policy reach `ErrorInto`.
- **Routable stages vs. fail-fast boundaries:**
  - **Routed per-item errors:** `FromCSV` data-row `*csv.ParseError`, `FromFunc`, `FromSeq2`, `TryMap`, `TryFlatMap`, `Each`, `ParMap`, and `ParEach` (serial, unordered, and `Ordered()`, advancing sequence tracking like `ErrSkip`).
  - **Always fail-fast (never routed or suppressed):** wiring errors (`ErrNilSource`, `ErrNilSink`, `ErrNilFunc`, `ErrNilReader`, `ErrNilWriter`, `ErrInvalidRate`), worker panics (`ParMap`, `ParEach`), parent context cancellation (`ctx.Err()`), `FromCSV` header errors under `SkipHeader()`, and unresumable I/O read failures (`FromReader`, `FromLines`, non-parse `FromCSV` errors).
- **Nested-stream isolation:** User callbacks (`TryMap`, `TryFlatMap`, `Each`, `ParMap`, `ParEach`, `FromFunc`) execute with the internal router context cleared so independent pipelines created inside a callback fail fast normally instead of being hijacked by an outer `ErrorInto`.
- **Lifecycle, flush, isolation, and error budgets:** On clean completion or upstream error, `ErrorInto` closes its error channel and waits for `sink` to drain so `SinkStream` pipelines flush pending items (`Batch`, `ToCSV`). Any non-nil error returned by `sink` cancels the main stream and is returned unless wrapped with `SinkIsolate` (or `SinkStream` with `BufferDrop` to shed overflow). If `sink` exits cleanly early (such as `errs.Take(n)`), subsequent routed errors return `ErrStop` to stop the main stream cleanly as an error budget. Early downstream termination (`Take`, `break` in `All`, or a downstream stage error) closes the error channel, flushes already-queued errors, and awaits `sink` teardown with zero leaked goroutines.

## Context Normalization and Cancellation Guarantees

- **Nil context:** Terminals (`Into`, `Collect`, `First`, `Count`, `Reduce`, `GroupBy`, `All`), `Policy.Do`, and `SinkFunc.Consume` treat a `nil` `context.Context` as `context.Background()`.
- **Pre-canceled contexts:** `FromSlice`, `FromChan`, `FromSeq`, `FromSeq2`, `FromFunc`, `FromCSV`, `FromLines`, `FromReader`, `Concat`, `ToChan`, `Policy.Timeout`, `Policy.Retry`, `Routes.Send`, and `Routes.SendAll` check `ctx.Err()` before blocking or issuing side effects.
- **Sibling teardown (`errgroup` semantics):**
  - `ParMap`, `ParEach`, timed `Batch`, `Buffer`/`BufferDrop`, `Debounce`, `Sample`, `Merge`, `Zip`, and `SinkRoute` run background workers under `context.WithCancel(ctx)`.
  - First non-skip, non-stop error, upstream error, consumer error, or early loop exit cancels the child context and waits via `sync.WaitGroup.Wait()` (or pull stoppers in `Zip`) before returning.
  - Even if workers swallow cancellation and return `ErrSkip` on shutdown, `ParMap`, `ParEach`, `Buffer`, `Debounce`, `Sample`, timed `Batch`, and `Merge` still propagate non-nil `innerCtx.Err()`.
