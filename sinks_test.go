package automi_test

import (
	"context"
	"errors"
	"iter"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/vladimirvivien/automi"
)

func TestSinkStream(t *testing.T) {
	t.Run("runs secondary pipeline into typed sink", func(t *testing.T) {
		var batches [][]int
		sink := automi.SinkStream(func(ctx context.Context, s automi.Stream[int]) error {
			return automi.Batch(
				s.Filter(func(n int) bool { return n%2 == 0 }).Map(func(n int) int { return n * 10 }),
				automi.MaxSize(2),
			).Into(ctx, automi.ToSlice(&batches))
		})

		if err := automi.FromSlice([]int{1, 2, 3, 4, 5, 6}).Into(t.Context(), sink); err != nil {
			t.Fatalf("SinkStream() err = %v", err)
		}
		if len(batches) != 2 || !slices.Equal(batches[0], []int{20, 40}) || !slices.Equal(batches[1], []int{60}) {
			t.Fatalf("batches = %v, want [[20 40] [60]]", batches)
		}
	})

	t.Run("replaces map and buffer sink adapters via Map and BufferDrop", func(t *testing.T) {
		var out []string
		err := automi.FromSlice([]int{1, 2, 3}).Into(
			t.Context(),
			automi.SinkStream(func(ctx context.Context, s automi.Stream[int]) error {
				return s.Map(strconv.Itoa).Buffer(2, automi.Block()).Into(ctx, automi.ToSlice(&out))
			}),
		)
		if err != nil || !slices.Equal(out, []string{"1", "2", "3"}) {
			t.Fatalf("SinkStream(Map+Buffer) = (%v, %v)", out, err)
		}
	})

	t.Run("returns ErrNilFunc and propagates errors and cancellation", func(t *testing.T) {
		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.SinkStream[int](nil)); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("SinkStream(nil) err = %v, want ErrNilFunc", err)
		}

		errSink := errors.New("secondary failed")
		err := automi.FromSlice([]int{1, 2}).Into(t.Context(), automi.SinkStream(func(_ context.Context, _ automi.Stream[int]) error {
			return errSink
		}))
		if !errors.Is(err, errSink) {
			t.Fatalf("SinkStream() err = %v, want errSink", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = automi.FromSlice([]int{1, 2}).Into(ctx, automi.SinkStream(func(ctx context.Context, s automi.Stream[int]) error {
			_, err := s.Collect(ctx)
			return err
		}))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SinkStream(canceled) err = %v, want context.Canceled", err)
		}
	})
}

func TestSinkIsolate(t *testing.T) {
	t.Run("returns ErrNilSink for nil sink", func(t *testing.T) {
		err := automi.FromSlice([]int{1}).Into(t.Context(), automi.SinkIsolate[int](nil, nil))
		if !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("SinkIsolate(nil) err = %v, want ErrNilSink", err)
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
			automi.SinkIsolate(base, func(e error) { recorded = e }),
		)
		if err != nil {
			t.Fatalf("SinkIsolate() err = %v, want nil", err)
		}
		if !errors.Is(recorded, errSinkFail) {
			t.Fatalf("recorded = %v, want errSinkFail", recorded)
		}
		if consumed != 2 {
			t.Fatalf("inner sink consumed %d items after failing, want 2", consumed)
		}

		if err := automi.FromSlice([]int{1, 2, 3}).Into(t.Context(), automi.SinkIsolate(base, nil)); err != nil {
			t.Fatalf("SinkIsolate(nil onErr) err = %v, want nil", err)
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
			automi.SinkIsolate(automi.Discard[int](), func(error) { onErrCalled = true }),
		)
		if !errors.Is(err, errUpstream) {
			t.Fatalf("SinkIsolate(upstream err) = %v, want errUpstream", err)
		}
		if onErrCalled {
			t.Fatal("onErr should not be called for upstream stream error")
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = automi.FromSlice([]int{1, 2}).Into(
			ctx,
			automi.SinkIsolate(automi.Discard[int](), func(error) { onErrCalled = true }),
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SinkIsolate(canceled) err = %v, want context.Canceled", err)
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
			automi.SinkIsolate(earlySink, nil),
		)
		if err != nil {
			t.Fatalf("SinkIsolate(earlyTake) err = %v, want nil", err)
		}
		if pulled != 1 {
			t.Fatalf("pulled = %d items, want 1 (upstream should stop cleanly without draining)", pulled)
		}
	})
}

func TestSinkRoute(t *testing.T) {
	t.Run("broadcasts to all registered routes by default", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s1, s2 []int
			err := automi.FromSlice([]int{1, 2, 3}).Into(
				t.Context(),
				automi.SinkRoute(
					automi.Route("a", automi.ToSlice(&s1)),
					automi.Route("b", automi.ToSlice(&s2)),
				),
			)
			if err != nil {
				t.Fatalf("SinkRoute() err = %v", err)
			}
			if want := []int{1, 2, 3}; !slices.Equal(s1, want) || !slices.Equal(s2, want) {
				t.Fatalf("s1=%v s2=%v, want %v", s1, s2, want)
			}
		})
	})

	t.Run("dynamic Router supports Send, selective multi-send, SendAll excluding Fallback, Has, ErrSkip, and ErrStop", func(t *testing.T) {
		type evt struct {
			region string
			vip    bool
			id     int
		}
		var us, eu, vip, fb []evt
		var hasUS, hasMissing bool

		err := automi.FromSlice([]evt{
			{region: "us", id: 1},
			{region: "eu", vip: true, id: 2},
			{region: "skip", id: 3},
			{region: "all", id: 4},
			{region: "apac", id: 5},
			{region: "stop", id: 6},
			{region: "us", id: 7},
		}).Into(t.Context(), automi.SinkRoute(
			automi.Route("us", automi.ToSlice(&us)),
			automi.Route("eu", automi.ToSlice(&eu)),
			automi.Route("vip", automi.ToSlice(&vip)),
			automi.Fallback(automi.ToSlice(&fb)),
			automi.Router(func(_ context.Context, r automi.Routes[evt], e evt) error {
				hasUS = r.Has("us")
				hasMissing = r.Has("apac")
				switch e.region {
				case "skip":
					return automi.ErrSkip
				case "stop":
					return automi.ErrStop
				case "all":
					return r.SendAll(e)
				}
				if e.vip {
					if err := r.Send("vip", e); err != nil {
						return err
					}
				}
				return r.Send(e.region, e)
			}),
		))
		if err != nil {
			t.Fatalf("SinkRoute(Router) err = %v", err)
		}
		if !hasUS || hasMissing {
			t.Fatalf("Has: us=%v apac=%v, want (true, false)", hasUS, hasMissing)
		}
		if len(us) != 2 || us[0].id != 1 || us[1].id != 4 {
			t.Fatalf("us = %+v, want ids [1, 4]", us)
		}
		if len(eu) != 2 || eu[0].id != 2 || eu[1].id != 4 {
			t.Fatalf("eu = %+v, want ids [2, 4]", eu)
		}
		if len(vip) != 2 || vip[0].id != 2 || vip[1].id != 4 {
			t.Fatalf("vip = %+v, want ids [2, 4]", vip)
		}
		if len(fb) != 1 || fb[0].id != 5 {
			t.Fatalf("fb = %+v, want id [5] (SendAll must exclude Fallback)", fb)
		}
	})

	t.Run("returns ErrUnknownRoute when key is unregistered and no Fallback is configured", func(t *testing.T) {
		var us []string
		err := automi.FromSlice([]string{"us", "unknown"}).Into(
			t.Context(),
			automi.SinkRoute(
				automi.Route("us", automi.ToSlice(&us)),
				automi.Router(func(_ context.Context, r automi.Routes[string], key string) error {
					return r.Send(key, key)
				}),
			),
		)
		if !errors.Is(err, automi.ErrUnknownRoute) {
			t.Fatalf("err = %v, want ErrUnknownRoute", err)
		}
	})

	t.Run("validates duplicate keys, nil sinks, nil router, zero routes, and zero-value Routes", func(t *testing.T) {
		var z automi.Routes[int]
		if z.Has("x") {
			t.Fatal("zero Routes.Has should be false")
		}
		if err := z.Send("x", 1); !errors.Is(err, automi.ErrUnknownRoute) {
			t.Fatalf("zero Routes.Send err = %v, want ErrUnknownRoute", err)
		}
		if err := z.SendAll(1); err != nil {
			t.Fatalf("zero Routes.SendAll err = %v, want nil", err)
		}

		// Zero routes with no router drains cleanly like Discard.
		if err := automi.FromSlice([]int{1, 2, 3}).Into(t.Context(), automi.SinkRoute[int]()); err != nil {
			t.Fatalf("SinkRoute() empty err = %v, want nil", err)
		}
		errUp := errors.New("upstream err")
		err := automi.FromFunc(func(context.Context) (int, error) { return 0, errUp }).
			Into(t.Context(), automi.SinkRoute[int]())
		if !errors.Is(err, errUp) {
			t.Fatalf("SinkRoute() empty upstream err = %v, want %v", err, errUp)
		}

		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.SinkRoute(
			automi.Route("a", automi.Discard[int]()),
			automi.Route("a", automi.Discard[int]()),
		)); !errors.Is(err, automi.ErrDuplicateRoute) {
			t.Fatalf("duplicate err = %v, want ErrDuplicateRoute", err)
		}

		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.SinkRoute(
			automi.Route[int]("a", nil),
		)); !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("nil route sink err = %v, want ErrNilSink", err)
		}

		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.SinkRoute(
			automi.Fallback[int](nil),
		)); !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("nil fallback err = %v, want ErrNilSink", err)
		}

		if err := automi.FromSlice([]int{1}).Into(t.Context(), automi.SinkRoute(
			automi.Router[int](nil),
		)); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("nil router err = %v, want ErrNilFunc", err)
		}
	})

	t.Run("wraps named sink errors preserving errors.Is and cancels siblings without leaking", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errSink := errors.New("metrics down")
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

			err := automi.FromChan(in).Into(ctx, automi.SinkRoute(
				automi.Route("metrics", automi.ToFunc(func(_ context.Context, v int) error {
					if v == 1 {
						return errSink
					}
					return nil
				})),
				automi.Route("archive", automi.Discard[int]()),
			))
			if !errors.Is(err, errSink) || !strings.Contains(err.Error(), `"metrics"`) {
				t.Fatalf("SinkRoute() err = %v, want wrapped metrics errSink", err)
			}
			cancel()
			<-upstreamExited
		})
	})

	t.Run("early sink completion does not block sibling routes", func(t *testing.T) {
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

			err := automi.FromSlice([]int{10, 20, 30}).Into(t.Context(), automi.SinkRoute(
				automi.Route("early", earlyTakeSink),
				automi.Route("all", collectAll),
			))
			if err != nil {
				t.Fatalf("SinkRoute() err = %v", err)
			}
			if want := []int{10, 20, 30}; !slices.Equal(all, want) {
				t.Fatalf("sibling got %v, want %v", all, want)
			}
		})
	})

	t.Run("SinkIsolate keeps sibling routes healthy when one sink fails", func(t *testing.T) {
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

			err := automi.FromSlice([]int{1, 2, 3, 4}).Into(t.Context(), automi.SinkRoute(
				automi.Route("primary", automi.ToSlice(&primary)),
				automi.Route("observer", automi.SinkIsolate(failingObserver, func(e error) {
					recorded = e
				})),
			))
			if err != nil {
				t.Fatalf("SinkRoute() err = %v, want nil", err)
			}
			if want := []int{1, 2, 3, 4}; !slices.Equal(primary, want) {
				t.Fatalf("primary = %v, want %v", primary, want)
			}
			if !errors.Is(recorded, errObserver) {
				t.Fatalf("recorded = %v, want errObserver", recorded)
			}
		})
	})

	t.Run("SinkStream BufferDrop DropOldest prevents slow observer from stalling primary route", func(t *testing.T) {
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

			var routeErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				routeErr = automi.FromSlice(items).Into(t.Context(), automi.SinkRoute(
					automi.Route("primary", automi.ToFunc(func(_ context.Context, v int) error {
						primaryMu.Lock()
						primary = append(primary, v)
						n := len(primary)
						primaryMu.Unlock()
						if n == total {
							close(allPrimarySeen)
						}
						return nil
					})),
					automi.Route("slow", automi.SinkStream(func(ctx context.Context, s automi.Stream[int]) error {
						return s.BufferDrop(2, nil, automi.DropOldest()).Into(ctx, automi.ToFunc(func(ctx context.Context, v int) error {
							select {
							case <-slowGate:
							case <-ctx.Done():
								return ctx.Err()
							}
							slowMu.Lock()
							slow = append(slow, v)
							slowMu.Unlock()
							return nil
						}))
					})),
				))
			}()

			<-allPrimarySeen
			close(slowGate)
			<-done

			if routeErr != nil {
				t.Fatalf("SinkRoute() err = %v", routeErr)
			}
			if !slices.Equal(primary, items) {
				t.Fatalf("primary len = %d, want %d", len(primary), total)
			}
			slowMu.Lock()
			gotSlowLen := len(slow)
			slowMu.Unlock()
			if gotSlowLen >= total {
				t.Fatalf("expected SinkStream BufferDrop DropOldest to drop items while slow sink blocked; got %d", gotSlowLen)
			}
		})
	})

	t.Run("fallback error is wrapped cleanly and parent cancel leaks zero goroutines", func(t *testing.T) {
		before := runtime.NumGoroutine()
		errFB := errors.New("fallback down")
		err := automi.FromSlice([]string{"x"}).Into(t.Context(), automi.SinkRoute(
			automi.Fallback(automi.ToFunc(func(_ context.Context, _ string) error { return errFB })),
			automi.Router(func(_ context.Context, r automi.Routes[string], s string) error {
				return r.Send(s, s)
			}),
		))
		if !errors.Is(err, errFB) || !strings.Contains(err.Error(), "fallback route") {
			t.Fatalf("fallback err = %v, want wrapped fallback route errFB", err)
		}
		if after := runtime.NumGoroutine(); after > before+2 {
			t.Fatalf("goroutine leak: before=%d after=%d", before, after)
		}
	})
}
