package automi_test

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/vladimirvivien/automi"
)

func TestMapSink(t *testing.T) {
	t.Run("transforms items into ToCSV, ToWriter, and ToSlice", func(t *testing.T) {
		var csvBuf bytes.Buffer
		err := automi.FromSlice([]int{1, 2, 3}).Into(
			t.Context(),
			automi.MapSink(func(n int) []string {
				return []string{strconv.Itoa(n), strconv.Itoa(n * 10)}
			}, automi.ToCSV(&csvBuf)),
		)
		if err != nil {
			t.Fatalf("MapSink(ToCSV) err = %v", err)
		}
		if want := "1,10\n2,20\n3,30\n"; csvBuf.String() != want {
			t.Fatalf("csv = %q, want %q", csvBuf.String(), want)
		}

		var textBuf strings.Builder
		err = automi.FromSlice([]int{7, 8}).Into(
			t.Context(),
			automi.MapSink(func(n int) string {
				return strconv.Itoa(n) + ";"
			}, automi.ToWriter[string](&textBuf)),
		)
		if err != nil {
			t.Fatalf("MapSink(ToWriter) err = %v", err)
		}
		if want := "7;8;"; textBuf.String() != want {
			t.Fatalf("text = %q, want %q", textBuf.String(), want)
		}

		var out []string
		err = automi.FromSlice([]int{4, 5}).Into(
			t.Context(),
			automi.MapSink(strconv.Itoa, automi.ToSlice(&out)),
		)
		if err != nil {
			t.Fatalf("MapSink(ToSlice) err = %v", err)
		}
		if want := []string{"4", "5"}; !slices.Equal(out, want) {
			t.Fatalf("out = %v, want %v", out, want)
		}
	})

	t.Run("returns ErrNilFunc and ErrNilSink", func(t *testing.T) {
		var out []string
		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.MapSink[int, string](nil, automi.ToSlice(&out))); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("MapSink(nil fn) err = %v, want ErrNilFunc", err)
		}
		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.MapSink(strconv.Itoa, nil)); !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("MapSink(nil sink) err = %v, want ErrNilSink", err)
		}
	})

	t.Run("propagates upstream error", func(t *testing.T) {
		errBoom := errors.New("upstream boom")
		var out []string
		err := automi.FromFunc(func(context.Context) (int, error) { return 0, errBoom }).Into(
			t.Context(),
			automi.MapSink(strconv.Itoa, automi.ToSlice(&out)),
		)
		if !errors.Is(err, errBoom) {
			t.Fatalf("MapSink() err = %v, want errBoom", err)
		}
	})
}

func TestStreamSink(t *testing.T) {
	t.Run("runs secondary pipeline into typed sink", func(t *testing.T) {
		var batches [][]int
		sink := automi.StreamSink(func(ctx context.Context, s automi.Stream[int]) error {
			return automi.Batch(
				s.Filter(func(n int) bool { return n%2 == 0 }).Map(func(n int) int { return n * 10 }),
				automi.MaxSize(2),
			).Into(ctx, automi.ToSlice(&batches))
		})

		if err := automi.FromSlice([]int{1, 2, 3, 4, 5, 6}).Into(t.Context(), sink); err != nil {
			t.Fatalf("StreamSink() err = %v", err)
		}
		if len(batches) != 2 || !slices.Equal(batches[0], []int{20, 40}) || !slices.Equal(batches[1], []int{60}) {
			t.Fatalf("batches = %v, want [[20 40] [60]]", batches)
		}
	})

	t.Run("returns ErrNilFunc and propagates errors and cancellation", func(t *testing.T) {
		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.StreamSink[int](nil)); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("StreamSink(nil) err = %v, want ErrNilFunc", err)
		}

		errSink := errors.New("secondary failed")
		err := automi.FromSlice([]int{1, 2}).Into(t.Context(), automi.StreamSink(func(_ context.Context, _ automi.Stream[int]) error {
			return errSink
		}))
		if !errors.Is(err, errSink) {
			t.Fatalf("StreamSink() err = %v, want errSink", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = automi.FromSlice([]int{1, 2}).Into(ctx, automi.StreamSink(func(ctx context.Context, s automi.Stream[int]) error {
			_, err := s.Collect(ctx)
			return err
		}))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("StreamSink(canceled) err = %v, want context.Canceled", err)
		}
	})
}

func TestBufferSink(t *testing.T) {
	t.Run("returns ErrNilSink when inner sink is nil", func(t *testing.T) {
		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.BufferSink[int](nil, 4)); !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("BufferSink(nil) err = %v, want ErrNilSink", err)
		}
	})

	t.Run("Block mode delivers all items", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var got []int
			err := automi.FromSlice([]int{1, 2, 3, 4}).Into(
				t.Context(),
				automi.BufferSink(automi.ToSlice(&got), 2, automi.Block()),
			)
			if err != nil {
				t.Fatalf("BufferSink(Block) err = %v", err)
			}
			if want := []int{1, 2, 3, 4}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
		})
	})

	t.Run("DropOldest drops queued items for slow sink", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			producerDone := make(chan struct{})
			go func() {
				defer close(producerDone)
				defer close(in)
				for i := 1; i <= 6; i++ {
					in <- i
				}
			}()

			gate := make(chan struct{})
			firstItemStarted := make(chan struct{})
			var mu sync.Mutex
			var got []int

			var sinkErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				sinkErr = automi.FromChan(in).Into(
					t.Context(),
					automi.BufferSink(automi.ToFunc(func(_ context.Context, v int) error {
						mu.Lock()
						first := len(got) == 0
						mu.Unlock()
						if first {
							close(firstItemStarted)
							<-gate
						}
						mu.Lock()
						got = append(got, v)
						mu.Unlock()
						return nil
					}), 2, automi.DropOldest()),
				)
			}()

			<-firstItemStarted
			<-producerDone
			close(gate)
			<-done

			if sinkErr != nil {
				t.Fatalf("BufferSink(DropOldest) err = %v", sinkErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(got) >= 6 || !slices.Contains(got, 6) {
				t.Fatalf("got = %v, want fewer than 6 items ending with newest (6)", got)
			}
		})
	})

	t.Run("DropNewest keeps oldest items for slow sink", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			producerDone := make(chan struct{})
			go func() {
				defer close(producerDone)
				defer close(in)
				for i := 1; i <= 6; i++ {
					in <- i
				}
			}()

			gate := make(chan struct{})
			firstItemStarted := make(chan struct{})
			var mu sync.Mutex
			var got []int

			var sinkErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				sinkErr = automi.FromChan(in).Into(
					t.Context(),
					automi.BufferSink(automi.ToFunc(func(_ context.Context, v int) error {
						mu.Lock()
						first := len(got) == 0
						mu.Unlock()
						if first {
							close(firstItemStarted)
							<-gate
						}
						mu.Lock()
						got = append(got, v)
						mu.Unlock()
						return nil
					}), 2, automi.DropNewest()),
				)
			}()

			<-firstItemStarted
			<-producerDone
			close(gate)
			<-done

			if sinkErr != nil {
				t.Fatalf("BufferSink(DropNewest) err = %v", sinkErr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(got) >= 6 || got[0] != 1 {
				t.Fatalf("got = %v, want fewer than 6 items starting with oldest (1)", got)
			}
		})
	})
}

func TestIsolateErrors(t *testing.T) {
	t.Run("returns ErrNilSink for nil sink", func(t *testing.T) {
		err := automi.FromSlice([]int{1}).Into(t.Context(), automi.IsolateErrors[int](nil, nil))
		if !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("IsolateErrors(nil) err = %v, want ErrNilSink", err)
		}
	})

	t.Run("captures sink error via onErr and drains sequence", func(t *testing.T) {
		errSinkFail := errors.New("sink failed on item 2")
		var recorded error
		consumed := 0
		base := automi.ToFunc(func(_ context.Context, v int) error {
			consumed++
			if v == 2 {
				return errSinkFail
			}
			return nil
		})

		err := automi.FromSlice([]int{1, 2, 3, 4}).Into(
			t.Context(),
			automi.IsolateErrors(base, func(e error) { recorded = e }),
		)
		if err != nil {
			t.Fatalf("IsolateErrors() err = %v, want nil", err)
		}
		if !errors.Is(recorded, errSinkFail) {
			t.Fatalf("recorded = %v, want errSinkFail", recorded)
		}
		if consumed != 2 {
			t.Fatalf("inner sink consumed %d items after failing, want 2", consumed)
		}

		// Also verify nil onErr callback suppresses cleanly without panicking.
		if err := automi.FromSlice([]int{1, 2, 3}).Into(t.Context(), automi.IsolateErrors(base, nil)); err != nil {
			t.Fatalf("IsolateErrors(nil onErr) err = %v, want nil", err)
		}
	})

	t.Run("propagates upstream stream errors and parent context cancellation", func(t *testing.T) {
		errUpstream := errors.New("upstream boom")
		var onErrCalled bool
		seq := func(yield func(int, error) bool) {
			if !yield(1, nil) {
				return
			}
			yield(0, errUpstream)
		}
		err := automi.FromSeq2(seq).Into(
			t.Context(),
			automi.IsolateErrors(automi.Discard[int](), func(error) { onErrCalled = true }),
		)
		if !errors.Is(err, errUpstream) {
			t.Fatalf("IsolateErrors(upstream err) = %v, want errUpstream", err)
		}
		if onErrCalled {
			t.Fatal("onErr should not be called for upstream stream error")
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = automi.FromSlice([]int{1, 2}).Into(
			ctx,
			automi.IsolateErrors(automi.Discard[int](), func(error) { onErrCalled = true }),
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("IsolateErrors(canceled) err = %v, want context.Canceled", err)
		}
		if onErrCalled {
			t.Fatal("onErr should not be called for parent context cancellation")
		}
	})

	t.Run("clean early exit from inner sink stops upstream immediately without draining", func(t *testing.T) {
		pulled := 0
		earlySink := automi.SinkFunc[int](func(ctx context.Context, seq iter.Seq2[int, error]) error {
			return automi.FromSeq2(seq).Take(1).Into(ctx, automi.Discard[int]())
		})
		seq := func(yield func(int, error) bool) {
			for i := 1; i <= 5; i++ {
				pulled++
				if !yield(i, nil) {
					return
				}
			}
		}
		err := automi.FromSeq2(seq).Into(
			t.Context(),
			automi.IsolateErrors(earlySink, nil),
		)
		if err != nil {
			t.Fatalf("IsolateErrors(earlyTake) err = %v, want nil", err)
		}
		if pulled != 1 {
			t.Fatalf("pulled = %d items, want 1 (upstream should stop cleanly without draining)", pulled)
		}
	})
}
