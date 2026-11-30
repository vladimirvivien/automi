# Automi Examples

Complete, runnable Go 1.27 examples for Automi v0.5 live on the [Automi documentation site](https://vladimirvivien.github.io/automi/examples/):

- [API Enrichment & DLQ](https://vladimirvivien.github.io/automi/examples/api-enrichment/) — `FromCSV`, `Do` / `Retry` / `CircuitBreaker` / `OnError`, `Chain`, `Then`, ordered `ParMap`, and `ToCSV`
- [Multi-Region Log Pipeline](https://vladimirvivien.github.io/automi/examples/log-aggregation/) — `Merge`, `BufferDrop` (`DropOldest`), `Filter`, `TryMap`, `RateLimit`, and timed `Batch`
- [Alerts, FanOut & ParEach](https://vladimirvivien.github.io/automi/examples/webhook-fanout/) — `Debounce`, `FanOut` (`ToWriter` + `ToChan` `CloseOnDone`), and concurrent `ParEach`
- [Stream Reconciliation](https://vladimirvivien.github.io/automi/examples/reconciliation/) — `Zip`, `FlatMap`, `TryMap`, `GroupBy`, and `Reduce`

Standalone sample programs from earlier releases remain archived in [vladimirvivien/automi-examples](https://github.com/vladimirvivien/automi-examples).
