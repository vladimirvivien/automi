# Sinks & Terminals

Terminal methods drive execution on a lazy `Stream[T]`. Every terminal takes a `context.Context` (`nil` defaults to `context.Background()`) and blocks until completion, error, or cancellation, except `All`, which exposes `iter.Seq2[T, error]` directly.

Sinks follow a two-tier naming scheme: leaf sinks use `To*` plus `Discard`, while higher-order sink combinators use `Sink*`.

See [Alerts, SinkRoute & ParEach](../examples/webhook-fanout.md) and [Stream Reconciliation](../examples/reconciliation.md) for complete programs combining multiple sinks and terminal aggregations.

## Leaf Sinks (`To*` and `Discard`)

Pass leaf sinks to `Into`, `ErrorInto`, `SinkRoute`, or `SinkStream`.

### `ToSlice`

`ToSlice[T any](dst *[]T) Sink[T]` appends received items into `*dst`. Passing a `nil` pointer returns `ErrNilSink`.

```go
var results []AuditRow
err := stream.Into(ctx, automi.ToSlice(&results))
```

### `ToChan`

`ToChan[T any](ch chan<- T, opts ...ChanOption) Sink[T]` forwards items onto `ch` while honoring `ctx.Done()`. Passing a `nil` channel returns `ErrNilSink`.

| Option | Effect |
|---|---|
| `CloseOnDone()` | Closes `ch` via `defer` when consumption completes or exits on error. |

```go
err := alerts.Into(ctx, automi.ToChan(alertCh, automi.CloseOnDone()))
```

### `ToFunc`

`ToFunc[T any](fn func(context.Context, T) error, opts ...FuncOption) Sink[T]` invokes `fn(ctx, v)` per item. Returning `ErrSkip` is ignored cleanly; returning `ErrStop` stops consumption cleanly without an error; any other error aborts consumption. Pass a [`Policy`](policies.md) via `opts` to apply `Timeout`, `Retry`, and `CircuitBreaker`. Passing `nil` returns `ErrNilFunc`.

```go
err := batches.Into(ctx, automi.ToFunc(func(ctx context.Context, b []Record) error {
	return store.InsertBatch(ctx, b)
}, dbPolicy))
```

### `ToWriter`

`ToWriter[T ~[]byte | ~string](w io.Writer) Sink[T]` writes `string` or `[]byte` stream elements directly to `w` (using zero-copy `io.WriteString` for strings). Passing `nil` returns `ErrNilWriter`.

```go
err := formattedLines.Into(ctx, automi.ToWriter[string](os.Stdout))
```

### `ToCSV`

`ToCSV(w io.Writer, opts ...CSVOption) Sink[[]string]` writes `[]string` rows as CSV to `w` and flushes on completion or error. Supports `Comma(r rune)` (defaults to `,`). Passing `nil` returns `ErrNilWriter`.

```go
err := orderRows.Into(ctx, automi.ToCSV(file, automi.Comma('\t')))
```

### `Discard`

`Discard[T any]() Sink[T]` consumes all stream elements and returns the first stream error, if any. Use `Discard` to execute pipelines driven for upstream side effects such as `Tap`, `Each`, or `ParEach`.

```go
err := stream.
	ParEach(publishEvent, automi.Workers(4), apiPolicy).
	Into(ctx, automi.Discard[Event]())
```

---

## Sink Combinators (`Sink*`)

Higher-order sinks compose pipelines, isolate failures, and route or broadcast items across multiple sinks.

### `SinkStream`

`SinkStream[T any](fn func(context.Context, Stream[T]) error) Sink[T]` adapts a secondary Automi pipeline directly into a `Sink[T]`, handling transforms (`Map`), batching (`Batch`), pacing (`RateLimit`), and overflow buffering (`BufferDrop`) without touching `iter.Seq2`. Returns `ErrNilFunc` when `fn == nil`.

```go
errBatchSink := automi.SinkStream(func(ctx context.Context, errs automi.Stream[error]) error {
	return automi.Batch(errs.RateLimit(50, automi.Burst(10)), automi.MaxSize(64)).
		Into(ctx, dlqBatchSink)
})

err := stream.ErrorInto(errBatchSink).Into(ctx, primarySink)
```

### `SinkIsolate`

`SinkIsolate[T any](sink Sink[T], onErr func(error)) Sink[T]` runs `sink` and routes sink-owned failures to `onErr` (if non-nil) while draining remaining items cleanly. Inside `SinkRoute`, healthy sibling sinks continue running; inside `ErrorInto`, the primary stream continues even when an error sink fails. `ErrNilSink`, upstream stream errors, and parent `ctx.Err()` are preserved.

```go
isolatedLog := automi.SinkStream(func(ctx context.Context, s automi.Stream[Event]) error {
	return s.BufferDrop(256, nil, automi.DropOldest()).
		Into(ctx, automi.SinkIsolate(automi.ToFunc(writeAuditLog), func(err error) {
			slog.Warn("audit sink dropped failure", "err", err)
		}))
})
```

### `SinkRoute`

`SinkRoute[T any](opts ...RouteOption[T]) Sink[T]` distributes items concurrently across string-keyed route sinks, each backed by its own goroutine and bounded channel (`cap 16`).

```go
func SinkRoute[T any](opts ...RouteOption[T]) Sink[T]

func Route[T any](key string, sink Sink[T]) RouteOption[T]
func Fallback[T any](sink Sink[T]) RouteOption[T]
func Router[T any](fn func(context.Context, Routes[T], T) error) RouteOption[T]
```

`Routes[T]` provides read-only delivery access inside `Router` (a zero value is safe to inspect and returns `ErrUnknownRoute` from `Send`):

- `(r Routes[T]) Has(key string) bool` — reports whether `key` is a registered route (excluding `Fallback`).
- `(r Routes[T]) Send(key string, item T) error` — sends to the named route, to `Fallback` when unregistered, or returns `ErrUnknownRoute` when no `Fallback` is configured.
- `(r Routes[T]) SendAll(item T) error` — broadcasts to all registered routes in registration order (excluding `Fallback`).

Contracts:

- **Default broadcast:** Omitting `Router` broadcasts every item to all registered routes.
- **Validation:** `Route(k, nil)` and `Fallback(nil)` yield `ErrNilSink`; `Router(nil)` yields `ErrNilFunc`; duplicate route keys yield `ErrDuplicateRoute`.
- **Empty configuration:** Zero registered routes with no `Fallback` and no `Router` drains upstream like `Discard[T]()`.
- **Router sentinels:** Returning `ErrSkip` drops the item; returning `ErrStop` drains active routes and finishes cleanly.
- **Teardown and error wrapping:** Any upstream, router, or sink error cancels sibling routes, closes channels, and waits for all route goroutines before returning. Non-cancellation sink errors are wrapped as `automi: route "<key>": <err>` (or `automi: fallback route: <err>`), preserving `errors.Is` and `errors.As`.

```go
// Broadcast to every registered route:
err := events.Into(ctx, automi.SinkRoute(
	automi.Route("db", automi.ToFunc(writeDatabase)),
	automi.Route("metrics", automi.ToChan(metricsCh, automi.CloseOnDone())),
))

// Dynamic routing with Fallback:
err = orders.Into(ctx, automi.SinkRoute(
	automi.Route("us", usSink),
	automi.Route("eu", euSink),
	automi.Fallback(otherSink),
	automi.Router(func(_ context.Context, r automi.Routes[Order], o Order) error {
		return r.Send(o.Region, o)
	}),
))
```

---

## Terminal Methods on `Stream[T]`

### `Into`

`(s Stream[T]) Into(ctx context.Context, sink Sink[T]) error` passes `s`'s iterator to `sink.Consume`. Passing `nil` returns `ErrNilSink`.

### `Collect`, `First`, and `Count`

- `(s Stream[T]) Collect(ctx context.Context) ([]T, error)` materializes all items into a slice and stops on the first error.
- `(s Stream[T]) First(ctx context.Context) (T, bool, error)` returns the first emitted item and cancels upstream immediately (`ok` is `false` when the stream completes empty).
- `(s Stream[T]) Count(ctx context.Context) (int, error)` drains the stream and returns the total count of emitted items without allocating a slice.

```go
items, err := automi.FromSlice([]int{1, 2, 3}).
	Map(func(n int) int { return n * 2 }).
	Collect(ctx) // [2, 4, 6]

firstMatch, ok, err := logs.Filter(isAlert).First(ctx)
totalAlerts, err := logs.Filter(isAlert).Count(ctx)
```

### `Reduce`

`(s Stream[T]) Reduce[U any](ctx context.Context, init U, fn func(U, T) U) (U, error)` folds all items into a single accumulated value starting from `init`. Passing `nil` returns `ErrNilFunc`.

```go
totalCents, err := automi.FromSlice(invoices).
	FlatMap(func(inv Invoice) iter.Seq[int] { return slices.Values(inv.Lines) }).
	Reduce(ctx, 0, func(acc, cents int) int { return acc + cents })
```

### `GroupBy`

`(s Stream[T]) GroupBy[K comparable](ctx context.Context, keyFn func(T) K) (map[K][]T, error)` partitions items into a map keyed by `keyFn(v)`. Passing `nil` returns `ErrNilFunc`.

```go
byRegion, err := discrepancies.GroupBy(ctx, func(d Discrepancy) string { return d.Region })
```

### `All`

`(s Stream[T]) All(ctx context.Context) iter.Seq2[T, error]` returns the underlying Go iterator for native `for range` loops. Always check `err` inside the loop; breaking out early triggers `defer` cancellation and cleanup across all upstream concurrent stages.

```go
for ev, err := range events.All(ctx) {
	if err != nil {
		return err
	}
	if ev.IsTerminal() {
		break // cancels upstream Merge / ParMap / Buffer cleanly
	}
}
```
