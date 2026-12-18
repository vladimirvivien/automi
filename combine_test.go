package automi_test

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/vladimirvivien/automi"
)

func TestConcat(t *testing.T) {
	got, err := automi.Concat(
		automi.FromSlice([]int{1, 2}),
		automi.FromSlice([]int{}),
		automi.FromSlice([]int{3, 4}),
	).Collect(t.Context())
	if err != nil {
		t.Fatalf("Concat() err = %v", err)
	}
	if want := []int{1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("got = %v, want %v", got, want)
	}

	empty, err := automi.Concat[int]().Collect(t.Context())
	if err != nil || len(empty) != 0 {
		t.Fatalf("Concat() empty = (%v, %v)", empty, err)
	}

	errBoom := errors.New("boom")
	_, err = automi.Concat(
		automi.FromSlice([]int{1}),
		automi.FromFunc(func(context.Context) (int, error) { return 0, errBoom }),
		automi.FromSlice([]int{2}),
	).Collect(t.Context())
	if !errors.Is(err, errBoom) {
		t.Fatalf("Concat() err = %v, want errBoom", err)
	}
}

func TestMerge(t *testing.T) {
	t.Run("merges all items across concurrent streams", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ch1 := make(chan int)
			ch2 := make(chan int)
			go func() {
				defer close(ch1)
				ch1 <- 1
				ch1 <- 3
			}()
			go func() {
				defer close(ch2)
				ch2 <- 2
				ch2 <- 4
			}()

			got, err := automi.Merge(
				automi.FromChan(ch1),
				automi.FromChan(ch2),
			).Collect(t.Context())
			if err != nil {
				t.Fatalf("Merge() err = %v", err)
			}
			slices.Sort(got)
			if want := []int{1, 2, 3, 4}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
		})
	})

	t.Run("cancels siblings on error and early break", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errFail := errors.New("stream 1 failed")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			infinite := automi.FromFunc(func(c context.Context) (int, error) {
				<-c.Done()
				return 0, c.Err()
			})
			failing := automi.FromFunc(func(context.Context) (int, error) {
				return 0, errFail
			})

			_, err := automi.Merge(infinite, failing).Collect(ctx)
			if !errors.Is(err, errFail) {
				t.Fatalf("Merge() err = %v, want errFail", err)
			}

			got, err := automi.Merge(
				automi.FromSlice([]int{1, 2, 3}),
				automi.FromFunc(func(c context.Context) (int, error) {
					<-c.Done()
					return 0, c.Err()
				}),
			).Take(2).Collect(ctx)
			if err != nil || len(got) != 2 {
				t.Fatalf("Merge().Take(2) = (%v, %v), want 2 items and nil err", got, err)
			}
		})
	})
}

func TestZip(t *testing.T) {
	t.Run("pairs unequal streams and tears down longer producer cleanly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ch := make(chan int)
			producerDone := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			go func() {
				defer close(producerDone)
				for i := 1; ; i++ {
					select {
					case <-ctx.Done():
						return
					case ch <- i:
					}
				}
			}()

			got, err := automi.Zip(
				automi.FromChan(ch),
				automi.FromSlice([]string{"a", "b"}),
			).Map(func(p automi.Pair[int, string]) string {
				return strconv.Itoa(p.First) + ":" + p.Second
			}).Collect(ctx)
			if err != nil {
				t.Fatalf("Zip() err = %v", err)
			}
			if want := []string{"1:a", "2:b"}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			cancel()
			<-producerDone
		})
	})

	t.Run("propagates error from either stream", func(t *testing.T) {
		errRight := errors.New("right boom")
		_, err := automi.Zip(
			automi.FromSlice([]int{1, 2}),
			automi.FromFunc(func(context.Context) (string, error) { return "", errRight }),
		).Collect(t.Context())
		if !errors.Is(err, errRight) {
			t.Fatalf("Zip() err = %v, want errRight", err)
		}
	})
}

func TestFanOut(t *testing.T) {
	t.Run("broadcasts to multiple sinks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s1, s2 []int
			err := automi.FanOut(
				t.Context(),
				automi.FromSlice([]int{1, 2, 3}),
				automi.ToSlice(&s1),
				automi.ToSlice(&s2),
			)
			if err != nil {
				t.Fatalf("FanOut() err = %v", err)
			}
			if want := []int{1, 2, 3}; !slices.Equal(s1, want) || !slices.Equal(s2, want) {
				t.Fatalf("s1=%v s2=%v, want %v", s1, s2, want)
			}
		})
	})

	t.Run("rejects nil sink and handles 0 or 1 sink", func(t *testing.T) {
		if err := automi.FanOut(t.Context(), automi.FromSlice([]int{1, 2})); err != nil {
			t.Fatalf("FanOut(0 sinks) err = %v", err)
		}
		var one []int
		if err := automi.FanOut(t.Context(), automi.FromSlice([]int{1, 2}), automi.ToSlice(&one)); err != nil {
			t.Fatalf("FanOut(1 sink) err = %v", err)
		}
		if !slices.Equal(one, []int{1, 2}) {
			t.Fatalf("one = %v", one)
		}
		err := automi.FanOut(t.Context(), automi.FromSlice([]int{1}), automi.Discard[int](), nil)
		if !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("FanOut(nil sink) err = %v, want ErrNilSink", err)
		}
	})

	t.Run("sink error cancels siblings and upstream without leaking", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errSink := errors.New("sink failed")
			in := make(chan int)
			upstreamExited := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			go func() {
				defer close(upstreamExited)
				for i := 0; ; i++ {
					select {
					case <-ctx.Done():
						return
					case in <- i:
					}
				}
			}()

			err := automi.FanOut(
				ctx,
				automi.FromChan(in),
				automi.ToFunc(func(_ context.Context, v int) error {
					if v == 1 {
						return errSink
					}
					return nil
				}),
				automi.Discard[int](),
			)
			if !errors.Is(err, errSink) {
				t.Fatalf("FanOut() err = %v, want errSink", err)
			}
			cancel()
			<-upstreamExited
		})
	})

	t.Run("early sink completion does not block sibling sinks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var all []int
			earlyTakeSink := automi.SinkFunc[int](func(_ context.Context, seq iter.Seq2[int, error]) error {
				for _, err := range seq {
					if err != nil {
						return err
					}
					break
				}
				return nil
			})
			collectAll := automi.ToFunc(func(_ context.Context, v int) error {
				mu.Lock()
				all = append(all, v)
				mu.Unlock()
				return nil
			})

			err := automi.FanOut(t.Context(), automi.FromSlice([]int{10, 20, 30}), earlyTakeSink, collectAll)
			if err != nil {
				t.Fatalf("FanOut() err = %v", err)
			}
			if want := []int{10, 20, 30}; !slices.Equal(all, want) {
				t.Fatalf("sibling got %v, want %v", all, want)
			}
		})
	})

	t.Run("IsolateErrors keeps sibling sinks healthy when one sink fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errObserver := errors.New("observer failed")
			var (
				primary  []int
				recorded error
			)
			failingObserver := automi.ToFunc(func(_ context.Context, v int) error {
				if v == 2 {
					return errObserver
				}
				return nil
			})

			err := automi.FanOut(
				t.Context(),
				automi.FromSlice([]int{1, 2, 3, 4}),
				automi.ToSlice(&primary),
				automi.IsolateErrors(failingObserver, func(e error) {
					recorded = e
				}),
			)
			if err != nil {
				t.Fatalf("FanOut() err = %v, want nil", err)
			}
			if want := []int{1, 2, 3, 4}; !slices.Equal(primary, want) {
				t.Fatalf("primary = %v, want %v", primary, want)
			}
			if !errors.Is(recorded, errObserver) {
				t.Fatalf("recorded = %v, want errObserver", recorded)
			}
		})
	})

	t.Run("BufferSink DropOldest prevents slow observer from stalling primary sink", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var (
				primaryMu sync.Mutex
				primary   []int
				slowMu    sync.Mutex
				slow      []int
			)
			allPrimarySeen := make(chan struct{})
			slowGate := make(chan struct{})

			const total = 40
			items := make([]int, total)
			for i := range items {
				items[i] = i + 1
			}

			var fanErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				fanErr = automi.FanOut(
					t.Context(),
					automi.FromSlice(items),
					automi.ToFunc(func(_ context.Context, v int) error {
						primaryMu.Lock()
						primary = append(primary, v)
						n := len(primary)
						primaryMu.Unlock()
						if n == total {
							close(allPrimarySeen)
						}
						return nil
					}),
					automi.BufferSink(
						automi.ToFunc(func(ctx context.Context, v int) error {
							select {
							case <-slowGate:
							case <-ctx.Done():
								return ctx.Err()
							}
							slowMu.Lock()
							slow = append(slow, v)
							slowMu.Unlock()
							return nil
						}),
						2,
						automi.DropOldest(),
					),
				)
			}()

			<-allPrimarySeen
			close(slowGate)
			<-done

			if fanErr != nil {
				t.Fatalf("FanOut() err = %v", fanErr)
			}
			if !slices.Equal(primary, items) {
				t.Fatalf("primary len = %d, want %d", len(primary), total)
			}
			slowMu.Lock()
			gotSlowLen := len(slow)
			slowMu.Unlock()
			if gotSlowLen >= total {
				t.Fatalf("expected BufferSink DropOldest to drop items while slow sink blocked; got %d", gotSlowLen)
			}
		})
	})
}
