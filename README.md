<h1 align="center">
    <img src="./docs/automi-logo.png" alt="automi">
</h1>

<h4 align="center">Lightweight, errgroup-style streaming toolkit for Go 1.27</h4>
<br/>

[![Documentation](https://img.shields.io/badge/docs-mkdocs%20site-0D9F6E)](https://vladimirvivien.github.io/automi/)
[![Go Reference](https://pkg.go.dev/badge/github.com/vladimirvivien/automi.svg)](https://pkg.go.dev/github.com/vladimirvivien/automi)
[![Workflow](https://github.com/vladimirvivien/automi/actions/workflows/build-test.yaml/badge.svg)](https://github.com/vladimirvivien/automi/actions)
[![Go Report Card](https://goreportcard.com/badge/github.com/vladimirvivien/automi)](https://goreportcard.com/report/github.com/vladimirvivien/automi)

Automi is a single-package, zero-dependency Go streaming toolkit built on Go 1.27 generic methods and `iter.Seq2[T, error]`. You get bounded worker pools, size-or-time batching, overflow-aware buffering, reusable resilience policies, typed auxiliary error routing, dynamic sink routing, and leak-free stream combinators that connect any source to any sink.

Read the full guides, component reference, and complete runnable programs on the [Automi documentation site](https://vladimirvivien.github.io/automi/):

- [Getting Started & Execution Model](https://vladimirvivien.github.io/automi/getting-started/)
- [Components Guide](https://vladimirvivien.github.io/automi/components/)
- [Real-World Examples](https://vladimirvivien.github.io/automi/examples/) (`API Enrichment & DLQ`, `Multi-Region Log Pipeline`, `Alerts & SinkRoute`, `Stream Reconciliation`)

## Why Automi

Writing concurrent pipelines in Go mixes tricky concurrency invariants directly into business logic. Automi packages bounded in-flight ordering, idle-timer batch flushing, panic recovery, and clean goroutine teardown behind a compile-time type-safe `Stream[T]` builder.

- **Compile-time type safety:** `Stream[T]` methods verify input and output types across every stage at compile time without reflection.
- **Lazy iterator fusion:** `Filter`, `Map`, `TryMap`, `Scan`, `FlatMap`, `TryFlatMap`, `Take`, `TakeWhile`, `Drop`, `DropWhile`, `Dedup`, `Tap`, `Each`, and `Through` compose directly over `iter.Seq2[T, error]` without spawning goroutines or allocating channels.
- **Uniform node grammar:** `From*` builds streams, processing methods (including `Each` and `ParEach`) take no `context.Context` and return `Stream`, execution occurs only at terminals taking `context.Context`, and sink combinators share the `Sink*` prefix.
- **Structured concurrency:** `ParMap`, `ParEach`, timed `Batch`, `Buffer`, `Debounce`, `Sample`, `Merge`, `Zip`, `SinkRoute`, and `ErrorInto` manage bounded channels under a child `context.Context` and wait for every goroutine to exit before returning (`ParMap` and `ParEach` with `Workers(1)` and no `BufferSize` run inline without spawning goroutines).
- **Thin source and sink seams:** `Source[T]`, `Sink[T]`, `SinkFunc[T]`, and `FromFunc` adapt local slices, channels, iterators, and files—plus external brokers, RPC streams, and database cursors—without adding third-party dependencies to `automi`.

## Installation

Automi requires Go 1.27 or later for generic methods on `Stream[T]`.

```sh
go get github.com/vladimirvivien/automi
```

## Quick Start

A pipeline starts at a `From*` constructor, chains processing methods on `Stream[T]`, and executes only when a terminal method runs (`Into`, `Collect`, `First`, `Count`, `Reduce`, `GroupBy`, or `All`).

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

	apiPolicy := automi.NewPolicy().
		Timeout(2*time.Second).
		Retry(3, 50*time.Millisecond, automi.Jitter(0.2)).
		CircuitBreaker(5, 30*time.Second)

	parseRow := func(_ context.Context, row []string) (Record, error) {
		v, err := strconv.Atoi(row[1])
		if err != nil {
			return Record{}, err
		}
		if v < 10 {
			return Record{}, automi.ErrSkip
		}
		return Record{ID: row[0], Value: v * 2}, nil
	}

	ctx := context.Background()
	errSink := automi.SinkIsolate(automi.ToFunc(func(_ context.Context, err error) error {
		fmt.Fprintf(os.Stderr, "skipped row: %v\n", err)
		return nil
	}), nil)

	records := automi.FromCSV(strings.NewReader(csvInput), automi.SkipHeader()).
		ParMap(parseRow, automi.Workers(4), automi.Ordered(), apiPolicy).
		ErrorInto(errSink).
		RateLimit(100, automi.Burst(10))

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

`Policy` composes `Timeout`, `Retry`, and `CircuitBreaker` independently of item types and plugs directly into `FromFunc`, `TryMap`, `ParMap`, `Each`, `ParEach`, and `ToFunc`. `ErrorInto` routes escaping typed errors across upstream stages into auxiliary sinks or secondary Automi pipelines (`SinkStream`) without wrapping stream values. `Batch` emits a slice once two records accumulate or `200ms` pass idle, and `Into` blocks until the pipeline drains.

For concurrent side-effect stages before a terminal, chain `ParEach` and terminate with `Into` (using `automi.Discard[T]()` when no downstream sink is needed):

```go
err := records.
	ParEach(publishRecord, automi.Workers(4), apiPolicy).
	Into(ctx, automi.Discard[Record]())
```

## Reusable Sub-Pipelines and Native Iteration

Any function `func(automi.Stream[A]) automi.Stream[B]` plugs into `.Through(...)`, and `.All(ctx)` exposes an `iter.Seq2[T, error]` for Go `for range` loops.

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

Breaking out of the `for range` loop early cancels `Merge`'s child context and awaits both upstream channel readers before returning.

## Combining Streams and Routing to Multiple Sinks

Multi-stream combinators (`Concat`, `Merge`, `Zip`) return `Stream[...]` values, and `SinkRoute` handles both multi-sink broadcast (default) and dynamic key-based routing with an optional fallback.

```go
err := automi.Zip(automi.FromSeq(users), automi.FromChan(scores)).
	Map(func(p automi.Pair[User, Score]) []string {
		return []string{p.First.ID, strconv.Itoa(p.Second.Val)}
	}).
	Into(ctx, automi.ToCSV(auditFile))

// Broadcast when Router is omitted:
err = combined.Into(ctx, automi.SinkRoute(
	automi.Route("audit", automi.ToFunc(auditHandler)),
	automi.Route("metrics", automi.ToChan(metricsCh, automi.CloseOnDone())),
))
```

`Zip` cancels the longer stream as soon as the shorter stream closes. `SinkRoute` delivers items concurrently across registered routes, cancels sibling sinks on the first error, and awaits teardown before returning.

## Connecting External Sources and Sinks

Pull-based clients (`kafka-go`, NATS JetStream, gRPC `Recv()`, `database/sql` rows) plug into `FromFunc` (returning `io.EOF` when complete and `automi.ErrSkip` to skip an item) or implement `Source[T]`. Destinations with setup, commit, or flush lifecycle implement `Sink[T]` or `SinkFunc[T]`.

See [Custom Sources & Sinks](https://vladimirvivien.github.io/automi/components/extensions/) for complete adapter patterns.

## API Overview

All primitives live in the root `github.com/vladimirvivien/automi` package. See the full [API Reference](https://vladimirvivien.github.io/automi/reference/api/) for exact signatures and options.

| Category | Primitives |
|---|---|
| **Core Types & Sentinels** | `Stream[T]`, `Source[T]`, `Sink[T]`, `SinkFunc[T]`, `Pair[A, B]`, `Policy`, `Routes[T]`, `ErrSkip`, `ErrStop`, `ErrNilSource`, `ErrNilSink`, `ErrNilFunc`, `ErrNilReader`, `ErrNilWriter`, `ErrCircuitOpen`, `ErrInvalidRate`, `ErrUnknownRoute`, `ErrDuplicateRoute` |
| **Sources (`From*`)** | `From`, `FromSlice`, `FromChan`, `FromSeq`, `FromSeq2`, `FromFunc` (`Policy`), `FromCSV` (`Comma`, `SkipHeader`), `FromLines` (`MaxLineSize`), `FromReader` (`ChunkSize`) |
| **Fused Sync Methods** | `Filter`, `Take`, `TakeWhile`, `Drop`, `DropWhile`, `Dedup`, `Tap`, `Each` (`Policy`), `Map`, `Scan`, `TryMap` (`Policy`), `FlatMap`, `TryFlatMap`, `Through` |
| **Resilience (`Policy`)** | `NewPolicy`, `.Timeout`, `.Retry` (`Jitter`, `MaxDelay`, `Multiplier`, `RetryIf`), `.CircuitBreaker`, `.Do` |
| **Concurrent, Flow & Error Routing** | `ParMap` / `ParEach` (`Workers`, `Ordered`, `BufferSize`, `Policy`), `Batch` (`MaxSize`, `MaxWait`), `Buffer` / `BufferDrop` (`Block`, `DropOldest`, `DropNewest`), `RateLimit` (`Burst`), `Debounce`, `Sample`, `ErrorInto` |
| **Multi-Stream Combinators** | `Concat`, `Merge`, `Zip` |
| **Leaf Sinks (`To*` + `Discard`)** | `ToSlice`, `ToChan` (`CloseOnDone`), `ToFunc` (`Policy`), `ToWriter`, `ToCSV` (`Comma`), `Discard` |
| **Sink Combinators (`Sink*`)** | `SinkFunc`, `SinkStream`, `SinkIsolate`, `SinkRoute` (`Route`, `Fallback`, `Router`, `Routes[T]`) |
| **Terminals** | `Into`, `Collect`, `First`, `Count`, `All`, `Reduce`, `GroupBy` |

*Note: `Batch` and `Zip` are package-level functions alongside `Concat` and `Merge` because Go's generic type rules disallow methods on `Stream[T]` whose return type instantiates `Stream` with a composite or generic wrapper of `T` (`Stream[[]T]` or `Stream[Pair[T, U]]`).*

## Earlier Releases

Prior major architectures remain preserved on dedicated branches:

- [`v0.2.x`](https://github.com/vladimirvivien/automi/tree/v0.2.x) — `v0.2.1` multi-package generic API over `chan any` pipelines ([Migration Guide](https://vladimirvivien.github.io/automi/getting-started/migration/))
- [`v0.1.0-automi-reflection`](https://github.com/vladimirvivien/automi/tree/v0.1.0-automi-reflection) — original reflection-based `v0.1.0` implementation

## License

MIT
