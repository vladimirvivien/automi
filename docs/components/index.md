# Components

Automi organizes streaming primitives into eight focused guides inside package `automi`. Pick a category below to see exact signatures, defaults, cancellation rules, and runnable examples.

![Automi pipeline architecture flowing from sources through filters, parallel workers, and timed batching into sinks](../assets/images/hero-pipeline.png)

## Component Categories

| Guide | Primitives Covered | Use Case | End-to-End Example |
|---|---|---|---|
| **[Sources & I/O](sources.md)** | `From`, `FromSlice`, `FromChan`, `FromSeq`, `FromSeq2`, `FromFunc`, `FromCSV`, `FromLines`, `FromReader` | Feed slices, channels, iterators, readers, CSV rows, and pull functions into a `Stream[T]`. | [API Enrichment](../examples/api-enrichment.md) |
| **[Synchronous Transforms](transforms.md)** | `Filter`, `Take`, `TakeWhile`, `Drop`, `DropWhile`, `Dedup`, `Tap`, `Each`, `Map`, `Scan`, `TryMap`, `FlatMap`, `TryFlatMap`, `Through` | Transform, filter, accumulate, expand, and run inline side effects with zero extra goroutines. | [Stream Reconciliation](../examples/reconciliation.md) |
| **[Policies & Resilience](policies.md)** | `Policy`, `NewPolicy`, `Timeout`, `Retry`, `CircuitBreaker`, `Do`, `ErrorInto` | Compose type-agnostic deadlines, retries, and circuit breakers across fallible nodes, and route escaping errors. | [API Enrichment & DLQ](../examples/api-enrichment.md) |
| **[Bounded Concurrency](concurrency.md)** | `ParMap`, `ParEach`, `Workers`, `Ordered`, `BufferSize` | Scale transforms and side-effect stages across bounded worker pools with optional order preservation. | [Alerts, SinkRoute & ParEach](../examples/webhook-fanout.md) |
| **[Batching & Flow Control](flow-control.md)** | `Batch`, `MaxSize`, `MaxWait`, `Buffer`, `BufferDrop`, `RateLimit`, `Debounce`, `Sample` | Group batches, shed bursts, pace emissions, collapse bursts, and sample live streams. | [Multi-Region Log Pipeline](../examples/log-aggregation.md) |
| **[Stream Combinators](combinators.md)** | `Concat`, `Merge`, `Zip`, `Pair` | Combine multiple streams sequentially, concurrently, or in lockstep into one `Stream`. | [Stream Reconciliation](../examples/reconciliation.md) |
| **[Sinks & Terminals](sinks.md)** | `ToSlice`, `ToChan`, `ToFunc`, `ToWriter`, `ToCSV`, `Discard`, `SinkFunc`, `SinkStream`, `SinkIsolate`, `SinkRoute`, `Into`, `Collect`, `First`, `Count`, `Reduce`, `GroupBy`, `All` | Execute pipelines, broadcast or dynamically route across sinks, isolate failures, and write output. | [Alerts, SinkRoute & ParEach](../examples/webhook-fanout.md) |
| **[Custom Sources & Sinks](extensions.md)** | `Source[T]`, `Sink[T]`, `SinkFunc[T]`, `FromFunc` | Integrate external brokers, RPC streams, databases, and custom endpoints without adding dependencies. | — |
