# Options & Defaults

Every option constructor ignores invalid zero or negative arguments unless otherwise noted, preserving stage defaults. Passing a `nil` option value is safe and ignored.

## `FuncOption`, `TryOption`, `EachOption` (`FromFunc`, `ToFunc`, `TryMap`, `Each`)

| Option | Behavior |
|---|---|
| `Policy` | Wraps each callback invocation with `Timeout`, `Retry`, and `CircuitBreaker`. Multiple `Policy` values compose in argument order. Zero value `Policy{}` is a no-op. |

## `ParOption` (`Stream.ParMap`, `Stream.ParEach`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `Workers(n int)` | `max(runtime.GOMAXPROCS(0), 1)` | Ignored when `n <= 0` | Sets worker pool size. With `Workers(1)` and no `BufferSize`, `ParMap` and `ParEach` execute inline without goroutines. |
| `Ordered()` | Unordered | — | Reorders emitted items to match upstream input order using a bounded window. |
| `BufferSize(n int)` | Derived | Ignored when `n <= 0` | Unordered: sets `jobs` and `results` channel capacity (default `workers`). Ordered: sets max in-flight + pending window (default `max(workers*2, 16)`). |
| `Policy` | No-op | — | Wraps each item invocation inside the worker pool (before panic recovery). Multiple `Policy` values compose in argument order. |

## `RouteOption[T]` (`SinkRoute`)

| Option | Default | Invalid / Duplicate Rule | Behavior |
|---|---|---|---|
| `Route(key string, sink Sink[T])` | None | `nil` sink yields `ErrNilSink`; duplicate key yields `ErrDuplicateRoute` | Registers a named route sink with a bounded queue (`cap 16`). |
| `Fallback(sink Sink[T])` | None (`ErrUnknownRoute`) | `nil` sink yields `ErrNilSink` | Receives `Routes.Send` calls targeting unregistered keys. Excluded from `SendAll` and default broadcast. |
| `Router(fn func(context.Context, Routes[T], T) error)` | Broadcast to all registered routes | `nil` fn yields `ErrNilFunc` | Invoked per item to dispatch dynamically via `Routes.Send`, `Routes.SendAll`, and `Routes.Has`. |

## `BatchOption` (`Batch`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `MaxSize(n int)` | `1024` | Ignored when `n <= 0` | Maximum items per batch slice. |
| `MaxWait(d time.Duration)` | `0` (disabled) | Ignored when `d <= 0` | Maximum wait after the first buffered item before flushing a partial batch. Values `> 0` enable the async pump and timer path. |

## `BufferOption` (`Buffer`, `BufferDrop`)

| Option | Default | Behavior |
|---|---|---|
| `Block()` | Default | Blocks upstream when queue reaches `size`. |
| `DropOldest()` | — | Evicts oldest buffered item when full; invokes `onDrop(evicted)` if non-nil. |
| `DropNewest()` | — | Discards incoming item when full; invokes `onDrop(incoming)` if non-nil. |

`Buffer` and `BufferDrop` clamp `size < 1` to `1`.

## `RateOption` (`Stream.RateLimit`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `Burst(n int)` | `1` | Ignored when `n <= 0` | Sets token bucket capacity and initial token count. |

Passing `perSec <= 0` to `RateLimit` yields `ErrInvalidRate` on iteration.

## `RetryOption` (`Policy.Retry`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `Multiplier(m float64)` | `2.0` | Ignored when `m <= 0` | Exponential backoff factor applied between attempts. |
| `MaxDelay(d time.Duration)` | Unlimited (`0`) | Ignored when `d <= 0` | Caps computed delay before and after jitter. |
| `Jitter(fraction float64)` | `0` | Clamped to `[0, 1]` | Symmetric random jitter around delay: `delay * (1 ± fraction)`. |
| `RetryIf(pred func(error) bool)` | Retry non-terminal errors | `nil` resets to default | Retries only when `pred(err)` returns `true`. Does not override skip, stop, context, or circuit exclusions. |

`Retry` clamps `attempts < 1` to `1` and `initialBackoff < 0` to `0`.

## `ChanOption` (`ToChan`)

| Option | Default | Behavior |
|---|---|---|
| `CloseOnDone()` | Keep channel open | Closes target channel via `defer` when `Consume` exits. |

## `CSVOption` (`FromCSV`, `ToCSV`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `Comma(r rune)` | `','` | Ignored when `r <= 0` | Sets CSV field delimiter rune (`FromCSV` and `ToCSV`). |
| `SkipHeader()` | Emit first row | — | Discards the first non-empty record before yielding rows (`FromCSV` only). |

## `LinesOption` (`FromLines`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `MaxLineSize(n int)` | `bufio.Scanner` default (`64 KiB`) | Ignored when `n <= 0` | Sets maximum line token length in bytes accepted by `FromLines`. |

## `ReaderOption` (`FromReader`)

| Option | Default | Invalid / Clamping Rule | Behavior |
|---|---|---|---|
| `ChunkSize(n int)` | `32 * 1024` (32 KiB) | Ignored when `n <= 0` | Sets maximum chunk size in bytes per emitted slice. |

## Fixed Threshold Defaults on Methods

| Primitive | Parameter | Default / Clamping Rule |
|---|---|---|
| `Take` | `n int` | Values `<= 0` return an empty stream without iterating upstream. |
| `Drop` | `n int` | Values `<= 0` return the stream unchanged. |
| `Debounce` | `d time.Duration` | Values `<= 0` return the stream unchanged. |
| `Sample` | `d time.Duration` | Values `<= 0` return the stream unchanged. |
| `Policy.Timeout` | `d time.Duration` | Values `<= 0` return the policy unchanged. |
| `Policy.CircuitBreaker` | `threshold int`, `resetAfter time.Duration` | `threshold < 1` clamps to `1`; `resetAfter < 0` clamps to `0`. |
