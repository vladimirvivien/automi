# Sinks & Terminals

Terminal methods drive execution on a lazy `Stream[T]`. Every terminal takes a `context.Context` (`nil` defaults to `context.Background()`) and blocks until completion, error, or cancellation, except `All`, which exposes `iter.Seq2[T, error]` directly.

See [Alerts, FanOut & ParEach](../examples/webhook-fanout.md) and [Stream Reconciliation](../examples/reconciliation.md) for complete programs combining multiple sinks and terminal aggregations.

## Built-In Sinks (`Sink[T]`)

Use built-in sink constructors with `Into` or `FanOut`.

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

`ToFunc[T any](fn func(context.Context, T) error) Sink[T]` invokes `fn(ctx, v)` per item. Returning `ErrSkip` is ignored cleanly; returning `ErrStop` stops consumption cleanly without an error; any other error aborts consumption. Passing `nil` returns `ErrNilFunc`.

```go
err := batches.Into(ctx, automi.ToFunc(func(ctx context.Context, b []Record) error {
	return store.InsertBatch(ctx, b)
}))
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

`Discard[T any]() Sink[T]` consumes all stream elements and returns the first stream error, if any. Useful for pipelines driven solely for upstream side effects like `Tap`.

```go
err := stream.Tap(recordMetric).Into(ctx, automi.Discard[Event]())
```

---

## Sink Adapters and Wrappers

Compose adapters and wrappers around any `Sink[T]` to reuse typed destinations with `ErrorInto` or harden sibling sinks in `FanOut`:

### `MapSink`

`MapSink[In, Out any](fn func(In) Out, sink Sink[Out]) Sink[In]` transforms each item before forwarding to `sink`, adapting typed sinks such as `ToCSV` or `ToWriter` for `ErrorInto` error types. Returns `ErrNilFunc` or `ErrNilSink` on `nil` inputs.

```go
badRows := automi.MapSink(func(e *csv.ParseError) []string {
	return []string{strconv.Itoa(e.Line), strconv.Itoa(e.Column), e.Err.Error()}
}, automi.ToCSV(badRowsFile))

err := automi.FromCSV(r, automi.SkipHeader()).
	ErrorInto(badRows).
	Into(ctx, dbSink)
```

### `StreamSink`

`StreamSink[T any](fn func(context.Context, Stream[T]) error) Sink[T]` turns a secondary Automi pipeline directly into a `Sink[T]` without touching `iter.Seq2`. Returns `ErrNilFunc` when `fn == nil`.

```go
errBatchSink := automi.StreamSink(func(ctx context.Context, errs automi.Stream[error]) error {
	return automi.Batch(errs.RateLimit(50, automi.Burst(10)), automi.MaxSize(64)).
		Into(ctx, dlqBatchSink)
})

err := stream.ErrorInto(errBatchSink).Into(ctx, primarySink)
```

### `BufferSink`

`BufferSink[T any](sink Sink[T], size int, opts ...BufferOption) Sink[T]` decouples slow or bursty delivery to `sink` using `Block` (default), `DropOldest`, or `DropNewest` overflow behavior. Passing `nil` returns `ErrNilSink`.

### `IsolateErrors`

`IsolateErrors[T any](sink Sink[T], onErr func(error)) Sink[T]` runs `sink` and routes any sink-owned failure to `onErr` while draining remaining items cleanly. In `FanOut`, healthy sibling sinks keep receiving items; in `ErrorInto`, the primary stream keeps running even if an error sink fails. `ErrNilSink`, upstream stream errors, and parent `ctx.Err()` are preserved.

```go
isolatedLog := automi.BufferSink(
	automi.IsolateErrors(automi.ToFunc(writeAuditLog), func(err error) {
		slog.Warn("audit sink dropped failure", "err", err)
	}),
	256,
	automi.DropOldest(),
)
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

### `Each` and `ParEach`

- `(s Stream[T]) Each(ctx context.Context, fn func(context.Context, T) error) error` runs `fn` sequentially per item (ignoring `ErrSkip` and stopping cleanly on `ErrStop`).
- `(s Stream[T]) ParEach(ctx context.Context, workers int, fn func(context.Context, T) error) error` runs `fn` across `workers` concurrent goroutines (or inline when `workers == 1`). Use `DoErr(fn)...Run` to attach `Step` resilience policies directly to `Each` or `ParEach`. See [Bounded Concurrency](concurrency.md#pareach-concurrent-terminal-side-effects).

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
