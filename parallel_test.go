package automi_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/vladimirvivien/automi"
)

func TestParMapUnordered(t *testing.T) {
	t.Run("runs concurrently and skips ErrSkip", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var active atomic.Int32
			var maxActive atomic.Int32
			bothEntered := make(chan struct{})

			got, err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParMap(func(ctx context.Context, v int) (int, error) {
					cur := active.Add(1)
					for {
						prev := maxActive.Load()
						if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
							break
						}
					}
					if v <= 2 {
						if cur == 2 {
							close(bothEntered)
						}
						select {
						case <-bothEntered:
						case <-ctx.Done():
							active.Add(-1)
							return 0, ctx.Err()
						}
					}
					active.Add(-1)
					if v == 3 {
						return 0, automi.ErrSkip
					}
					return v * 10, nil
				}, automi.Workers(2)).
				Collect(t.Context())
			if err != nil {
				t.Fatalf("Collect() err = %v", err)
			}
			slices.Sort(got)
			if want := []int{10, 20, 40}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			if maxActive.Load() < 2 {
				t.Fatalf("maxActive = %d, expected >= 2 concurrent workers", maxActive.Load())
			}
		})
	})

	t.Run("recovers worker panic into error without hanging", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParMap(func(_ context.Context, v int) (int, error) {
					if v == 2 {
						panic("kaboom")
					}
					return v, nil
				}, automi.Workers(2)).
				Collect(t.Context())
			if err == nil || !strings.Contains(err.Error(), "kaboom") {
				t.Fatalf("err = %v, want panic message containing kaboom", err)
			}
		})
	})

	t.Run("cancels upstream and workers cleanly on Take", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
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

			got, err := automi.FromChan(in).
				ParMap(func(_ context.Context, v int) (int, error) {
					return v + 1, nil
				}, automi.Workers(3)).
				Take(5).
				Collect(ctx)
			if err != nil {
				t.Fatalf("Collect() err = %v", err)
			}
			if len(got) != 5 {
				t.Fatalf("len(got) = %d, want 5", len(got))
			}
			cancel()
			<-upstreamExited
		})
	})
}

func TestParMapOrdered(t *testing.T) {
	t.Run("preserves exact order when early items block and handles ErrSkip", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseFirst := make(chan struct{})
			laterDone := make(chan struct{})
			var fastCount atomic.Int32

			var got []int
			var collectErr error
			done := make(chan struct{})

			go func() {
				defer close(done)
				got, collectErr = automi.FromSlice([]int{0, 1, 2, 3, 4}).
					ParMap(func(_ context.Context, v int) (int, error) {
						if v == 0 {
							<-releaseFirst
							return 100, nil
						}
						if fastCount.Add(1) == 3 {
							close(laterDone)
						}
						if v == 2 {
							return 0, automi.ErrSkip
						}
						return v * 10, nil
					}, automi.Workers(4), automi.Ordered(), automi.BufferSize(8)).
					Collect(t.Context())
			}()

			<-laterDone
			close(releaseFirst)
			<-done

			if collectErr != nil {
				t.Fatalf("Collect() err = %v", collectErr)
			}
			if want := []int{100, 10, 30, 40}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
		})
	})

	t.Run("bounds in-flight items with BufferSize when head item stalls", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			releaseHead := make(chan struct{})
			var started atomic.Int32

			var got []int
			var collectErr error
			done := make(chan struct{})

			go func() {
				defer close(done)
				got, collectErr = automi.FromSlice([]int{0, 1, 2, 3, 4, 5}).
					ParMap(func(_ context.Context, v int) (int, error) {
						started.Add(1)
						if v == 0 {
							<-releaseHead
						}
						return v, nil
					}, automi.Workers(3), automi.Ordered(), automi.BufferSize(3)).
					Collect(t.Context())
			}()

			synctest.Wait()
			// Only 3 slots available (0 stalled in worker, 1 and 2 buffered in pending); item 3+ must wait.
			if s := started.Load(); s > 3 {
				t.Fatalf("started = %d while head stalled with BufferSize(3), expected <= 3", s)
			}

			close(releaseHead)
			<-done

			if collectErr != nil {
				t.Fatalf("Collect() err = %v", collectErr)
			}
			if want := []int{0, 1, 2, 3, 4, 5}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
		})
	})

	t.Run("upstream error emits after prior ordered items", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errUpstream := errors.New("upstream failed")
			var emitted []int

			src := automi.FromSeq2(func(yield func(int, error) bool) {
				if !yield(1, nil) {
					return
				}
				if !yield(2, nil) {
					return
				}
				yield(0, errUpstream)
			})

			var gotErr error
			for v, err := range src.ParMap(func(_ context.Context, v int) (int, error) {
				return v * 10, nil
			}, automi.Workers(2), automi.Ordered()).All(t.Context()) {
				if err != nil {
					gotErr = err
					break
				}
				emitted = append(emitted, v)
			}

			if !errors.Is(gotErr, errUpstream) {
				t.Fatalf("gotErr = %v, want errUpstream", gotErr)
			}
			if want := []int{10, 20}; !slices.Equal(emitted, want) {
				t.Fatalf("emitted before error = %v, want %v", emitted, want)
			}
		})
	})
}

func TestParMapParentCancellation(t *testing.T) {
	for _, ordered := range []bool{false, true} {
		name := "unordered"
		if ordered {
			name = "ordered"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				in := make(chan int)

				go func() {
					in <- 1
					<-ctx.Done()
				}()

				var opts []automi.ParOption
				opts = append(opts, automi.Workers(2))
				if ordered {
					opts = append(opts, automi.Ordered())
				}

				var gotErr error
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, gotErr = automi.FromChan(in).
						ParMap(func(c context.Context, v int) (int, error) {
							<-c.Done()
							// Even if worker returns ErrSkip on shutdown, parent cancellation must propagate.
							return 0, automi.ErrSkip
						}, opts...).
						Collect(ctx)
				}()

				synctest.Wait()
				cancel()
				<-done

				if !errors.Is(gotErr, context.Canceled) {
					t.Fatalf("Collect() err = %v, want context.Canceled", gotErr)
				}
			})
		})
	}
}
