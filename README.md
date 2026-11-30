<h1 align="center">
    <img src="./docs/automi-logo.png" alt="automi">
</h1>

<h4 align="center">Lightweight, errgroup-style streaming toolkit for Go 1.27</h4>
<br/>

[![Go Reference](https://pkg.go.dev/badge/github.com/vladimirvivien/automi.svg)](https://pkg.go.dev/github.com/vladimirvivien/automi)
[![Workflow](https://github.com/vladimirvivien/automi/actions/workflows/build-test.yaml/badge.svg)](https://github.com/vladimirvivien/automi/actions)
[![Go Report Card](https://goreportcard.com/badge/github.com/vladimirvivien/automi)](https://goreportcard.com/report/github.com/vladimirvivien/automi)

Automi is a single-package, zero-dependency Go streaming toolkit built on **Go 1.27 generic methods** and **`iter.Seq2[T, error]`**. Rather than acting as a heavyweight processing framework, Automi gives you structured-concurrency primitives—bounded worker pools, size-or-time batching, overflow-aware buffering, typed error recovery, and leak-free stream combining—that drop directly into ordinary Go code and connect any streamable source to any sink.

## Why Automi

Hand-rolling concurrent data pipelines in Go mixes tricky invariants into business logic: bounded in-flight ordering, idle-timer batch flushing, worker panic recovery, and clean goroutine teardown on early exit. Automi packages those mechanics behind a compile-time type-safe `Stream[T]` value with zero third-party dependencies, so every pipeline compiles cleanly without runtime type assertions or reflection.

- **Compile-time type safety end-to-end:** `Stream[T]` methods verify input and output types across every stage at compile time.
- **Lazy iterator fusion for synchronous steps:** `Filter`, `Map`, `TryMap`, `FlatMap`, `Take`, `Drop`, `Tap`, and `Through` compose directly over `iter.Seq2[T, error]` without spawning goroutines or allocating channels.
- **Structured concurrency at async boundaries:** `ParMap`, `ParEach`, timed `Batch`, `Buffer`, `Debounce`, `Merge`, `Zip`, and `FanOut` manage bounded channels under a child `context.Context` and wait for every goroutine to exit before returning—including when you `break` out of a `for range` loop early (`ParMap` with `Workers(1)` and no `BufferSize` runs inline without spawning goroutines).
- **Thin source and sink seams:** `Source[T]`, `Sink[T]`, `SinkFunc[T]`, and `FromFunc` connect local slices, channels, iterators, and files—or external brokers, RPC streams, and database drivers—without adding external dependencies to `automi`.

## Installation

Automi requires **Go 1.27** or later for concrete generic methods on `Stream[T]`. Install the root package with:

```sh
go get github.com/vladimirvivien/automi
```

## Quick Start

A pipeline begins at a source constructor (`From*`), chains transformations directly on `Stream[T]`, and runs only when attached to a terminal (`Into`, `Collect`, `Each`, `Reduce`, `GroupBy`, or `All`).

```go
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vladimirvivien/automi"
)

type Record struct {
	ID    string
	Value int
}

func main() {
	csvInput := "id,val\n1,10\n2,bad\n3,30\n4,5\n"

	// Wrap a fallible transform with retries, a circuit breaker, and a typed dead-letter handler.
	parseStep := automi.Do(func(_ context.Context, row []string) (Record, error) {
		v, err := strconv.Atoi(row[1])
		if err != nil {
			return Record{}, err
		}
		return Record{ID: row[0], Value: v}, nil
	}).
		Retry(3, 50*time.Millisecond, automi.Jitter(0.2)).
		CircuitBreaker(5, 30*time.Second).
		OnError(func(_ context.Context, row []string, err error) error {
			fmt.Fprintf(os.Stderr, "skipped row %v: %v\n", row, err)
			return nil
		})

	ctx := context.Background()

	// Parallel enrichment preserving input order, followed by filtering and rate limiting.
	records := automi.FromCSV(strings.NewReader(csvInput), automi.SkipHeader()).
		ParMap(parseStep, automi.Workers(4), automi.Ordered()).
		Filter(func(r Record) bool { return r.Value >= 10 }).
		RateLimit(100, automi.Burst(10))

	// Flush whenever 2 items accumulate or 200ms pass while idle, then consume synchronously.
	err := automi.Batch(records, automi.MaxSize(2), automi.MaxWait(200*time.Millisecond)).
		Into(ctx, automi.ToFunc(func(_ context.Context, batch []Record) error {
			fmt.Printf("flushed batch: %+v\n", batch)
			return nil
		}))
	if err != nil {
		fmt.Fprintf(os.Stderr, "stream error: %v\n", err)
		os.Exit(1)
	}
}
```

In this example, `FromCSV` streams rows lazily while `ParMap` fans work across four goroutines and reorders outputs within a bounded in-flight window. Bad rows hit `OnError`, which logs the typed `[]string` input and returns `nil` so processing continues without aborting the stream. `Batch` emits a slice as soon as two records collect or `200ms` pass without new input, and `Into` blocks until the entire pipeline drains cleanly.

## Reusable Sub-Pipelines and Native Iteration

Reusable transformation stages do not require custom interfaces—any function `func(automi.Stream[A]) automi.Stream[B]` plugs straight into `.Through(...)`, and `.All(ctx)` exposes an `iter.Seq2[T, error]` for standard Go `for range` loops.

```go
func parsePositiveInts(s automi.Stream[string]) automi.Stream[int] {
	return s.TryMap(func(_ context.Context, raw string) (int, error) {
		return strconv.Atoi(raw)
	}).Filter(func(n int) bool { return n > 0 })
}

nums, err := automi.FromSlice([]string{"1", "-2", "3"}).
	Through(parsePositiveInts).
	Collect(ctx)

combined := automi.Merge(
	automi.FromChan(eventsA),
	automi.FromChan(eventsB),
).Buffer(256, automi.DropOldest())

for ev, err := range combined.All(ctx) {
	if err != nil {
		return err
	}
	if ev.Stop {
		break // cancels both upstream channel readers and waits for teardown
	}
}
```

When the `for range` loop breaks early, `Merge` cancels its internal child context and awaits both channel-reader goroutines before the iterator returns, preventing leaked producers.

## Combining Streams and Fan-Out to Multiple Sinks

Multi-stream and multi-sink combinators coordinate cancellation across branches automatically.

```go
// Pair typed items by position; ends cleanly when either stream closes.
err := automi.Zip(automi.FromSeq(users), automi.FromChan(scores)).
	Map(func(p automi.Pair[User, Score]) []string {
		return []string{p.First.ID, strconv.Itoa(p.Second.Val)}
	}).
	Into(ctx, automi.ToCSV(auditFile))

// Broadcast a stream concurrently to multiple sinks.
err = automi.FanOut(ctx, combined,
	automi.ToFunc(auditHandler),
	automi.ToChan(metricsCh, automi.CloseOnDone()),
)
```

`Zip` cancels whichever stream remains active as soon as the shorter stream reaches EOF. `FanOut` delivers every item to all sinks concurrently; if any sink returns an error, sibling sinks and the upstream source cancel immediately.

## Connecting External Sources and Sinks

Any pull-based client (`kafka-go`, NATS JetStream, gRPC `Recv()`, `database/sql` rows) integrates directly through `FromFunc` (returning `io.EOF` when finished and `automi.ErrSkip` to ignore an item) or by implementing the single-method `Source[T]` interface. Any destination with setup, batch commit, or flush semantics implements `Sink[T]` (`Consume(context.Context, iter.Seq2[T, error]) error`) or uses `SinkFunc[T]`.

## API Overview

All primitives live in the root `github.com/vladimirvivien/automi` package.

| Category | Primitives |
|---|---|
| **Core Types & Sentinels** | `Stream[T]`, `Source[T]`, `Sink[T]`, `SinkFunc[T]`, `Pair[A, B]`, `ErrSkip`, `ErrNilSource`, `ErrNilSink`, `ErrNilFunc`, `ErrNilReader`, `ErrNilWriter`, `ErrCircuitOpen` |
| **Sources (`From*`)** | `From`, `FromSlice`, `FromChan`, `FromSeq`, `FromSeq2`, `FromFunc`, `FromCSV` (`Comma`, `SkipHeader`), `FromLines`, `FromReader` |
| **Fused Sync Methods** | `Filter`, `Map`, `TryMap`, `FlatMap`, `Take`, `Drop`, `Tap`, `Through` |
| **Steps & Resilience (`Step[In, Out]`)** | `Do`, `Chain`, `.Then`, `.Retry` (`Jitter`, `MaxDelay`, `Multiplier`, `RetryIf`), `.CircuitBreaker`, `.OnError` |
| **Concurrent & Flow** | `ParMap` (`Workers`, `Ordered`, `BufferSize`; `Workers(1)` runs inline unless `BufferSize` is set), `ParEach`, `Batch` (`MaxSize`, `MaxWait`), `Buffer` / `BufferDrop` (`Block`, `DropOldest`, `DropNewest`), `RateLimit` (`Burst`), `Debounce` |
| **Combinators** | `Concat`, `Merge`, `Zip`, `FanOut` |
| **Sinks (`To*`) & Terminals** | `ToSlice`, `ToChan` (`CloseOnDone`), `ToFunc`, `ToWriter`, `ToCSV`, `Discard`, `Into`, `Collect`, `Each`, `ParEach`, `All`, `Reduce`, `GroupBy` |

*Note: `Batch` and `Zip` are package-level functions alongside `Concat`, `Merge`, and `FanOut` because Go's generic type rules disallow methods on `Stream[T]` whose return type instantiates `Stream` with a composite or generic wrapper of `T` (`Stream[[]T]` or `Stream[Pair[T, U]]`).*

## Earlier Releases

Prior major architectures remain preserved on dedicated branches:

- [`v0.2.x`](https://github.com/vladimirvivien/automi/tree/v0.2.x) — `v0.2.1` multi-package generic API over `chan any` pipelines
- [`v0.1.0-automi-reflection`](https://github.com/vladimirvivien/automi/tree/v0.1.0-automi-reflection) — original reflection-based `v0.1.0` implementation

## License

MIT
