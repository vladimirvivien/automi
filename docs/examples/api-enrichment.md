# API Enrichment & Dead-Letter Queue

This program reads CSV order rows, retries transient lookup errors, protects the downstream lookup with a circuit breaker, routes permanently malformed rows to an in-memory dead-letter slice, applies tier discounts via `Chain`, preserves order through `ParMap`, and writes enriched CSV output.

## What It Exercises

- `FromCSV` with `SkipHeader`
- `Step` composition using `Do`, `Retry` (`Jitter`, `MaxDelay`), `CircuitBreaker`, `OnError`, `Chain`, and `Then`
- Bounded ordered concurrency with `ParMap`, `Workers`, and `Ordered`
- Streaming CSV serialization via `ToCSV`

## Complete Program

```go
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vladimirvivien/automi"
)

type Order struct {
	ID       string
	Customer string
	SKU      string
	Qty      int
	Cents    int
}

type DeadLetter struct {
	Row []string
	Err error
}

func main() {
	csvData := strings.Join([]string{
		"order_id,customer,sku,qty",
		"ord-101,acme,widget,2",
		"ord-102,globex,gadget,bad_qty",
		"ord-103,initech,widget,5",
		"ord-104,umbrella,unknown_sku,1",
		"ord-105,acme,sensor,3",
	}, "\n")

	catalog := map[string]int{
		"widget": 1200,
		"gadget": 2500,
		"sensor": 900,
	}

	var transientAttempts atomic.Int32
	var dlqMu sync.Mutex
	var dlq []DeadLetter

	// Step 1: Parse CSV fields and look up unit price with transient retry.
	parseAndPrice := automi.Do(func(_ context.Context, row []string) (Order, error) {
		if len(row) != 4 {
			return Order{}, errors.New("expected 4 columns")
		}
		qty, err := strconv.Atoi(row[3])
		if err != nil {
			return Order{}, fmt.Errorf("invalid qty %q: %w", row[3], err)
		}
		// Simulate one transient failure for ord-103 before succeeding on retry.
		if row[0] == "ord-103" && transientAttempts.Add(1) == 1 {
			return Order{}, errors.New("pricing timeout")
		}
		price, ok := catalog[row[2]]
		if !ok {
			return Order{}, fmt.Errorf("unknown sku %q", row[2])
		}
		return Order{
			ID:       row[0],
			Customer: row[1],
			SKU:      row[2],
			Qty:      qty,
			Cents:    price * qty,
		}, nil
	}).
		Retry(3, 15*time.Millisecond, automi.Jitter(0.2), automi.MaxDelay(60*time.Millisecond)).
		CircuitBreaker(5, 5*time.Second).
		OnError(func(_ context.Context, row []string, err error) error {
			dlqMu.Lock()
			dlq = append(dlq, DeadLetter{Row: row, Err: err})
			dlqMu.Unlock()
			return automi.ErrSkip
		})

	// Step 2: Chain validation and customer discount computation.
	applyPricingRules := automi.Chain(
		automi.Do(func(_ context.Context, o Order) (Order, error) {
			if o.Qty <= 0 {
				return Order{}, automi.ErrSkip
			}
			return o, nil
		}),
		automi.Do(func(_ context.Context, o Order) (Order, error) {
			if o.Customer == "acme" {
				o.Cents = o.Cents * 90 / 100 // 10% volume discount
			}
			return o, nil
		}),
	)

	enrichStep := parseAndPrice.Then(applyPricingRules)

	var out bytes.Buffer
	ctx := context.Background()

	err := automi.FromCSV(strings.NewReader(csvData), automi.SkipHeader()).
		ParMap(enrichStep, automi.Workers(4), automi.Ordered()).
		Map(func(o Order) []string {
			return []string{o.ID, o.Customer, o.SKU, strconv.Itoa(o.Qty), strconv.Itoa(o.Cents)}
		}).
		Into(ctx, automi.ToCSV(&out))
	if err != nil {
		fmt.Fprintf(os.Stderr, "pipeline failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("=== Enriched CSV ===")
	fmt.Print(out.String())
	fmt.Println("=== Dead Letters ===")
	for _, d := range dlq {
		fmt.Printf("row=%v err=%v\n", d.Row, d.Err)
	}
}
```

## Expected Output

CSV rows appear in deterministic input order (`Ordered()`), while DLQ entries reflect worker completion order:

```text
=== Enriched CSV ===
ord-101,acme,widget,2,2160
ord-103,initech,widget,5,6000
ord-105,acme,sensor,3,2430
=== Dead Letters ===
row=[ord-102 globex gadget bad_qty] err=invalid qty "bad_qty": strconv.Atoi: parsing "bad_qty": invalid syntax
row=[ord-104 umbrella unknown_sku 1] err=unknown sku "unknown_sku"
```

Notice `ord-103` recovered automatically on its second retry attempt while `ord-102` and `ord-104` landed cleanly in `dlq` without halting valid rows or breaking output ordering.
