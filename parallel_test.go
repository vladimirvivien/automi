package automi_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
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

func TestParMapSerialFastPath(t *testing.T) {
	t.Run("preserves order, skips ErrSkip, and works with Ordered", func(t *testing.T) {
		for _, ordered := range []bool{false, true} {
			opts := []automi.ParOption{automi.Workers(1)}
			if ordered {
				opts = append(opts, automi.Ordered())
			}
			var gotOrder []int
			got, err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParMap(func(_ context.Context, v int) (int, error) {
					gotOrder = append(gotOrder, v)
					if v == 2 {
						return 0, automi.ErrSkip
					}
					return v * 10, nil
				}, opts...).
				Collect(t.Context())
			if err != nil {
				t.Fatalf("ordered=%v Collect() err = %v", ordered, err)
			}
			if want := []int{10, 30, 40}; !slices.Equal(got, want) {
				t.Fatalf("ordered=%v got = %v, want %v", ordered, got, want)
			}
			if wantOrder := []int{1, 2, 3, 4}; !slices.Equal(gotOrder, wantOrder) {
				t.Fatalf("ordered=%v order = %v, want %v", ordered, gotOrder, wantOrder)
			}
		}
	})

	t.Run("recovers worker panic into error", func(t *testing.T) {
		_, err := automi.FromSlice([]int{1, 2, 3}).
			ParMap(func(_ context.Context, v int) (int, error) {
				if v == 2 {
					panic("serial kaboom")
				}
				return v, nil
			}, automi.Workers(1)).
			Collect(t.Context())
		if err == nil || !strings.Contains(err.Error(), "serial kaboom") {
			t.Fatalf("err = %v, want panic message containing serial kaboom", err)
		}
	})

	t.Run("stops upstream cleanly on Take", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			upstreamExited := make(chan struct{})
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
				}, automi.Workers(1)).
				Take(3).
				Collect(ctx)
			if err != nil {
				t.Fatalf("Collect() err = %v", err)
			}
			if want := []int{1, 2, 3}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			cancel()
			<-upstreamExited
		})
	})

	t.Run("propagates parent cancellation even when fn returns ErrSkip", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		_, err := automi.FromSlice([]int{1}).
			ParMap(func(_ context.Context, _ int) (int, error) {
				cancel()
				return 0, automi.ErrSkip
			}, automi.Workers(1)).
			Collect(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Collect() err = %v, want context.Canceled", err)
		}
	})

	t.Run("Workers(1) with BufferSize uses async buffered path", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			releaseFirst := make(chan struct{})
			var fed atomic.Int32

			go func() {
				defer close(in)
				for i := range 5 {
					in <- i
					fed.Add(1)
				}
			}()

			var got []int
			var err error
			done := make(chan struct{})
			go func() {
				defer close(done)
				got, err = automi.FromChan(in).
					ParMap(func(_ context.Context, v int) (int, error) {
						if v == 0 {
							<-releaseFirst
						}
						return v, nil
					}, automi.Workers(1), automi.BufferSize(4)).
					Collect(t.Context())
			}()

			synctest.Wait()
			// Worker holds item 0 while jobs buffer holds items 1..4, so all 5 items feed before release.
			if n := fed.Load(); n != 5 {
				t.Fatalf("fed = %d while first item blocked, want 5", n)
			}

			close(releaseFirst)
			<-done
			if err != nil {
				t.Fatalf("Collect() err = %v", err)
			}
			if want := []int{0, 1, 2, 3, 4}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
		})
	})
}

func TestParEach(t *testing.T) {
	t.Run("workers > 1 runs concurrently and ignores ErrSkip", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var active atomic.Int32
			var maxActive atomic.Int32
			bothEntered := make(chan struct{})

			var mu sync.Mutex
			var got []int

			err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParEach(func(ctx context.Context, v int) error {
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
							return ctx.Err()
						}
					}
					active.Add(-1)
					if v == 3 {
						return automi.ErrSkip
					}
					mu.Lock()
					got = append(got, v*10)
					mu.Unlock()
					return nil
				}, automi.Workers(2)).
				Into(t.Context(), automi.Discard[int]())
			if err != nil {
				t.Fatalf("ParEach() err = %v", err)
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

	t.Run("Workers(1) executes serially, forwards items, and recovers panic", func(t *testing.T) {
		var side []int
		got, err := automi.FromSlice([]int{1, 2, 3, 4}).
			ParEach(func(_ context.Context, v int) error {
				if v == 2 {
					return automi.ErrSkip
				}
				side = append(side, v)
				return nil
			}, automi.Workers(1)).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("ParEach(Workers(1)) err = %v", err)
		}
		if want := []int{1, 3, 4}; !slices.Equal(side, want) || !slices.Equal(got, want) {
			t.Fatalf("side=%v got=%v, want %v", side, got, want)
		}

		errPanic := automi.FromSlice([]int{1, 2}).
			ParEach(func(_ context.Context, v int) error {
				if v == 2 {
					panic("each serial panic")
				}
				return nil
			}, automi.Workers(1)).
			Into(t.Context(), automi.Discard[int]())
		if errPanic == nil || !strings.Contains(errPanic.Error(), "each serial panic") {
			t.Fatalf("errPanic = %v, want panic message", errPanic)
		}

		ctx, cancel := context.WithCancel(t.Context())
		errCancel := automi.FromSlice([]int{1}).
			ParEach(func(_ context.Context, _ int) error {
				cancel()
				return automi.ErrSkip
			}, automi.Workers(1)).
			Into(ctx, automi.Discard[int]())
		if !errors.Is(errCancel, context.Canceled) {
			t.Fatalf("errCancel = %v, want context.Canceled", errCancel)
		}
	})

	t.Run("supports Ordered, Policy, ErrorInto, and non-positive Workers", func(t *testing.T) {
		for _, w := range []int{0, -3} {
			var sum atomic.Int32
			got, err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParEach(func(_ context.Context, v int) error {
					sum.Add(int32(v))
					return nil
				}, automi.Workers(w), automi.Ordered()).
				Collect(t.Context())
			if err != nil || sum.Load() != 10 || !slices.Equal(got, []int{1, 2, 3, 4}) {
				t.Fatalf("workers=%d ParEach() = (%v, %v, sum=%d)", w, got, err, sum.Load())
			}
		}

		var tries atomic.Int32
		var routed []error
		pol := automi.NewPolicy().Retry(2, 0)
		got, err := automi.FromSlice([]int{1, 2, 3}).
			ParEach(func(_ context.Context, v int) error {
				if v == 2 && tries.Add(1) == 1 {
					return errors.New("transient")
				}
				if v == 3 {
					return errors.New("routed")
				}
				return nil
			}, automi.Workers(2), automi.Ordered(), pol).
			ErrorInto(automi.ToSlice(&routed)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{1, 2}) || len(routed) != 1 {
			t.Fatalf("ParEach(Policy, ErrorInto) = (%v, %v, routed=%v)", got, err, routed)
		}
	})

	t.Run("nil function returns ErrNilFunc", func(t *testing.T) {
		err := automi.FromSlice([]int{1}).ParEach(nil, automi.Workers(2)).Into(t.Context(), automi.Discard[int]())
		if !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("err = %v, want ErrNilFunc", err)
		}
	})

	t.Run("worker error cancels siblings and awaits teardown", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errWorker := errors.New("worker fail")
			worker1Started := make(chan struct{})
			worker1Exited := make(chan struct{})

			err := automi.FromSlice([]int{1, 2}).
				ParEach(func(ctx context.Context, v int) error {
					if v == 1 {
						close(worker1Started)
						<-ctx.Done()
						close(worker1Exited)
						return ctx.Err()
					}
					<-worker1Started
					return errWorker
				}, automi.Workers(2)).
				Into(t.Context(), automi.Discard[int]())
			if !errors.Is(err, errWorker) {
				t.Fatalf("ParEach() err = %v, want errWorker", err)
			}
			select {
			case <-worker1Exited:
			default:
				t.Fatal("sibling worker had not exited when ParEach returned")
			}
		})
	})

	t.Run("worker panic cancels siblings and returns panic error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			worker1Started := make(chan struct{})
			worker1Exited := make(chan struct{})

			err := automi.FromSlice([]int{1, 2}).
				ParEach(func(ctx context.Context, v int) error {
					if v == 1 {
						close(worker1Started)
						<-ctx.Done()
						close(worker1Exited)
						return ctx.Err()
					}
					<-worker1Started
					panic("each kaboom")
				}, automi.Workers(2)).
				Into(t.Context(), automi.Discard[int]())
			if err == nil || !strings.Contains(err.Error(), "each kaboom") {
				t.Fatalf("ParEach() err = %v, want panic message", err)
			}
			select {
			case <-worker1Exited:
			default:
				t.Fatal("sibling worker had not exited after panic")
			}
		})
	})

	t.Run("upstream error cancels siblings and returns upstream error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errUpstream := errors.New("upstream fail")
			workerStarted := make(chan struct{})
			workerExited := make(chan struct{})

			src := automi.FromSeq2(func(yield func(int, error) bool) {
				if !yield(1, nil) {
					return
				}
				<-workerStarted
				yield(0, errUpstream)
			})

			err := src.ParEach(func(ctx context.Context, _ int) error {
				close(workerStarted)
				<-ctx.Done()
				close(workerExited)
				return automi.ErrSkip
			}, automi.Workers(2)).Into(t.Context(), automi.Discard[int]())
			if !errors.Is(err, errUpstream) {
				t.Fatalf("ParEach() err = %v, want errUpstream", err)
			}
			select {
			case <-workerExited:
			default:
				t.Fatal("worker had not exited when ParEach returned upstream error")
			}
		})
	})

	t.Run("parent cancellation propagates even when workers return ErrSkip", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			in := make(chan int)
			go func() {
				in <- 1
				<-ctx.Done()
			}()

			var gotErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				gotErr = automi.FromChan(in).
					ParEach(func(c context.Context, _ int) error {
						<-c.Done()
						return automi.ErrSkip
					}, automi.Workers(2)).
					Into(ctx, automi.Discard[int]())
			}()

			synctest.Wait()
			cancel()
			<-done

			if !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("ParEach() err = %v, want context.Canceled", gotErr)
			}
		})
	})
}

func TestParallelErrStop(t *testing.T) {
	t.Run("ParMap Workers(1) serial path stops cleanly on ErrStop", func(t *testing.T) {
		var seen []int
		got, err := automi.FromSlice([]int{1, 2, 3, 4}).
			ParMap(func(_ context.Context, v int) (int, error) {
				seen = append(seen, v)
				if v == 3 {
					return 0, automi.ErrStop
				}
				return v * 10, nil
			}, automi.Workers(1)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{10, 20}) {
			t.Fatalf("Collect() = (%v, %v), want ([10 20], nil)", got, err)
		}
		if !slices.Equal(seen, []int{1, 2, 3}) {
			t.Fatalf("seen = %v, want [1 2 3]", seen)
		}
	})

	t.Run("ParMap unordered cancels siblings and returns nil on ErrStop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			worker1Started := make(chan struct{})
			worker1Exited := make(chan struct{})

			got, err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParMap(func(ctx context.Context, v int) (int, error) {
					if v == 1 {
						close(worker1Started)
						<-ctx.Done()
						close(worker1Exited)
						return 0, ctx.Err()
					}
					if v == 2 {
						<-worker1Started
						return 0, automi.ErrStop
					}
					return v, nil
				}, automi.Workers(2)).
				Collect(t.Context())
			if err != nil {
				t.Fatalf("Collect() err = %v, want nil", err)
			}
			_ = got
			select {
			case <-worker1Exited:
			default:
				t.Fatal("sibling worker had not exited when ParMap returned")
			}
		})
	})

	t.Run("ParMap Ordered emits prior items before ErrStop index and cancels siblings", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release1 := make(chan struct{})
			stop2Sent := make(chan struct{})
			worker3Started := make(chan struct{})
			worker3Exited := make(chan struct{})

			var got []int
			var err error
			done := make(chan struct{})
			go func() {
				defer close(done)
				got, err = automi.FromSlice([]int{0, 1, 2, 3}).
					ParMap(func(ctx context.Context, v int) (int, error) {
						switch v {
						case 0:
							return 100, nil
						case 1:
							<-release1
							return 101, nil
						case 2:
							close(stop2Sent)
							return 0, automi.ErrStop
						default:
							close(worker3Started)
							<-ctx.Done()
							close(worker3Exited)
							return 0, ctx.Err()
						}
					}, automi.Workers(4), automi.Ordered()).
					Collect(t.Context())
			}()

			<-stop2Sent
			<-worker3Started
			close(release1)
			<-done

			if err != nil {
				t.Fatalf("Collect() err = %v, want nil", err)
			}
			if want := []int{100, 101}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			select {
			case <-worker3Exited:
			default:
				t.Fatal("sibling worker had not exited when Ordered ParMap returned")
			}
		})
	})

	t.Run("ParEach workers=1 and concurrent stop cleanly on ErrStop", func(t *testing.T) {
		var count int
		err := automi.FromSlice([]int{1, 2, 3}).ParEach(func(_ context.Context, v int) error {
			if v == 2 {
				return automi.ErrStop
			}
			count++
			return nil
		}, automi.Workers(1)).Into(t.Context(), automi.Discard[int]())
		if err != nil || count != 1 {
			t.Fatalf("ParEach(1) = (%d, %v), want (1, nil)", count, err)
		}

		synctest.Test(t, func(t *testing.T) {
			worker1Started := make(chan struct{})
			worker1Exited := make(chan struct{})

			err := automi.FromSlice([]int{1, 2, 3, 4}).
				ParEach(func(ctx context.Context, v int) error {
					if v == 1 {
						close(worker1Started)
						<-ctx.Done()
						close(worker1Exited)
						return ctx.Err()
					}
					if v == 2 {
						<-worker1Started
						return automi.ErrStop
					}
					return nil
				}, automi.Workers(2)).
				Into(t.Context(), automi.Discard[int]())
			if err != nil {
				t.Fatalf("ParEach() err = %v, want nil", err)
			}
			select {
			case <-worker1Exited:
			default:
				t.Fatal("sibling worker had not exited when ParEach returned")
			}
		})
	})
}
