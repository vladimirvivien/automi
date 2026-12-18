# Components

Automi organizes streaming primitives into eight focused guides inside package `automi`. Pick a category below to see exact signatures, defaults, cancellation rules, and runnable examples.

![Automi pipeline architecture flowing from sources through filters, parallel workers, and timed batching into sinks](../assets/images/hero-pipeline.png)

## Component Categories

| Guide | Primitives Covered | Use Case | End-to-End Example |
|---|---|---|---|
| **[Sources & I/O](sources.md)** | `From`, `FromSlice`, `FromChan`, `FromSeq`, `FromSeq2`, `FromFunc`, `FromCSV`, `FromLines`, `FromReader` | Feed slices, channels, iterators, readers, CSV rows, and pull functions into a `Stream[T]`. | [API Enrichment](../examples/api-enrichment.md) |
| **[Synchronous Transforms](transforms.md)** | `Filter`, `Take`, `TakeWhile`, `Drop`, `DropWhile`, `Dedup`, `Tap`, `Map`, `Scan`, `TryMap`, `FlatMap`, `TryFlatMap`, `Through` | Transform, filter, accumulate, expand, and inspect items inline with zero extra goroutines. | [Stream Reconciliation](../examples/reconciliation.md) |
| **[Steps & Resilience](steps.md)** | `Step`, `Do`, `DoErr`, `Then`, `Chain`, `Run`, `Timeout`, `Retry`, `CircuitBreaker`, `OnError`, `Recover`, `ErrorInto` | Compose reusable fallible pipelines with deadlines, retries, circuit breaking, and typed error routing. | [API Enrichment & DLQ](../examples/api-enrichment.md) |
| **[Bounded Concurrency](concurrency.md)** | `ParMap`, `Workers`, `Ordered`, `BufferSize`, `ParEach` | Scale CPU or I/O stages across bounded worker pools and run concurrent side-effect terminals. | [Alerts, FanOut & ParEach](../examples/webhook-fanout.md) |
| **[Batching & Flow Control](flow-control.md)** | `Batch`, `MaxSize`, `MaxWait`, `Buffer`, `BufferDrop`, `RateLimit`, `Debounce` | Group batches, shed bursts cleanly, pace emissions, and collapse noisy updates. | [Multi-Region Log Pipeline](../examples/log-aggregation.md) |
| **[Stream Combinators](combinators.md)** | `Concat`, `Merge`, `Zip`, `Pair`, `FanOut` | Combine multiple streams sequentially, concurrently, or in lockstep, or broadcast to multiple sinks. | [Stream Reconciliation](../examples/reconciliation.md) |
| **[Sinks & Terminals](sinks.md)** | `ToSlice`, `ToChan`, `ToFunc`, `ToWriter`, `ToCSV`, `Discard`, `MapSink`, `StreamSink`, `BufferSink`, `IsolateErrors`, `Into`, `Collect`, `First`, `Count`, `Each`, `ParEach`, `Reduce`, `GroupBy`, `All` | Drive execution, wrap or isolate sinks, and write stream output to Go targets and writers. | [Alerts, FanOut & ParEach](../examples/webhook-fanout.md) |
| **[Custom Sources & Sinks](extensions.md)** | `Source[T]`, `Sink[T]`, `SinkFunc[T]`, `FromFunc` | Integrate external brokers, RPC streams, databases, and custom endpoints without adding dependencies. | — |
