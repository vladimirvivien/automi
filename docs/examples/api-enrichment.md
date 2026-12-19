# API Enrichment & Dead-Letter Queue

This program reads CSV order rows, applies a reusable `Policy` (exponential retry with jitter and a circuit breaker), routes failed rows to a typed dead-letter sink via `ErrorInto`, preserves order through `ParMap`, and writes enriched CSV output.

## What It Exercises

- `FromCSV` with `SkipHeader`
- Type-agnostic `Policy` (`NewPolicy`, `Retry`, `Jitter`, `MaxDelay`, `CircuitBreaker`)
- Typed dead-letter routing via `ErrorInto`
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

func (d *DeadLetter) Error() string {
	return fmt.Sprintf("row=%v err=%v", d.Row, d.Err)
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
	var dlq []*DeadLetter

	pricingPolicy := automi.NewPolicy().
		Retry(3, 15*time.Millisecond,
			automi.Jitter(0.2),
			automi.MaxDelay(60*time.Millisecond),
			automi.RetryIf(func(err error) bool {
				var dl *DeadLetter
				return !errors.As(err, &dl)
			}),
		).
		CircuitBreaker(5, 5*time.Second)

	parseAndPrice := func(_ context.Context, row []string) (Order, error) {
		if len(row) != 4 {
			return Order{}, &DeadLetter{Row: row, Err: errors.New("expected 4 columns")}
		}
		qty, err := strconv.Atoi(row[3])
		if err != nil {
			return Order{}, &DeadLetter{Row: row, Err: fmt.Errorf("invalid qty %q: %w", row[3], err)}
		}
		// Simulate one transient failure for ord-103 before succeeding on retry.
		if row[0] == "ord-103" && transientAttempts.Add(1) == 1 {
			return Order{}, errors.New("pricing timeout")
		}
		price, ok := catalog[row[2]]
		if !ok {
			return Order{}, &DeadLetter{Row: row, Err: fmt.Errorf("unknown sku %q", row[2])}
		}
		if qty <= 0 {
			return Order{}, automi.ErrSkip
		}
		cents := price * qty
		if row[1] == "acme" {
			cents = cents * 90 / 100 // 10% volume discount
		}
		return Order{
			ID:       row[0],
			Customer: row[1],
			SKU:      row[2],
			Qty:      qty,
			Cents:    cents,
		}, nil
	}

	var out bytes.Buffer
	ctx := context.Background()

	err := automi.FromCSV(strings.NewReader(csvData), automi.SkipHeader()).
		ParMap(parseAndPrice, automi.Workers(4), automi.Ordered(), pricingPolicy).
		ErrorInto(automi.ToSlice(&dlq)).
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
		fmt.Println(d.Error())
	}
}
```

## Expected Output

CSV rows appear in deterministic input order (`Ordered()`), while DLQ entries reflect worker completion order on the serialized `ErrorInto` sink:

```text
=== Enriched CSV ===
ord-101,acme,widget,2,2160
ord-103,initech,widget,5,6000
ord-105,acme,sensor,3,2430
=== Dead Letters ===
row=[ord-102 globex gadget bad_qty] err=invalid qty "bad_qty": strconv.Atoi: parsing "bad_qty": invalid syntax
row=[ord-104 umbrella unknown_sku 1] err=unknown sku "unknown_sku"
```

`ord-103` recovers on its second retry attempt inside `pricingPolicy`, while `*DeadLetter` failures from `ord-102` and `ord-104` route to `dlq` via `ErrorInto` without halting valid rows or breaking output ordering.
