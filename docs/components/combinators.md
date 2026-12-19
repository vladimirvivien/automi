# Stream Combinators

Multi-stream combinators join multiple `Stream` inputs into a single `Stream`: sequentially (`Concat`), concurrently (`Merge`), or in lockstep (`Zip`). All three are package-level generic functions in `automi`. For multi-sink broadcast and dynamic routing, see [`SinkRoute`](sinks.md#sinkroute).

![Three vignettes illustrating Merge combining two streams into one, Zip pairing two streams like zipper teeth, and multi-sink routing splitting one stream into three sinks](../assets/images/concept-combinators.png)

See runnable combinator pipelines in [Multi-Region Log Pipeline](../examples/log-aggregation.md) (`Merge`) and [Stream Reconciliation](../examples/reconciliation.md) (`Zip`).

## `Concat` — Sequential Concatenation

`Concat[T any](streams ...Stream[T]) Stream[T]` emits every item from the first stream before starting the next, in argument order.

- Zero streams returns an empty stream; one stream returns it directly.
- Checks `ctx.Err()` before starting each subsequent stream and stops immediately on the first upstream error.

```go
all := automi.Concat(backfillStream, liveTailStream)
```

---

## `Merge` — Concurrent Fan-In

`Merge[T any](streams ...Stream[T]) Stream[T]` reads all input streams concurrently and yields elements as they arrive on a single output stream.

```mermaid
flowchart LR
    A["Stream A"] --> M["Merge"]
    B["Stream B"] --> M
    C["Stream C"] --> M
    M --> Out["Single Stream[T]"]
```

- Launches one producer goroutine per input stream writing into a shared bounded channel (`cap = len(streams)`).
- Any upstream error, consumer error, or early termination (`break` in `for range`, or `Take(n)`) cancels the child context and waits for every upstream producer goroutine to exit before returning.
- Zero streams returns an empty stream; one stream returns it unchanged with no goroutines.

```go
combined := automi.Merge(
	automi.FromChan(regionA),
	automi.FromChan(regionB),
)
```

---

## `Zip` — Lockstep Pairing

`Zip[A, B any](a Stream[A], b Stream[B]) Stream[Pair[A, B]]` pulls one element from `a` and one from `b` using `iter.Pull2`, yielding `Pair[A, B]{First, Second}` values by position.

```go
type Pair[A, B any] struct {
	First  A
	Second B
}
```

- Stops immediately when the shorter stream ends or either stream returns an error.
- Cancels its child context before stopping both pull iterators so a blocked longer stream (for instance `FromChan`) unblocks and cleans up without leaking goroutines.

```go
err := automi.Zip(automi.FromSeq(users), automi.FromChan(scores)).
	Map(func(p automi.Pair[User, Score]) string {
		return fmt.Sprintf("%s=%d", p.First.ID, p.Second.Val)
	}).
	Into(ctx, automi.ToWriter[string](out))
```
