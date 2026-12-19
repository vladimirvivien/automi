# Migrating from `v0.2.x` to `v0.6.0`

Automi `v0.6.0` replaces the multi-package `chan any` runtime of `v0.2.x` with a single zero-dependency root package built on Go `1.27` generic methods and `iter.Seq2[T, error]`.

Prior major versions remain available on frozen branches:

- [`v0.2.x`](https://github.com/vladimirvivien/automi/tree/v0.2.x) — `v0.2.1` multi-package API over `chan any` channels
- [`v0.1.0-automi-reflection`](https://github.com/vladimirvivien/automi/tree/v0.1.0-automi-reflection) — reflection-based `v0.1.0` release

---

## Prerequisites & Module Layout

1. **Upgrade Go to `1.27` or later.** Concrete generic methods on `Stream[T]` (`Map[U]`, `TryMap[U]`, `ParMap[U]`, `FlatMap[U]`, `TryFlatMap[U]`, `Scan[U]`, `Through[U]`, `ErrorInto[E]`, `Reduce[U]`, `GroupBy[K]`) require Go `1.27`.
2. **Collapse all imports to `github.com/vladimirvivien/automi`.** The root package replaces twelve `v0.2.x` subpackages:
   - `api`, `api/context`, `api/tuple`
   - `funcs`, `log`, `reflection`
   - `operators/exec`, `operators/flat`, `operators/window`
   - `sinks`, `sources`, `stream`
3. **Run `go mod tidy`.** Root `go.mod` declares zero external dependencies and removes `go.sum` entries pulled in by earlier releases.

---

## Before & After Example

### `v0.2.1`

```go
import (
	"context"
	"os"
	"strconv"

	"github.com/vladimirvivien/automi/operators/exec"
	"github.com/vladimirvivien/automi/sinks"
	"github.com/vladimirvivien/automi/sources"
	"github.com/vladimirvivien/automi/stream"
)

src, _ := os.Open("data.csv")
dst, _ := os.Create("result.csv")

strm := stream.From(sources.CSV(src))
strm.Run(
	exec.Map(func(_ context.Context, row []string) scientist {
		yr, _ := strconv.Atoi(row[3])
		return scientist{FirstName: row[1], LastName: row[0], Title: row[2], BornYear: yr}
	}),
	exec.Filter(func(_ context.Context, s scientist) bool {
		return s.BornYear > 1930
	}),
	exec.Map(func(_ context.Context, s scientist) []string {
		return []string{s.FirstName, s.LastName, s.Title}
	}),
)
strm.Into(sinks.CSV(dst))

if err := <-strm.Open(context.Background()); err != nil {
	return err
}
```

### `v0.6.0`

```go
import (
	"context"
	"os"
	"strconv"

	"github.com/vladimirvivien/automi"
)

src, _ := os.Open("data.csv")
dst, _ := os.Create("result.csv")

err := automi.FromCSV(src, automi.SkipHeader()).
	TryMap(func(_ context.Context, row []string) (scientist, error) {
		yr, err := strconv.Atoi(row[3])
		if err != nil {
			return scientist{}, err
		}
		return scientist{FirstName: row[1], LastName: row[0], Title: row[2], BornYear: yr}, nil
	}).
	Filter(func(s scientist) bool {
		return s.BornYear > 1930
	}).
	Map(func(s scientist) []string {
		return []string{s.FirstName, s.LastName, s.Title}
	}).
	Into(context.Background(), automi.ToCSV(dst))
if err != nil {
	return err
}
```

Key differences in `v0.6.0`:

- **Compile-time type checking:** Stages transition types directly (`Stream[[]string]` → `Stream[scientist]` → `Stream[[]string]`) with no `chan any` boxing or runtime `item.(IN)` assertions.
- **Zero-goroutine sync fusion:** `Filter`, `Map`, `TryMap`, `FlatMap`, `TryFlatMap`, `Scan`, `Take`, `Drop`, `Tap`, and `Each` run inline over `iter.Seq2[T, error]` instead of allocating one channel and goroutine per stage.
- **Synchronous `error` return:** Terminals like `Into` block and return `error` directly instead of returning `<-chan error`.

---

## API Mapping Reference

### Stream Lifecycle

| `v0.2.x` | `v0.6.0` | Notes |
| --- | --- | --- |
| `stream.From(src)` | `automi.From(src)` or `automi.From*(...)` | `Stream[T]` is an immutable value type. |
| `strm.Run(op1, op2, ...)` | Chained methods on `Stream[T]` | Lazy blueprint; no background work starts until a terminal runs. |
| `strm.Into(sink)` + `<-strm.Open(ctx)` | `s.Into(ctx, sink) error` | Returns `error` directly; also see `Collect`, `First`, `Count`, `Reduce`, `GroupBy`, `All`. |

### Sources

| `v0.2.x` | `v0.6.0` | Notes |
| --- | --- | --- |
| `sources.Slice(xs)` | `automi.FromSlice(xs)` | Checks `ctx.Err()` before each item. |
| `sources.Chan(ch)` | `automi.FromChan(ch)` | Checks `ctx.Err()` before and inside `select`. |
| `sources.CSV(r)` | `automi.FromCSV(r, opts...)` | Supports `Comma(r)` and `SkipHeader()`. |
| `sources.Scanner(r)` | `automi.FromLines(r, opts...)` | Supports `MaxLineSize(n)`. |
| `sources.Reader(r)` | `automi.FromReader(r, opts...)` | Supports `ChunkSize(n)` (default 32 KiB). |
| Custom `api.Source` | `Source[T]` + `From(src)` or `FromFunc(next, opts...)` | `FromFunc` accepts `Policy`; `io.EOF` maps to `ErrStop` before policy evaluation. |

### Operators & Windowing

| `v0.2.x` | `v0.6.0` | Notes |
| --- | --- | --- |
| `exec.Filter(fn)` | `s.Filter(pred)` | Pure predicate `func(T) bool`. |
| `exec.Map(fn)` / `exec.Execute(fn)` | `s.Map(fn)` / `s.TryMap(fn, opts...)` / `s.ParMap(fn, opts...)` | Use `TryMap` or `ParMap` for context-aware fallible work and `Policy`. |
| `flat.Slice` / `flat.Map` | `s.FlatMap(fn)` / `s.TryFlatMap(fn)` | Returns `iter.Seq[U]` or `iter.Seq2[U, error]`. |
| `window.Batch` / `window.Size` / `window.Duration` | `automi.Batch(s, automi.MaxSize(n), automi.MaxWait(d))` | Package-level due to Go's instantiation-cycle rule. Default `MaxSize` is `1024`; `MaxWait` flushes idle partial batches. |

### Reflection Aggregations & Sorting

Runtime reflection helpers were removed in favor of typed Go functions:

| `v0.2.x` | `v0.6.0` |
| --- | --- |
| `exec.GroupByStructField`, `GroupByIndex`, `GroupByMapKey` | `s.GroupBy(ctx, func(v T) K { ... })` |
| `exec.Sum`, `SumByIndex`, `SumByStructField`, `SumByMapKey`, `SumAll1D`, `SumAll2D` | `s.Reduce(ctx, init, func(acc U, v T) U { ... })` or running `s.Scan(init, fn)` |
| `exec.SortSlice`, `SortSliceByIndex`, `SortByStructField`, `SortByMapKey`, `SortWithFunc` | `slices.SortFunc` on `Collect` output or inside `Map` over a `Batch` slice |

### Sinks, Logging & Routing

| `v0.2.x` | `v0.6.0` | Notes |
| --- | --- | --- |
| `sinks.Slice` | `automi.ToSlice(&dst)` or `s.Collect(ctx)` | Returns `ErrNilSink` on `nil` pointer. |
| `sinks.Channel(ch)` | `automi.ToChan(ch, automi.CloseOnDone())` | Honors `ctx.Done()`. |
| `sinks.Func(fn)` | `automi.ToFunc(fn, opts...)` | Accepts `Policy`. For mid-pipeline side effects, use `s.Each` or `s.ParEach`. |
| `sinks.Writer(w)` | `automi.ToWriter[T](w)` | Accepts `~[]byte \| ~string`. |
| `sinks.CSV(w)` | `automi.ToCSV(w, opts...)` | Supports `Comma(r)` and flushes on exit. |
| `sinks.Discard` | `automi.Discard[T]()` | Drains upstream and returns the first error. |
| `sinks.Slog` / `strm.WithLogSink` | `s.Tap` or `ToFunc` with stdlib `log/slog` | Route typed per-item errors with `s.ErrorInto(sink)`. |
| Manual multi-sink goroutines | `automi.SinkRoute(opts...)` | Broadcasts by default; add `Router(fn)` and `Fallback(sink)` for dynamic routing. |

Higher-order sink composition uses the `Sink*` prefix (`SinkFunc`, `SinkStream`, `SinkIsolate`, `SinkRoute`).

---

## Concurrency, Resilience & Teardown

- **Bounded workers:** Replace `ExecOperator.SetConcurrency(n)` with `s.ParMap(fn, automi.Workers(n), automi.Ordered(), automi.BufferSize(m))` or `s.ParEach(...)`. `Workers(1)` without `BufferSize` runs inline without spawning goroutines.
- **Per-item resilience:** Compose `automi.NewPolicy().Timeout(d).Retry(attempts, backoff, opts...).CircuitBreaker(threshold, resetAfter)` and pass the `Policy` directly to `FromFunc`, `TryMap`, `ParMap`, `Each`, `ParEach`, or `ToFunc`.
- **Overflow control:** Use `s.Buffer(size, opts...)` or `s.BufferDrop(size, onDrop, opts...)` with `Block()`, `DropOldest()`, or `DropNewest()`.
- **Cancellation & shutdown:** Every concurrent stage (`ParMap`, `ParEach`, timed `Batch`, `Buffer`/`BufferDrop`, `Debounce`, `Sample`, `ErrorInto`, `Merge`, `Zip`, `SinkRoute`) owns a child `context.WithCancel` and waits on `sync.WaitGroup.Wait()` before returning. Return `automi.ErrStop` to stop cleanly early, or break out of `for v, err := range s.All(ctx)`.
- **No silent error-drain deadlock:** `Stream.Open` error-draining issues are eliminated because errors propagate directly through `iter.Seq2[T, error]` and terminal return values.

See [API Reference](../reference/api.md), [Options & Defaults](../reference/options.md), and [Errors & Cancellation](../reference/errors.md) for complete contracts.
