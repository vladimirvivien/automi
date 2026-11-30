# Multi-Region Log Pipeline

This program merges concurrent log channels from two regions, absorbs burst traffic with `BufferDrop`, parses and filters warning/error events inline, paces storage writes with `RateLimit`, and flushes variable-size batches using `Batch`.

## What It Exercises

- Concurrent fan-in with `FromChan` and `Merge`
- Bounded overflow shedding with `BufferDrop` and `DropOldest`
- Inline parsing and filtering via `Filter` and `TryMap`
- Token-bucket pacing (`RateLimit`, `Burst`) and size-or-wait batching (`Batch`, `MaxSize`, `MaxWait`)

## Complete Program

```go
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vladimirvivien/automi"
)

type LogEntry struct {
	Region  string
	Level   string
	Message string
}

func emitLogs(ctx context.Context, region string, lines []string) <-chan string {
	ch := make(chan string)
	go func() {
		defer close(ch)
		for _, line := range lines {
			select {
			case ch <- region + "|" + line:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

func main() {
	ctx := context.Background()

	east := emitLogs(ctx, "us-east", []string{
		"INFO|health check ok",
		"WARN|retry queue elevated",
		"ERROR|db timeout on shard-2",
		"DEBUG|cache hit",
	})
	west := emitLogs(ctx, "eu-west", []string{
		"ERROR|tls handshake failed",
		"INFO|worker started",
		"WARN|disk usage at 82%",
		"malformed line without delimiter",
	})

	var dropped atomic.Int64

	alertLogs := automi.Merge(automi.FromChan(east), automi.FromChan(west)).
		BufferDrop(32, func(_ string) {
			dropped.Add(1)
		}, automi.DropOldest()).
		Filter(func(raw string) bool {
			return !strings.Contains(raw, "|DEBUG|")
		}).
		TryMap(func(_ context.Context, raw string) (LogEntry, error) {
			parts := strings.SplitN(raw, "|", 3)
			if len(parts) != 3 {
				return LogEntry{}, automi.ErrSkip
			}
			if parts[1] != "WARN" && parts[1] != "ERROR" {
				return LogEntry{}, automi.ErrSkip
			}
			return LogEntry{Region: parts[0], Level: parts[1], Message: parts[2]}, nil
		}).
		RateLimit(200, automi.Burst(8))

	err := automi.Batch(alertLogs, automi.MaxSize(2), automi.MaxWait(50*time.Millisecond)).
		Into(ctx, automi.ToFunc(func(_ context.Context, batch []LogEntry) error {
			fmt.Printf("flushed %d log(s): %+v\n", len(batch), batch)
			return nil
		}))
	if err != nil {
		fmt.Fprintf(os.Stderr, "log pipeline error: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("dropped due to backpressure: %d\n", dropped.Load())
}
```

## Expected Output

Because `Merge` receives concurrently from both channels, batch groupings may interleave in non-deterministic order:

```text
flushed 2 log(s): [{Region:eu-west Level:ERROR Message:tls handshake failed} {Region:us-east Level:WARN Message:retry queue elevated}]
flushed 2 log(s): [{Region:us-east Level:ERROR Message:db timeout on shard-2} {Region:eu-west Level:WARN Message:disk usage at 82%}]
dropped due to backpressure: 0
```
