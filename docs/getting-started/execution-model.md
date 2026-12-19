# Execution Model

Automi separates pipeline construction from pipeline execution. Building a `Stream[T]` allocates only closures; goroutines and channels start only when a terminal consumes an asynchronous stage.

![Source dispensing tokens along a stream ribbon through a transform ring and filter sieve into a sink bowl](../assets/images/concept-stream-flow.png)

## Pull-Based Lazy Blueprints

Every `Stream[T]` wraps an iterator factory `func(context.Context) iter.Seq2[T, error]`. Calling source constructors or processing methods (including `Each` and `ParEach`) returns a new immutable `Stream[T]` without reading data or starting background work.

A zero-value `Stream[T]{}` is valid and yields zero items with no error.

Execution begins exclusively when a terminal (`Into`, `Collect`, `First`, `Count`, `Reduce`, `GroupBy`, or `All`) passes a `context.Context` to pull elements upstream.

```mermaid
flowchart LR
    Src["Source / From*"] --> Sync["Fused Sync Stages<br/>(Filter, Map, TryMap, Each)"]
    Sync --> Async["Async Boundary<br/>(ParMap / ParEach / Batch / Buffer)"]
    Async --> Term["Terminal<br/>(Into / Collect / First / Count / All)"]
```

## Synchronous Iterator Fusion

Sequential stages run inline inside the consumer's `for v, err := range seq` loop with zero extra goroutines and zero per-item channel hops:

- Sources: `FromSlice`, `FromSeq`, `FromSeq2`, `FromFunc`, `FromCSV`, `FromLines`, `FromReader`, and `From`
- Transforms and inline side effects: `Filter`, `Take`, `TakeWhile`, `Drop`, `DropWhile`, `Dedup`, `Tap`, `Each`, `Map`, `Scan`, `TryMap`, `FlatMap`, `TryFlatMap`, and `Through`
- Size-only batching: `Batch(s, MaxSize(n))` with no `MaxWait`
- Serial fast-paths: `ParMap` and `ParEach` configured with `Workers(1)` and no `BufferSize`

When a downstream stage stops (for example via `Take(5)` or `break` in a `for range` loop over `All(ctx)`), `yield` returns `false` and the pull unwinds upstream immediately.

## Structured Concurrency at Async Boundaries

Stages that require concurrent execution, buffering, clocks, or auxiliary routing launch bounded goroutines scoped to a child context derived from the terminal's `ctx`:

- `ParMap` and `ParEach` (`Workers > 1` or `BufferSize > 0`)
- `Batch` with `MaxWait > 0`
- `Buffer` and `BufferDrop`
- `Debounce` and `Sample`
- `ErrorInto`
- `Merge`, `Zip`, and `SinkRoute`

Every asynchronous stage enforces three invariants:

1. **Bounded channels:** Internal queues are capped by worker count, window size, or explicit buffer capacity so slow consumers apply backpressure unless `DropOldest()` or `DropNewest()` is chosen.
2. **Sibling cancellation:** The first non-`ErrSkip`, non-`ErrStop` error or recovered worker panic cancels the internal child context immediately.
3. **Complete teardown before return:** Each stage waits for its producer and worker goroutines (`sync.WaitGroup.Wait()`) before returning from `Into` or exiting its `iter.Seq2` function—even if a caller exits a `for range s.All(ctx)` loop early.

## Why `Batch`, `Zip`, `Concat`, and `Merge` Are Package Functions

Go 1.27 supports generic methods on concrete types (`func (s Stream[T]) Map[U any](...) Stream[U]`), which covers transforms like `Map`, `Scan`, `TryMap`, `ParMap`, `FlatMap`, `TryFlatMap`, `Through`, `ErrorInto`, `Reduce`, and `GroupBy`.

However, Go's type checker forbids methods on a generic type `Stream[T]` whose signature instantiates `Stream` with a composite or generic wrapper of `T` (such as `Stream[[]T]` or `Stream[Pair[T, U]]`), because recursive instantiation checks reject type growth on methods. For that reason:

- **`Batch[T]`** (`Stream[T] -> Stream[[]T]`) and **`Zip[A, B]`** (`Stream[Pair[A, B]]`) are package-level functions.
- **`Concat[T]`** and **`Merge[T]`** are package-level variadic multi-stream constructors.

Because all four return `Stream[...]`, downstream stages chain directly on their result:

```go
err := automi.Zip(users, scores).
	Map(formatPair).
	ParMap(uploadPair, automi.Workers(4)).
	Into(ctx, sink)
```
