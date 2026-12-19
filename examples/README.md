# Automi Examples

Complete, runnable Go 1.27 examples for Automi live on the [Automi documentation site](https://vladimirvivien.github.io/automi/examples/):

- [API Enrichment & DLQ](https://vladimirvivien.github.io/automi/examples/api-enrichment/) — `FromCSV`, `Policy` (`Retry`, `CircuitBreaker`), `ErrorInto`, ordered `ParMap`, and `ToCSV`
- [Multi-Region Log Pipeline](https://vladimirvivien.github.io/automi/examples/log-aggregation/) — `Merge`, `BufferDrop` (`DropOldest`), `Filter`, `TryMap`, `RateLimit`, and timed `Batch`
- [Alerts, SinkRoute & ParEach](https://vladimirvivien.github.io/automi/examples/webhook-fanout/) — `Debounce`, `SinkRoute` (`ToWriter` + `ToChan` `CloseOnDone`), and intermediate `ParEach`
- [Stream Reconciliation](https://vladimirvivien.github.io/automi/examples/reconciliation/) — `Zip`, `FlatMap`, `TryMap`, `GroupBy`, and `Reduce`

Standalone sample programs from earlier releases remain archived in [vladimirvivien/automi-examples](https://github.com/vladimirvivien/automi-examples).
