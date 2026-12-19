package automi_test

import (
	"context"
	"iter"
	"testing"
	"time"

	"github.com/vladimirvivien/automi"
)

func makeBenchData(n int) []int {
	data := make([]int, n)
	for i := range data {
		data[i] = i
	}
	return data
}

func BenchmarkSyncFusedChain(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			Filter(func(n int) bool { return n%2 == 0 }).
			Map(func(n int) int { return n * 3 }).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParMapUnordered(b *testing.B) {
	data := makeBenchData(1000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			ParMap(func(_ context.Context, n int) (int, error) {
				return n * 3, nil
			}, automi.Workers(4)).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParMapOrdered(b *testing.B) {
	data := makeBenchData(1000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			ParMap(func(_ context.Context, n int) (int, error) {
				return n * 3, nil
			}, automi.Workers(4), automi.Ordered()).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBatchSizeOnly(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.Batch(automi.FromSlice(data), automi.MaxSize(64)).
			Into(ctx, automi.Discard[[]int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBatchTimed(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.Batch(automi.FromSlice(data), automi.MaxSize(64), automi.MaxWait(time.Second)).
			Into(ctx, automi.Discard[[]int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParMapSerialFastPath(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			ParMap(func(_ context.Context, n int) (int, error) {
				return n * 3, nil
			}, automi.Workers(1)).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParEach(b *testing.B) {
	data := makeBenchData(1000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			ParEach(func(_ context.Context, _ int) error {
				return nil
			}, automi.Workers(4)).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPolicyNoOp(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	pol := automi.NewPolicy()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			ParMap(func(_ context.Context, n int) (int, error) {
				return n + 1, nil
			}, automi.Workers(1), pol).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPolicyWithBreakerRetry(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	pol := automi.NewPolicy().Retry(2, 0).CircuitBreaker(5, time.Second)
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			TryMap(func(_ context.Context, n int) (int, error) {
				return n + 1, nil
			}, pol).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScan(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			Scan(0, func(acc, v int) int { return acc + v }).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTryFlatMap(b *testing.B) {
	data := makeBenchData(1000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			TryFlatMap(func(_ context.Context, n int) iter.Seq2[int, error] {
				return func(yield func(int, error) bool) {
					if !yield(n, nil) {
						return
					}
					yield(n+1, nil)
				}
			}).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDedup(b *testing.B) {
	data := makeBenchData(10000)
	for i := range data {
		data[i] /= 2
	}
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			Dedup(func(a, b int) bool { return a == b }).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTryMapHappyPath(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			TryMap(func(_ context.Context, n int) (int, error) { return n * 2, nil }).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTryMapWithErrorIntoHappyPath(b *testing.B) {
	data := makeBenchData(10000)
	ctx := b.Context()
	errSink := automi.Discard[error]()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		err := automi.FromSlice(data).
			TryMap(func(_ context.Context, n int) (int, error) { return n * 2, nil }).
			ErrorInto(errSink).
			Into(ctx, automi.Discard[int]())
		if err != nil {
			b.Fatal(err)
		}
	}
}
