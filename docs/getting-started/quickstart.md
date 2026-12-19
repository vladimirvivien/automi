# Quickstart

This tutorial builds a complete Automi pipeline that parses CSV input with a reusable resilience `Policy`, routes bad rows through `ErrorInto`, runs bounded concurrent workers, paces throughput, and flushes size-or-time batches.

## Build the Pipeline

Create a `main.go` file with the following program:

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
	csvInput := "id,val\n1,10\n2,bad\n3,30\n4,5\n5,25\n"

	apiPolicy := automi.NewPolicy().
		Timeout(2*time.Second).
		Retry(3, 25*time.Millisecond, automi.Jitter(0.2)).
		CircuitBreaker(5, 30*time.Second)

	parseAndScale := func(_ context.Context, row []string) (Record, error) {
		v, err := strconv.Atoi(row[1])
		if err != nil {
			return Record{}, err
		}
		if v < 10 {
			return Record{}, automi.ErrSkip
		}
		return Record{ID: row[0], Value: v * 2}, nil
	}

	errSink := automi.SinkIsolate(automi.ToFunc(func(_ context.Context, err error) error {
		fmt.Fprintf(os.Stderr, "skipped row: %v\n", err)
		return nil
	}), nil)

	ctx := context.Background()

	records := automi.FromCSV(strings.NewReader(csvInput), automi.SkipHeader()).
		ParMap(parseAndScale, automi.Workers(4), automi.Ordered(), apiPolicy).
		ErrorInto(errSink).
		RateLimit(100, automi.Burst(10))

	// Flush whenever 2 records collect or 200ms elapse idle.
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

Run the program:

```sh
go run .
```

You see output similar to:

```text
skipped row: strconv.Atoi: parsing "bad": invalid syntax
flushed batch: [{ID:1 Value:20} {ID:3 Value:60}]
flushed batch: [{ID:5 Value:50}]
```

## How the Stages Work Together

1. `FromCSV(..., SkipHeader())` discards the `id,val` header and emits each row lazily.
2. `apiPolicy` applies a 2-second timeout per attempt, up to 3 retry attempts with jittered backoff, and a circuit breaker around each item invocation.
3. `ParMap(..., Workers(4), Ordered(), apiPolicy)` runs across four workers while keeping `[1, 3, 5]` in original input order.
4. `ErrorInto(errSink)` intercepts parse errors escaping `ParMap` and sends them to the isolated error sink while valid rows continue flowing.
5. `Batch(..., MaxSize(2), MaxWait(200ms))` flushes `[1, 3]` as a full pair, then flushes the final `[5]` partial batch when the CSV reader reaches EOF.

## Concurrent Side-Effect Stage with `ParEach`

When a pipeline performs fallible side effects (such as publishing messages or writing database rows) before a terminal, chain `ParEach` and execute with `Into`:

```go
err := records.
	ParEach(func(ctx context.Context, r Record) error {
		fmt.Printf("published: %+v\n", r)
		return nil
	}, automi.Workers(4), apiPolicy).
	Into(ctx, automi.Discard[Record]())
```

`ParEach` runs up to 4 concurrent workers, supports `Ordered()`, `BufferSize()`, `Policy`, and `ErrorInto`, cancels sibling workers on the first unhandled error, and forwards each processed item downstream.

Next: inspect how Automi executes lazy fusion versus async boundaries in the [Execution Model](execution-model.md).
