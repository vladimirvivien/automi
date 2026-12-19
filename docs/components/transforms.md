# Synchronous Transforms

Synchronous transform methods execute inline inside the consumer's `iter.Seq2` loop with zero extra goroutines and zero per-item channel allocations. See the runnable [Stream Reconciliation Example](../examples/reconciliation.md) for `FlatMap` and `TryMap` in an end-to-end pipeline.

## Same-Type Stages

### `Filter`

`(s Stream[T]) Filter(pred func(T) bool) Stream[T]` emits only items for which `pred(v)` returns `true`. Passing `nil` yields `ErrNilFunc`.

```go
billable := automi.FromSlice(orders).
	Filter(func(o Order) bool { return !o.Canceled && o.TotalCents > 0 })
```

### `Take` and `TakeWhile`

- `(s Stream[T]) Take(n int) Stream[T]` emits at most the first `n` items and stops pulling upstream as soon as `n` items are delivered. If `n <= 0`, upstream is never iterated.
- `(s Stream[T]) TakeWhile(pred func(T) bool) Stream[T]` emits elements while `pred(v)` returns `true` and stops pulling upstream cleanly on the first `false` result. Passing `nil` yields `ErrNilFunc`.

```go
sample := automi.FromLines(accessLog).Take(100)
prefix := automi.FromSlice([]int{1, 2, 5, 1}).TakeWhile(func(n int) bool { return n < 4 }) // [1, 2]
```

### `Drop` and `DropWhile`

- `(s Stream[T]) Drop(n int) Stream[T]` skips the first `n` items before emitting remaining elements. If `n <= 0`, `Drop` returns `s` unchanged.
- `(s Stream[T]) DropWhile(pred func(T) bool) Stream[T]` skips leading items while `pred(v)` returns `true`, then emits that first non-matching item and all remaining items without calling `pred` again. Passing `nil` yields `ErrNilFunc`.

```go
tailLogs := automi.FromLines(auditStream).Drop(10)
body := automi.FromLines(emailStream).DropWhile(func(line string) bool { return line != "" })
```

### `Dedup`

`(s Stream[T]) Dedup(eq func(a, b T) bool) Stream[T]` drops consecutive duplicates where `eq(prev, curr)` returns `true`, keeping `O(1)` state so it runs safely on unbounded streams. Passing `nil` yields `ErrNilFunc`.

```go
changes := automi.FromChan(sensorReadings).Dedup(func(a, b float64) bool { return a == b })
```

### `Tap`

`(s Stream[T]) Tap(fn func(T)) Stream[T]` runs `fn(v)` as an inline side effect and forwards the unmodified value downstream. Use `Tap` for infallible metrics, counters, or structured debug logs without breaking method chaining. Passing `nil` yields `ErrNilFunc`.

```go
observed := stream.Tap(func(ev OrderEvent) {
	processedCounter.Add(1)
})
```

### `Each`

`(s Stream[T]) Each(fn func(context.Context, T) error, opts ...EachOption) Stream[T]` is the fallible counterpart to `Tap`. It invokes `fn(ctx, v)` inline per item and forwards `v` unchanged downstream:

- Returning `nil` emits `v` downstream.
- Returning `ErrSkip` drops `v` and continues.
- Returning `ErrStop` ends the stream cleanly without an error.
- Returning any other error routes through upstream-scoped `ErrorInto` sinks or halts the stream.
- Pass a [`Policy`](policies.md) via `opts` to attach `Timeout`, `Retry`, and `CircuitBreaker`.
- Passing `nil` yields `ErrNilFunc`.

```go
err := automi.FromSlice(orders).
	Each(func(ctx context.Context, o Order) error {
		return auditClient.Record(ctx, o)
	}, apiPolicy).
	ErrorInto(auditErrSink).
	Into(ctx, automi.Discard[Order]())
```

## Generic Type-Changing Methods

Go 1.27 generic methods on `Stream[T]` allow transformations to change element types cleanly within a single method chain.

### `Map`

`(s Stream[T]) Map[U any](fn func(T) U) Stream[U]` transforms each element with an infallible pure function. Passing `nil` yields `ErrNilFunc`.

```go
csvRows := automi.FromSlice(orders).
	Map(func(o Order) []string {
		return []string{o.ID, o.Region, strconv.Itoa(o.TotalCents)}
	})
```

### `Scan`

`(s Stream[T]) Scan[U any](init U, fn func(U, T) U) Stream[U]` applies `acc = fn(acc, v)` starting from `init` and emits every intermediate accumulated value downstream. An empty stream emits zero items, and each execution starts from a fresh `init`. Passing `nil` yields `ErrNilFunc`.

```go
runningTotals := automi.FromChan(payments).Scan(0, func(sum, cents int) int {
	return sum + cents
})
```

### `TryMap`

`(s Stream[T]) TryMap[U any](fn func(context.Context, T) (U, error), opts ...TryOption) Stream[U]` executes a context-aware fallible transform per item:

- Returning `nil` emits the transformed value.
- Returning `ErrSkip` drops the item and continues streaming.
- Returning `ErrStop` ends the stream cleanly without an error and triggers upstream unwinding.
- Returning any other error routes through upstream-scoped `ErrorInto` sinks or halts iteration.
- Pass a [`Policy`](policies.md) via `opts` to apply `Timeout`, `Retry`, and `CircuitBreaker`.
- Passing `nil` yields `ErrNilFunc`.

```go
parsed := automi.FromLines(rawMetrics).
	TryMap(func(_ context.Context, line string) (Metric, error) {
		m, err := parseMetricLine(line)
		if errors.Is(err, errMalformed) {
			return Metric{}, automi.ErrSkip
		}
		return m, err
	}, apiPolicy)
```

### `FlatMap` and `TryFlatMap`

`(s Stream[T]) FlatMap[U any](fn func(T) iter.Seq[U]) Stream[U]` expands each input item into zero, one, or many downstream items returned as a standard `iter.Seq[U]`. `(s Stream[T]) TryFlatMap[U any](fn func(context.Context, T) iter.Seq2[U, error]) Stream[U]` provides the context-aware, fallible counterpart: pairs with `ErrSkip` are skipped, `ErrStop` ends the stream cleanly, and any other error routes through `ErrorInto` or stops iteration. Returning `nil` from `fn` skips emitting items for that input.

Both methods check `ctx.Err()` on every yielded inner item and stop immediately if `ctx` cancels or a downstream stage (such as `Take`) exits early. Passing `nil` yields `ErrNilFunc`.

```go
lineItems := automi.FromSlice(invoices).
	FlatMap(func(inv Invoice) iter.Seq[LineItem] {
		return slices.Values(inv.Items)
	})

records := automi.FromSlice(pageURLs).
	TryFlatMap(func(ctx context.Context, url string) iter.Seq2[Record, error] {
		return fetchPageRecords(ctx, url)
	})
```

### `Through`

`(s Stream[T]) Through[U any](stage func(Stream[T]) Stream[U]) Stream[U]` applies a reusable sub-pipeline function inside a fluent chain. It also integrates package-level functions like `Batch` inline. Passing `nil` yields `ErrNilFunc`.

```go
func parseActiveSKUs(s automi.Stream[string]) automi.Stream[SKU] {
	return s.
		Map(strings.TrimSpace).
		Filter(func(code string) bool { return code != "" && !strings.HasPrefix(code, "#") }).
		TryMap(lookupSKU)
}

skus, err := automi.FromLines(manifestFile).
	Through(parseActiveSKUs).
	Collect(ctx)
```
