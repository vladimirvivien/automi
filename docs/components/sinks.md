# Sinks & Terminals

Terminal methods drive execution on a lazy `Stream[T]`. Every terminal takes a `context.Context` (`nil` defaults to `context.Background()`) and blocks until completion, error, or cancellation, except `All`, which exposes `iter.Seq2[T, error]` directly.

## Built-In Sinks (`Sink[T]`)

Use built-in sink constructors with `Into` or `FanOut`.

### `ToSlice`

`ToSlice[T any](dst *[]T) Sink[T]` appends received items into `*dst`. Passing a `nil` pointer returns `ErrNilSink`.

```go
var results []int
err := automi.FromSlice([]int{1, 2, 3}).Into(ctx, automi.ToSlice(&results))
```

### `ToChan`

`ToChan[T any](ch chan<- T, opts ...ChanOption) Sink[T]` forwards items onto `ch` while honoring `ctx.Done()`. Passing a `nil` channel returns `ErrNilSink`.

| Option | Effect |
|---|---|
| `CloseOnDone()` | Closes `ch` via `defer` when consumption completes or exits on error. |

```go
err := stream.Into(ctx, automi.ToChan(outCh, automi.CloseOnDone()))
```

### `ToFunc`

`ToFunc[T any](fn func(context.Context, T) error) Sink[T]` invokes `fn(ctx, v)` per item. Returning `ErrSkip` is ignored cleanly; any other error aborts consumption. Passing `nil` returns `ErrNilFunc`.

```go
err := batches.Into(ctx, automi.ToFunc(func(ctx context.Context, b []Record) error {
	return store.InsertBatch(ctx, b)
}))
```

### `ToWriter`

`ToWriter[T ~[]byte | ~string](w io.Writer) Sink[T]` writes `string` or `[]byte` stream elements directly to `w` (using zero-copy `io.WriteString` for strings). Passing `nil` returns `ErrNilWriter`.

```go
err := logLines.Into(ctx, automi.ToWriter[string](os.Stdout))
```

### `ToCSV`

`ToCSV(w io.Writer, opts ...CSVOption) Sink[[]string]` writes `[]string` rows as CSV to `w` and flushes on completion or error. Supports `Comma(r rune)` (defaults to `,`). Passing `nil` returns `ErrNilWriter`.

```go
err := tableRows.Into(ctx, automi.ToCSV(file, automi.Comma('\t')))
```

### `Discard`

`Discard[T any]() Sink[T]` consumes all stream elements and returns the first stream error, if any. Useful for pipelines driven solely for upstream side effects like `Tap`.

```go
err := stream.Tap(recordMetric).Into(ctx, automi.Discard[Event]())
```

---

## Terminal Methods on `Stream[T]`

### `Into`

`(s Stream[T]) Into(ctx context.Context, sink Sink[T]) error` passes `s`'s iterator to `sink.Consume`. Passing `nil` returns `ErrNilSink`.

### `Collect`

`(s Stream[T]) Collect(ctx context.Context) ([]T, error)` materializes all items into a slice and stops on the first error.

```go
items, err := automi.FromSlice([]int{1, 2, 3}).
	Map(func(n int) int { return n * 2 }).
	Collect(ctx)
```

### `Each` and `ParEach`

- `(s Stream[T]) Each(ctx context.Context, fn func(context.Context, T) error) error` runs `fn` sequentially per item (ignoring `ErrSkip`).
- `(s Stream[T]) ParEach(ctx context.Context, workers int, fn func(context.Context, T) error) error` runs `fn` across `workers` concurrent goroutines (or inline when `workers == 1`). See [Bounded Concurrency](concurrency.md#pareach-concurrent-terminal-side-effects).

### `Reduce`

`(s Stream[T]) Reduce[U any](ctx context.Context, init U, fn func(U, T) U) (U, error)` folds all items into a single accumulated value starting from `init`. Passing `nil` returns `ErrNilFunc`.

```go
total, err := automi.FromSlice([]int{2, 4, 6}).
	Reduce(ctx, 0, func(acc, v int) int { return acc + v })
```

### `GroupBy`

`(s Stream[T]) GroupBy[K comparable](ctx context.Context, keyFn func(T) K) (map[K][]T, error)` partitions items into a map keyed by `keyFn(v)`. Passing `nil` returns `ErrNilFunc`.

```go
byRegion, err := orders.GroupBy(ctx, func(o Order) string { return o.Region })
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
