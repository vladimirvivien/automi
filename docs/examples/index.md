# Examples

Complete runnable Go 1.27 programs showing Automi components working together on realistic workloads. Every page is self-contained with only the standard library and `github.com/vladimirvivien/automi`.

| Example | Scenario | Primitives Exercised |
|---|---|---|
| **[API Enrichment & DLQ](api-enrichment.md)** | Parse CSV orders, retry a flaky pricing endpoint with a circuit breaker, route bad rows to a typed DLQ via `ErrorInto`, and emit enriched CSV in order. | `FromCSV`, `SkipHeader`, `NewPolicy`, `Retry`, `Jitter`, `MaxDelay`, `CircuitBreaker`, `ErrorInto`, `ParMap`, `Workers`, `Ordered`, `ToCSV` |
| **[Multi-Region Log Pipeline](log-aggregation.md)** | Merge regional log streams, shed bursts without blocking producers, pace downstream writes, and flush batches on size or timeout. | `FromChan`, `Merge`, `BufferDrop`, `DropOldest`, `Filter`, `TryMap`, `RateLimit`, `Burst`, `Batch`, `MaxSize`, `MaxWait`, `ToFunc` |
| **[Alerts, SinkRoute & ParEach](webhook-fanout.md)** | Collapse flapping state alerts, broadcast audit logs and alerts concurrently with `SinkRoute`, and dispatch webhooks across bounded `ParEach` workers. | `Debounce`, `SinkRoute`, `Route`, `ToWriter`, `ToChan`, `CloseOnDone`, `ParEach` |
| **[Stream Reconciliation](reconciliation.md)** | Pair orders against settlement records by position, expand invoice lines, filter discrepancies, group by region, and sum totals. | `FromSeq`, `Zip`, `Pair`, `FlatMap`, `TryMap`, `ErrSkip`, `GroupBy`, `Reduce` |
