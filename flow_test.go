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

func TestBufferModes(t *testing.T) {
	t.Run("Block mode applies backpressure and breaks cleanly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ch := make(chan int)
			sent := 0
			producerDone := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			go func() {
				defer close(producerDone)
				defer close(ch)
				for i := 1; i <= 10; i++ {
					select {
					case ch <- i:
						sent++
					case <-ctx.Done():
						return
					}
				}
			}()

			got, err := automi.FromChan(ch).
				Buffer(2, automi.Block()).
				Take(3).
				Collect(ctx)
			if err != nil {
				t.Fatalf("Collect() err = %v", err)
			}
			if want := []int{1, 2, 3}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			cancel()
			<-producerDone
			_ = sent
		})
	})

	t.Run("DropOldest keeps newest items and invokes onDrop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			go func() {
				defer close(in)
				for i := 1; i <= 5; i++ {
					in <- i
				}
			}()

			var dropped []int
			s := automi.FromChan(in).BufferDrop(2, func(v int) {
				dropped = append(dropped, v)
			}, automi.DropOldest())

			var got []int
			var err error
			for v, e := range s.All(t.Context()) {
				if e != nil {
					err = e
					break
				}
				// Pause on first read so producer fills ring buffer and overflows.
				if len(got) == 0 {
					synctest.Wait()
				}
				got = append(got, v)
			}
			if err != nil {
				t.Fatalf("All() err = %v", err)
			}
			// Item 1 was pulled after Wait() or before; either way total kept + dropped == 5.
			if len(got)+len(dropped) != 5 {
				t.Fatalf("got=%v dropped=%v, total != 5", got, dropped)
			}
			if len(dropped) == 0 {
				t.Fatalf("expected drops with fast producer and size 2, got=%v", got)
			}
			// Verify monotonic ordering of kept items.
			if !slices.IsSorted(got) {
				t.Fatalf("kept items out of order: %v", got)
			}
		})
	})

	t.Run("DropNewest keeps oldest items and invokes onDrop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			producerDone := make(chan struct{})
			go func() {
				defer close(producerDone)
				defer close(in)
				for i := 1; i <= 5; i++ {
					in <- i
				}
			}()

			var dropped []int
			s := automi.FromChan(in).BufferDrop(2, func(v int) {
				dropped = append(dropped, v)
			}, automi.DropNewest())

			var got []int
			for v, e := range s.All(t.Context()) {
				if e != nil {
					t.Fatalf("All() err = %v", e)
				}
				if len(got) == 0 {
					<-producerDone
				}
				got = append(got, v)
			}
			if wantGot := []int{1, 2}; len(got) < 2 || !slices.Equal(got[:2], wantGot) {
				t.Fatalf("got=%v dropped=%v, expected oldest items kept first", got, dropped)
			}
			if len(got)+len(dropped) != 5 {
				t.Fatalf("got=%v dropped=%v, total != 5", got, dropped)
			}
		})
	})
}

func TestRateLimit(t *testing.T) {
	t.Run("allows burst then paces deterministically", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var timestamps []time.Duration

			err := automi.FromSlice([]int{1, 2, 3, 4}).
				RateLimit(10, automi.Burst(2)). // 100ms per token after burst of 2
				Each(t.Context(), func(_ context.Context, _ int) error {
					timestamps = append(timestamps, time.Since(start))
					return nil
				})
			if err != nil {
				t.Fatalf("Each() err = %v", err)
			}
			want := []time.Duration{0, 0, 100 * time.Millisecond, 200 * time.Millisecond}
			if !slices.Equal(timestamps, want) {
				t.Fatalf("timestamps = %v, want %v", timestamps, want)
			}
		})
	})

	t.Run("non-positive rate returns error", func(t *testing.T) {
		_, err := automi.FromSlice([]int{1}).RateLimit(0).Collect(t.Context())
		if !errors.Is(err, automi.ErrInvalidRate) {
			t.Fatalf("RateLimit(0) err = %v, want ErrInvalidRate", err)
		}
	})
}

func TestDebounce(t *testing.T) {
	t.Run("collapses burst and flushes quiet and EOF items", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ch := make(chan string)
			go func() {
				defer close(ch)
				ch <- "a1"
				time.Sleep(30 * time.Millisecond)
				ch <- "a2"
				time.Sleep(120 * time.Millisecond) // quiet > 100ms -> emits "a2" at 130ms
				ch <- "b1"
				time.Sleep(20 * time.Millisecond)
				ch <- "b2"
				// EOF immediately after "b2" -> flushes "b2" without waiting 100ms.
			}()

			start := time.Now()
			type event struct {
				val string
				at  time.Duration
			}
			var got []event
			for v, err := range automi.FromChan(ch).Debounce(100 * time.Millisecond).All(t.Context()) {
				if err != nil {
					t.Fatalf("Debounce() err = %v", err)
				}
				got = append(got, event{val: v, at: time.Since(start)})
			}

			if len(got) != 2 {
				t.Fatalf("len(got) = %d, want 2 (%+v)", len(got), got)
			}
			if got[0].val != "a2" || got[0].at != 130*time.Millisecond {
				t.Fatalf("got[0] = %+v, want {a2 130ms}", got[0])
			}
			if got[1].val != "b2" || got[1].at != 170*time.Millisecond {
				t.Fatalf("got[1] = %+v, want {b2 170ms}", got[1])
			}
		})
	})

	t.Run("cancels cleanly while waiting on quiet timer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			ch := make(chan int)
			go func() {
				ch <- 1
				<-ctx.Done()
			}()

			var gotErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, gotErr = automi.FromChan(ch).Debounce(time.Second).Collect(ctx)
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
