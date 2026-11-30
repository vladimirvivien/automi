# Synchronous Transforms

Synchronous transform methods execute inline inside the consumer's `iter.Seq2` loop with zero extra goroutines and zero per-item channel allocations.

## Same-Type Stages

### `Filter`

`(s Stream[T]) Filter(pred func(T) bool) Stream[T]` emits only items for which `pred(v)` returns `true`. Passing `nil` yields `ErrNilFunc`.

```go
positive := automi.FromSlice([]int{-2, 0, 3, 7}).
	Filter(func(n int) bool { return n > 0 })
```

### `Take`

`(s Stream[T]) Take(n int) Stream[T]` emits at most the first `n` items and stops pulling upstream as soon as `n` items are delivered. If `n <= 0`, upstream is never iterated.

```go
firstFive := automi.FromChan(infiniteCh).Take(5)
```

### `Drop`

`(s Stream[T]) Drop(n int) Stream[T]` skips the first `n` items before emitting remaining elements. If `n <= 0`, `Drop` returns `s` unchanged.

```go
tail := automi.FromSlice([]string{"hdr", "a", "b"}).Drop(1)
```

### `Tap`

`(s Stream[T]) Tap(fn func(T)) Stream[T]` runs `fn(v)` as an inline side effect and forwards the unmodified value downstream. Use `Tap` for metrics, counters, or structured debug logs without breaking method chaining. Passing `nil` yields `ErrNilFunc`.

```go
observed := stream.Tap(func(ev Event) {
	seenCounter.Add(1)
})
```

## Generic Type-Changing Methods

Go 1.27 generic methods on `Stream[T]` allow transformations to change element types cleanly within a single method chain.

### `Map`

`(s Stream[T]) Map[U any](fn func(T) U) Stream[U]` transforms each element with an infallible pure function. Passing `nil` yields `ErrNilFunc`.

```go
lengths := automi.FromSlice([]string{"go", "automi"}).
	Map(func(s string) int { return len(s) })
```

### `TryMap`

`(s Stream[T]) TryMap[U any](fn func(context.Context, T) (U, error)) Stream[U]` executes a context-aware fallible transform per item:

- Returning `nil` emits the transformed value.
- Returning `ErrSkip` drops the item and continues streaming.
- Returning any other error stops iteration and surfaces that error to the terminal.

Any `Step[T, U]` matches `fn`'s signature and passes directly to `TryMap`. Passing `nil` yields `ErrNilFunc`.

```go
parsed := automi.FromSlice([]string{"10", "bad", "20"}).
	TryMap(func(_ context.Context, raw string) (int, error) {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return 0, automi.ErrSkip
		}
		return n, nil
	})
```

### `FlatMap`

`(s Stream[T]) FlatMap[U any](fn func(T) iter.Seq[U]) Stream[U]` expands each input item into zero, one, or many downstream items returned as a standard `iter.Seq[U]`. Returning `nil` from `fn` skips emitting items for that input.

`FlatMap` checks `ctx.Err()` on every yielded inner item and stops immediately if `ctx` cancels or a downstream stage (such as `Take`) exits early. Passing `nil` yields `ErrNilFunc`.

```go
words := automi.FromSlice([]string{"hello world", "", "go 1.27"}).
	FlatMap(func(line string) iter.Seq[string] {
		return strings.FieldsSeq(line)
	})
```

### `Through`

`(s Stream[T]) Through[U any](stage func(Stream[T]) Stream[U]) Stream[U]` applies a reusable sub-pipeline function inside a fluent chain. It also integrates package-level functions like `Batch` inline. Passing `nil` yields `ErrNilFunc`.

```go
func normalizeInts(s automi.Stream[string]) automi.Stream[int] {
	return s.
		TryMap(func(_ context.Context, raw string) (int, error) {
			return strconv.Atoi(strings.TrimSpace(raw))
		}).
		Filter(func(n int) bool { return n > 0 })
}

res, err := automi.FromSlice([]string{" 4 ", "-1", " 9 "}).
	Through(normalizeInts).
	Collect(ctx)
```
