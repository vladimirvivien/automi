# Components

Automi organizes streaming primitives into seven focused building blocks inside package `automi`. Pick a category below to see exact signatures, defaults, cancellation semantics, and runnable examples.

```mermaid
flowchart LR
    Src["Sources & I/O<br/>From*"] --> Sync["Sync Transforms<br/>Filter, Map, TryMap, FlatMap"]
    Sync --> Conc["Concurrency & Steps<br/>ParMap, Step.Do/Then/Chain"]
    Conc --> Flow["Flow Control<br/>Batch, Buffer, RateLimit, Debounce"]
    Flow --> Sink["Sinks & Terminals<br/>Into, ParEach, Collect, All"]
```

## Component Categories

| Guide | Primitives Covered | Use Case |
|---|---|---|
| **[Sources & I/O](sources.md)** | `From`, `FromSlice`, `FromChan`, `FromSeq`, `FromSeq2`, `FromFunc`, `FromCSV`, `FromLines`, `FromReader` | Feed slices, channels, iterators, readers, CSV rows, and pull functions into a `Stream[T]`. |
| **[Synchronous Transforms](transforms.md)** | `Filter`, `Take`, `Drop`, `Tap`, `Map`, `TryMap`, `FlatMap`, `Through` | Transform, filter, expand, and inspect items inline with zero extra goroutines. |
| **[Steps & Resilience](steps.md)** | `Step`, `Do`, `Then`, `Chain`, `Retry`, `CircuitBreaker`, `OnError` | Compose reusable fallible pipelines with retries, circuit breaking, and dead-letter handling. |
| **[Bounded Concurrency](concurrency.md)** | `ParMap`, `Workers`, `Ordered`, `BufferSize`, `ParEach` | Scale CPU or I/O stages across bounded worker pools and run concurrent side-effect terminals. |
| **[Batching & Flow Control](flow-control.md)** | `Batch`, `MaxSize`, `MaxWait`, `Buffer`, `BufferDrop`, `RateLimit`, `Debounce` | Group batches, shed bursts cleanly, pace emissions, and collapse noisy updates. |
| **[Stream Combinators](combinators.md)** | `Concat`, `Merge`, `Zip`, `Pair`, `FanOut` | Combine multiple streams sequentially, concurrently, or in lockstep, or broadcast to multiple sinks. |
| **[Sinks & Terminals](sinks.md)** | `ToSlice`, `ToChan`, `ToFunc`, `ToWriter`, `ToCSV`, `Discard`, `Into`, `Collect`, `Each`, `ParEach`, `Reduce`, `GroupBy`, `All` | Drive execution and write stream output to Go targets and writers. |
| **[Custom Sources & Sinks](extensions.md)** | `Source[T]`, `Sink[T]`, `SinkFunc[T]`, `FromFunc` | Integrate external brokers, RPC streams, databases, and custom endpoints without adding dependencies. |
