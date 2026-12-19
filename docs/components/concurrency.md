# Bounded Concurrency

Automi executes concurrent transforms and side-effect stages with bounded worker pools, child-context sibling cancellation, and recovered worker panics. Both `ParMap` and `ParEach` are lazy intermediate stages returning a `Stream`.

![One incoming stream fanning across four parallel worker lanes before converging into a timed batch collector](../assets/images/concept-concurrency-batch.png)

See [API Enrichment & DLQ](../examples/api-enrichment.md) for ordered `ParMap` usage and [Alerts, SinkRoute & ParEach](../examples/webhook-fanout.md) for concurrent `ParEach` dispatch.

## `ParMap` — Concurrent Per-Item Transform

`(s Stream[T]) ParMap[U any](fn func(context.Context, T) (U, error), opts ...ParOption) Stream[U]` fans items across a fixed pool of worker goroutines. Passing `nil` yields `ErrNilFunc`.

## `ParEach` — Concurrent Per-Item Side Effects

`(s Stream[T]) ParEach(fn func(context.Context, T) error, opts ...ParOption) Stream[T]` mirrors `ParMap` for fallible side effects, forwarding each item unchanged downstream once `fn` returns `nil`. Passing `nil` yields `ErrNilFunc`.

Because `ParEach` returns `Stream[T]`, it composes with `ErrorInto`, downstream transforms, and any terminal sink (use `.Into(ctx, automi.Discard[T]())` when no downstream sink is needed):

```go
err := automi.FromSlice(webhooks).
	ParEach(func(ctx context.Context, url string) error {
		return sendWebhook(ctx, url)
	}, automi.Workers(8), webhookPolicy).
	ErrorInto(failedWebhookSink).
	Into(ctx, automi.Discard[string]())
```

### Shared `ParOption` Reference

| Option | Default | Effect |
|---|---|---|
| `Workers(n int)` | `max(runtime.GOMAXPROCS(0), 1)` | Sets worker goroutine count (values `<= 0` keep default). |
| `Ordered()` | unordered | Emits outputs in original input sequence using a bounded in-flight window. |
| `BufferSize(n int)` | derived | Sets job/result channel buffer in unordered mode, or max in-flight window (`max(workers*2, 16)` default) in ordered mode. |
| `Policy` | no-op | Wraps each item invocation inside the worker pool (before panic recovery). Multiple `Policy` values compose in argument order. |

### Serial Fast-Path (`Workers(1)`)

When `ParMap` or `ParEach` resolves to `Workers(1)` and `BufferSize` is not set, Automi bypasses channel allocation and goroutine creation and runs `fn` inline inside the pull iterator.

```go
// Runs inline with zero goroutines when cfg.Workers == 1,
// or launches cfg.Workers goroutines when cfg.Workers > 1.
out := stream.ParMap(enrich, automi.Workers(cfg.Workers), automi.Ordered(), apiPolicy)
```

To keep asynchronous channel decoupling with a single worker, pass `BufferSize(n)` alongside `Workers(1)`:

```go
decoupled := stream.ParMap(fn, automi.Workers(1), automi.BufferSize(16))
```

### Ordering and Memory Bounds

- **Unordered (default):** Emits each result as soon as its worker finishes, minimizing latency when per-item durations vary. Channel capacity is `BufferSize` if set, otherwise `workers`.
- **Ordered (`Ordered()`):** Caps total in-flight plus pending reordered items via a semaphore sized to `BufferSize` if set, or `max(workers*2, 16)` by default. Head-of-line stalls block upstream feeding cleanly once the window fills instead of growing maps unboundedly.

### Errors, `ErrSkip`, `ErrStop`, and Panics

- Returning `ErrSkip` drops that item cleanly (even in `Ordered()` mode, advancing sequence numbers without stalling later items).
- Returning `ErrStop` ends the stream cleanly without error. In `Ordered()` mode, items before the lowest `ErrStop` sequence index emit in order before stopping and canceling siblings.
- A non-skip, non-stop error routes through upstream-scoped `ErrorInto` sinks; unmatched errors and recovered panics (`automi: worker panic: <val>`) cancel sibling workers, await full goroutine teardown, and halt the stream with the error.
- Parent context cancellation propagates cleanly even if a worker handles `<-ctx.Done()` by returning `ErrSkip`.

Use `ParMap` when downstream stages need transformed outputs; use `ParEach` when downstream stages keep the original item type `T`.
