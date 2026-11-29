package automi_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vladimirvivien/automi"
)

func TestBatchBySize(t *testing.T) {
	t.Run("splits into MaxSize batches with trailing partial and fresh slices", func(t *testing.T) {
		batches, err := automi.Batch(
			automi.FromSlice([]int{1, 2, 3, 4, 5, 6, 7}),
			automi.MaxSize(3),
		).Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if len(batches) != 3 {
			t.Fatalf("len(batches) = %d, want 3", len(batches))
		}
		if !slices.Equal(batches[0], []int{1, 2, 3}) ||
			!slices.Equal(batches[1], []int{4, 5, 6}) ||
			!slices.Equal(batches[2], []int{7}) {
			t.Fatalf("batches = %v", batches)
		}
		// Ensure modifying an earlier batch slice does not alias subsequent batches.
		batches[0][0] = 999
		if batches[1][0] != 4 {
			t.Fatalf("batch slices aliased: %v", batches)
		}
	})

	t.Run("flushes partial batch before yielding upstream error", func(t *testing.T) {
		errBoom := errors.New("boom")
		src := automi.FromSeq2(func(yield func(int, error) bool) {
			if !yield(1, nil) || !yield(2, nil) {
				return
			}
			yield(0, errBoom)
		})

		var got [][]int
		var gotErr error
		for b, err := range automi.Batch(src, automi.MaxSize(5)).All(t.Context()) {
			if err != nil {
				gotErr = err
				break
			}
			got = append(got, b)
		}
		if !errors.Is(gotErr, errBoom) {
			t.Fatalf("gotErr = %v, want errBoom", gotErr)
		}
		if len(got) != 1 || !slices.Equal(got[0], []int{1, 2}) {
			t.Fatalf("got batches = %v, want [[1 2]]", got)
		}
	})
}

func TestBatchSizeOrWait(t *testing.T) {
	t.Run("flushes idle partial batch after MaxWait and flushes tail on EOF", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ch := make(chan int)
			go func() {
				defer close(ch)
				ch <- 1
				ch <- 2
				// Pause longer than MaxWait so timer flushes [1 2].
				time.Sleep(150 * time.Millisecond)
				// Send MaxSize items quickly to verify size flush before MaxWait.
				ch <- 3
				ch <- 4
				ch <- 5
				// Final single item flushed immediately when channel closes.
				ch <- 6
			}()

			start := time.Now()
			type timedBatch struct {
				items []int
				at    time.Duration
			}
			var got []timedBatch
			for b, err := range automi.Batch(
				automi.FromChan(ch),
				automi.MaxSize(3),
				automi.MaxWait(100*time.Millisecond),
			).All(t.Context()) {
				if err != nil {
					t.Fatalf("Batch() err = %v", err)
				}
				got = append(got, timedBatch{items: b, at: time.Since(start)})
			}

			if len(got) != 3 {
				t.Fatalf("len(got) = %d, want 3 (%v)", len(got), got)
			}
			if !slices.Equal(got[0].items, []int{1, 2}) || got[0].at != 100*time.Millisecond {
				t.Fatalf("batch[0] = %+v, want {[1 2] 100ms}", got[0])
			}
			if !slices.Equal(got[1].items, []int{3, 4, 5}) || got[1].at != 150*time.Millisecond {
				t.Fatalf("batch[1] = %+v, want {[3 4 5] 150ms}", got[1])
			}
			if !slices.Equal(got[2].items, []int{6}) || got[2].at != 150*time.Millisecond {
				t.Fatalf("batch[2] = %+v, want {[6] 150ms}", got[2])
			}
		})
	})

	t.Run("cancels cleanly while waiting on MaxWait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			ch := make(chan int)

			go func() {
				ch <- 42
				<-ctx.Done()
			}()

			var gotErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, gotErr = automi.Batch(
					automi.FromChan(ch),
					automi.MaxSize(10),
					automi.MaxWait(5*time.Second),
				).Collect(ctx)
			}()

			synctest.Wait()
			cancel()
			<-done

			if !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("gotErr = %v, want context.Canceled", gotErr)
			}
		})
	})
}
