package automi_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vladimirvivien/automi"
)

func TestStepRetry(t *testing.T) {
	errTransient := errors.New("transient")
	errFatal := errors.New("fatal")

	t.Run("succeeds after transient failures with exponential backoff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var calls int
			step := automi.Do(func(_ context.Context, v int) (int, error) {
				calls++
				if calls < 3 {
					return 0, errTransient
				}
				return v * 10, nil
			}).Retry(3, 50*time.Millisecond, automi.Multiplier(2), automi.MaxDelay(75*time.Millisecond))

			got, err := step(t.Context(), 4)
			if err != nil {
				t.Fatalf("step() err = %v", err)
			}
			if got != 40 || calls != 3 {
				t.Fatalf("got=(%d, calls=%d), want (40, 3)", got, calls)
			}
			// 50ms + min(100ms, 75ms) = 125ms
			if elapsed := time.Since(start); elapsed != 125*time.Millisecond {
				t.Fatalf("elapsed = %v, want 125ms", elapsed)
			}
		})
	})

	t.Run("jitter stays bounded and stops after max attempts", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var calls int
			step := automi.Do(func(_ context.Context, _ int) (int, error) {
				calls++
				return 0, errTransient
			}).Retry(3, 100*time.Millisecond, automi.Jitter(0.25), automi.MaxDelay(120*time.Millisecond))

			_, err := step(t.Context(), 1)
			if !errors.Is(err, errTransient) {
				t.Fatalf("step() err = %v, want errTransient", err)
			}
			if calls != 3 {
				t.Fatalf("calls = %d, want 3", calls)
			}
			// Attempt 1 wait in [75ms, 120ms]; Attempt 2 wait capped at 120ms with jitter in [90ms, 120ms].
			elapsed := time.Since(start)
			if elapsed < 165*time.Millisecond || elapsed > 240*time.Millisecond {
				t.Fatalf("elapsed = %v, outside jitter bounds [165ms, 240ms]", elapsed)
			}
		})
	})

	t.Run("non-retryable errors skip backoff", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			opts []automi.RetryOption
		}{
			{name: "ErrSkip", err: automi.ErrSkip},
			{name: "ErrStop", err: automi.ErrStop},
			{name: "ErrCircuitOpen", err: automi.ErrCircuitOpen},
			{name: "context.Canceled", err: context.Canceled},
			{
				name: "RetryIf false",
				err:  errFatal,
				opts: []automi.RetryOption{automi.RetryIf(func(err error) bool {
					return !errors.Is(err, errFatal)
				})},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var calls int
				step := automi.Do(func(_ context.Context, _ int) (int, error) {
					calls++
					return 0, tc.err
				}).Retry(5, time.Second, tc.opts...)

				_, err := step(t.Context(), 1)
				if !errors.Is(err, tc.err) {
					t.Fatalf("err = %v, want %v", err, tc.err)
				}
				if calls != 1 {
					t.Fatalf("calls = %d, want 1", calls)
				}
			})
		}

		t.Run("expired parent DeadlineExceeded skips retry", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
				defer cancel()

				var calls int
				step := automi.Do(func(ctx context.Context, _ int) (int, error) {
					calls++
					<-ctx.Done()
					return 0, ctx.Err()
				}).Retry(5, time.Second)

				_, err := step(ctx, 1)
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("err = %v, want context.DeadlineExceeded", err)
				}
				if calls != 1 {
					t.Fatalf("calls = %d, want 1", calls)
				}
			})
		})
	})

	t.Run("cancels cleanly during backoff wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			step := automi.Do(func(_ context.Context, _ int) (int, error) {
				return 0, errTransient
			}).Retry(5, time.Second)

			var gotErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, gotErr = step(ctx, 1)
			}()

			synctest.Wait()
			cancel()
			<-done

			if !errors.Is(gotErr, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", gotErr)
			}
		})
	})
}

func TestStepCircuitBreaker(t *testing.T) {
	errDownstream := errors.New("downstream error")

	t.Run("state transitions closed -> open -> halfOpen -> closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var failNext atomic.Bool
			failNext.Store(true)

			step := automi.Do(func(_ context.Context, v int) (int, error) {
				if failNext.Load() {
					return 0, errDownstream
				}
				return v * 2, nil
			}).CircuitBreaker(2, 100*time.Millisecond)

			for range 2 {
				if _, err := step(t.Context(), 1); !errors.Is(err, errDownstream) {
					t.Fatalf("expected errDownstream, got %v", err)
				}
			}

			// Now open: should reject immediately without calling fn.
			if _, err := step(t.Context(), 1); !errors.Is(err, automi.ErrCircuitOpen) {
				t.Fatalf("expected ErrCircuitOpen while open, got %v", err)
			}

			// Advance past resetAfter -> half-open probe fails -> re-opens.
			time.Sleep(100 * time.Millisecond)
			if _, err := step(t.Context(), 1); !errors.Is(err, errDownstream) {
				t.Fatalf("expected probe errDownstream, got %v", err)
			}
			if _, err := step(t.Context(), 1); !errors.Is(err, automi.ErrCircuitOpen) {
				t.Fatalf("expected ErrCircuitOpen after failed probe, got %v", err)
			}

			// Advance past resetAfter -> half-open probe succeeds -> closes.
			failNext.Store(false)
			time.Sleep(100 * time.Millisecond)
			got, err := step(t.Context(), 5)
			if err != nil || got != 10 {
				t.Fatalf("probe = (%d, %v), want (10, nil)", got, err)
			}
			got, err = step(t.Context(), 6)
			if err != nil || got != 12 {
				t.Fatalf("after close = (%d, %v), want (12, nil)", got, err)
			}
		})
	})

	t.Run("half-open allows only one concurrent probe", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			probeEntered := make(chan struct{})
			releaseProbe := make(chan struct{})
			var calls atomic.Int32

			step := automi.Do(func(_ context.Context, v int) (int, error) {
				if calls.Add(1) <= 1 {
					return 0, errDownstream
				}
				close(probeEntered)
				<-releaseProbe
				return v, nil
			}).CircuitBreaker(1, 50*time.Millisecond)

			if _, err := step(t.Context(), 1); !errors.Is(err, errDownstream) {
				t.Fatalf("expected errDownstream, got %v", err)
			}

			time.Sleep(50 * time.Millisecond)

			var probeErr, secondErr error
			var wg sync.WaitGroup
			wg.Go(func() {
				_, probeErr = step(t.Context(), 1)
			})

			<-probeEntered
			_, secondErr = step(t.Context(), 1)
			close(releaseProbe)
			wg.Wait()

			if probeErr != nil {
				t.Fatalf("probeErr = %v, want nil", probeErr)
			}
			if !errors.Is(secondErr, automi.ErrCircuitOpen) {
				t.Fatalf("concurrent call during probe = %v, want ErrCircuitOpen", secondErr)
			}
		})
	})

	t.Run("ErrSkip and context cancellation do not trip breaker", func(t *testing.T) {
		step := automi.Do(func(ctx context.Context, v int) (int, error) {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if v < 0 {
				return 0, automi.ErrSkip
			}
			return v, nil
		}).CircuitBreaker(1, time.Second)

		if _, err := step(t.Context(), -1); !errors.Is(err, automi.ErrSkip) {
			t.Fatalf("err = %v, want ErrSkip", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := step(ctx, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		got, err := step(t.Context(), 7)
		if err != nil || got != 7 {
			t.Fatalf("got=(%d, %v), want (7, nil)", got, err)
		}
	})
}

func TestStepOnError(t *testing.T) {
	errBadInput := errors.New("bad input")
	errHalt := errors.New("halt")

	t.Run("routes typed failures to DLQ and drops items", func(t *testing.T) {
		var dlq []automi.Pair[int, error]
		step := automi.Do(func(_ context.Context, v int) (int, error) {
			if v == 0 {
				return 0, automi.ErrSkip
			}
			if v < 0 {
				return 0, errBadInput
			}
			return v * 2, nil
		}).OnError(func(_ context.Context, item int, err error) error {
			dlq = append(dlq, automi.Pair[int, error]{First: item, Second: err})
			return nil
		})

		got, err := automi.FromSlice([]int{1, 0, -2, 3}).TryMap(step).Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if want := []int{2, 6}; !slices.Equal(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
		if len(dlq) != 1 || dlq[0].First != -2 || !errors.Is(dlq[0].Second, errBadInput) {
			t.Fatalf("dlq = %+v, want [{-2 errBadInput}]", dlq)
		}
	})

	t.Run("halts stream when handler returns non-skip error", func(t *testing.T) {
		step := automi.Do(func(_ context.Context, v int) (int, error) {
			return 0, errBadInput
		}).OnError(func(_ context.Context, _ int, _ error) error {
			return errHalt
		})

		_, err := automi.FromSlice([]int{1, 2}).TryMap(step).Collect(t.Context())
		if !errors.Is(err, errHalt) {
			t.Fatalf("Collect() err = %v, want errHalt", err)
		}
	})
}

func TestStepThen(t *testing.T) {
	t.Run("chains heterogeneous steps across TryMap and ParMap", func(t *testing.T) {
		var attempts atomic.Int32
		parse := automi.Do(func(_ context.Context, raw string) (int, error) {
			if raw == "retry-2" && attempts.Add(1) == 1 {
				return 0, errors.New("transient")
			}
			return strconv.Atoi(strings.TrimPrefix(raw, "retry-"))
		}).Retry(2, 0)

		format := automi.Do(func(_ context.Context, n int) (string, error) {
			if n < 0 {
				return "", errors.New("negative")
			}
			return "v=" + strconv.Itoa(n*10), nil
		}).OnError(func(_ context.Context, _ int, _ error) error {
			return automi.ErrSkip
		})

		pipeline := parse.Then(format)
		in := []string{"1", "retry-2", "-5", "3"}
		want := []string{"v=10", "v=20", "v=30"}

		gotTry, err := automi.FromSlice(in).TryMap(pipeline).Collect(t.Context())
		if err != nil || !slices.Equal(gotTry, want) {
			t.Fatalf("TryMap() = (%v, %v), want (%v, nil)", gotTry, err, want)
		}

		gotSerial, err := automi.FromSlice(in).ParMap(pipeline, automi.Workers(1)).Collect(t.Context())
		if err != nil || !slices.Equal(gotSerial, want) {
			t.Fatalf("ParMap(Workers(1)) = (%v, %v), want (%v, nil)", gotSerial, err, want)
		}

		gotPar, err := automi.FromSlice(in).ParMap(pipeline, automi.Workers(4), automi.Ordered()).Collect(t.Context())
		if err != nil || !slices.Equal(gotPar, want) {
			t.Fatalf("ParMap(Workers(4), Ordered()) = (%v, %v), want (%v, nil)", gotPar, err, want)
		}
	})

	t.Run("short-circuits ErrSkip and error without calling next", func(t *testing.T) {
		errStage1 := errors.New("stage1 fail")
		var nextCalls atomic.Int32

		first := automi.Do(func(_ context.Context, s string) (int, error) {
			switch s {
			case "skip":
				return 0, automi.ErrSkip
			case "boom":
				return 0, errStage1
			default:
				return len(s), nil
			}
		})
		combined := first.Then(func(_ context.Context, n int) (int, error) {
			nextCalls.Add(1)
			return n * 2, nil
		})

		if _, err := combined(t.Context(), "skip"); !errors.Is(err, automi.ErrSkip) {
			t.Fatalf("err = %v, want ErrSkip", err)
		}
		if _, err := combined(t.Context(), "boom"); !errors.Is(err, errStage1) {
			t.Fatalf("err = %v, want errStage1", err)
		}
		got, err := combined(t.Context(), "abcd")
		if err != nil || got != 8 {
			t.Fatalf("got = (%d, %v), want (8, nil)", got, err)
		}
		if nextCalls.Load() != 1 {
			t.Fatalf("nextCalls = %d, want 1", nextCalls.Load())
		}
	})

	t.Run("nil receiver or nil next returns ErrNilFunc", func(t *testing.T) {
		var nilStep automi.Step[int, int]
		s1 := nilStep.Then(func(_ context.Context, v int) (int, error) { return v, nil })
		if _, err := s1(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("nil receiver err = %v, want ErrNilFunc", err)
		}

		s2 := automi.Do(func(_ context.Context, v int) (int, error) { return v, nil }).Then[int](nil)
		if _, err := s2(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("nil next err = %v, want ErrNilFunc", err)
		}
	})

	t.Run("stops before stages when context is canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var stage2Called atomic.Bool

		combined := automi.Do(func(_ context.Context, v int) (int, error) {
			cancel()
			return v + 1, nil
		}).Then(func(_ context.Context, v int) (int, error) {
			stage2Called.Store(true)
			return v * 2, nil
		})

		if _, err := combined(ctx, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if stage2Called.Load() {
			t.Fatal("stage 2 invoked after context cancellation")
		}
	})
}

func TestStepChain(t *testing.T) {
	t.Run("empty chain acts as identity and honors context", func(t *testing.T) {
		id := automi.Chain[int]()
		got, err := id(t.Context(), 42)
		if err != nil || got != 42 {
			t.Fatalf("id() = (%d, %v), want (42, nil)", got, err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := id(ctx, 42); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled err = %v, want context.Canceled", err)
		}
	})

	t.Run("single step executes directly", func(t *testing.T) {
		c := automi.Chain(automi.Do(func(_ context.Context, v int) (int, error) {
			return v * 3, nil
		}))
		got, err := c(t.Context(), 4)
		if err != nil || got != 12 {
			t.Fatalf("got = (%d, %v), want (12, nil)", got, err)
		}
	})

	t.Run("composes steps left-to-right and infers plain functions", func(t *testing.T) {
		addOne := func(_ context.Context, v int) (int, error) { return v + 1, nil }
		mulTwo := automi.Do(func(_ context.Context, v int) (int, error) { return v * 2, nil })
		subThree := func(_ context.Context, v int) (int, error) { return v - 3, nil }

		c := automi.Chain(addOne, mulTwo, subThree)
		got, err := c(t.Context(), 5)
		if err != nil || got != 9 {
			t.Fatalf("got = (%d, %v), want (9, nil)", got, err)
		}

		plainOnly := automi.Chain(addOne, subThree)
		got2, err := plainOnly(t.Context(), 10)
		if err != nil || got2 != 8 {
			t.Fatalf("plainOnly = (%d, %v), want (8, nil)", got2, err)
		}
	})

	t.Run("clones slice against post-construction mutation", func(t *testing.T) {
		steps := []automi.Step[int, int]{
			func(_ context.Context, v int) (int, error) { return v + 1, nil },
			func(_ context.Context, v int) (int, error) { return v * 2, nil },
		}
		c := automi.Chain(steps...)
		steps[0] = func(_ context.Context, _ int) (int, error) { return 999, nil }

		got, err := c(t.Context(), 3)
		if err != nil || got != 8 {
			t.Fatalf("got = (%d, %v), want (8, nil)", got, err)
		}
	})

	t.Run("nil step returns ErrNilFunc", func(t *testing.T) {
		c := automi.Chain(
			func(_ context.Context, v int) (int, error) { return v + 1, nil },
			nil,
		)
		if _, err := c(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("err = %v, want ErrNilFunc", err)
		}
	})

	t.Run("short-circuits on ErrSkip, error, and cancellation", func(t *testing.T) {
		errFail := errors.New("step failed")
		var tailCalls atomic.Int32
		tail := func(_ context.Context, v int) (int, error) {
			tailCalls.Add(1)
			return v + 1, nil
		}

		skipChain := automi.Chain(
			func(_ context.Context, _ int) (int, error) { return 0, automi.ErrSkip },
			tail,
		)
		if _, err := skipChain(t.Context(), 1); !errors.Is(err, automi.ErrSkip) {
			t.Fatalf("err = %v, want ErrSkip", err)
		}

		errChain := automi.Chain(
			func(_ context.Context, _ int) (int, error) { return 0, errFail },
			tail,
		)
		if _, err := errChain(t.Context(), 1); !errors.Is(err, errFail) {
			t.Fatalf("err = %v, want errFail", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancelChain := automi.Chain(
			func(_ context.Context, v int) (int, error) {
				cancel()
				return v, nil
			},
			tail,
		)
		if _, err := cancelChain(ctx, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}

		if tailCalls.Load() != 0 {
			t.Fatalf("tailCalls = %d, want 0", tailCalls.Load())
		}
	})

	t.Run("ErrStop bypasses breaker and OnError and stops stream cleanly", func(t *testing.T) {
		var onErrorCalled atomic.Bool
		step := automi.Do(func(_ context.Context, v int) (int, error) {
			if v == 3 {
				return 0, automi.ErrStop
			}
			return v * 2, nil
		}).
			CircuitBreaker(1, time.Second).
			OnError(func(_ context.Context, _ int, _ error) error {
				onErrorCalled.Store(true)
				return nil
			})

		got, err := automi.FromSlice([]int{1, 2, 3, 4}).TryMap(step).Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{2, 4}) {
			t.Fatalf("Collect() = (%v, %v), want ([2 4], nil)", got, err)
		}
		if onErrorCalled.Load() {
			t.Fatal("OnError should not be called for ErrStop")
		}
		// Breaker stays closed after ErrStop.
		nextVal, nextErr := step(t.Context(), 5)
		if nextErr != nil || nextVal != 10 {
			t.Fatalf("after ErrStop step = (%d, %v), want (10, nil)", nextVal, nextErr)
		}
	})

	t.Run("OnError returning ErrStop ends stream cleanly", func(t *testing.T) {
		step := automi.Do(func(_ context.Context, v int) (int, error) {
			if v == 2 {
				return 0, errors.New("stop trigger")
			}
			return v, nil
		}).OnError(func(_ context.Context, _ int, _ error) error {
			return automi.ErrStop
		})

		got, err := automi.FromSlice([]int{1, 2, 3}).TryMap(step).Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{1}) {
			t.Fatalf("Collect() = (%v, %v), want ([1], nil)", got, err)
		}
	})

	t.Run("executes concurrently via ParMap", func(t *testing.T) {
		c := automi.Chain(
			func(_ context.Context, v int) (int, error) { return v + 1, nil },
			func(_ context.Context, v int) (int, error) { return v * 10, nil },
		)
		in := make([]int, 50)
		want := make([]int, 50)
		for i := range in {
			in[i] = i
			want[i] = (i + 1) * 10
		}
		got, err := automi.FromSlice(in).
			ParMap(c, automi.Workers(4), automi.Ordered()).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("ParMap(Chain) = (%v, %v), want (%v, nil)", got, err, want)
		}
	})
}

func TestStepTimeout(t *testing.T) {
	t.Run("succeeds before timeout and fails on slow attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fast := automi.Do(func(ctx context.Context, v int) (int, error) {
				time.Sleep(10 * time.Millisecond)
				return v * 2, ctx.Err()
			}).Timeout(50 * time.Millisecond)

			got, err := fast(t.Context(), 7)
			if err != nil || got != 14 {
				t.Fatalf("fast = (%d, %v), want (14, nil)", got, err)
			}

			slow := automi.Do(func(ctx context.Context, v int) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			}).Timeout(30 * time.Millisecond)

			_, err = slow(t.Context(), 1)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("slow err = %v, want context.DeadlineExceeded", err)
			}
		})
	})

	t.Run("inner Timeout retries per attempt when parent ctx is active", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			step := automi.Do(func(ctx context.Context, v int) (int, error) {
				attempts++
				if attempts < 3 {
					<-ctx.Done()
					return 0, ctx.Err()
				}
				return v * 10, nil
			}).Timeout(50*time.Millisecond).Retry(3, 10*time.Millisecond)

			got, err := step(t.Context(), 4)
			if err != nil || got != 40 || attempts != 3 {
				t.Fatalf("got=(%d, %v, attempts=%d), want (40, nil, 3)", got, err, attempts)
			}
		})
	})

	t.Run("outer Timeout enforces overall deadline across retries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			step := automi.Do(func(_ context.Context, _ int) (int, error) {
				attempts++
				return 0, errors.New("still failing")
			}).Retry(5, 50*time.Millisecond).Timeout(80 * time.Millisecond)

			_, err := step(t.Context(), 1)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want context.DeadlineExceeded", err)
			}
			// Attempt 1 at t=0, backoff 50ms -> Attempt 2 at t=50ms, second backoff 100ms hits 80ms outer deadline.
			if attempts != 2 {
				t.Fatalf("attempts = %d, want 2", attempts)
			}
		})
	})

	t.Run("per-attempt Timeout counts toward CircuitBreaker while parent cancel does not", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			step := automi.Do(func(ctx context.Context, _ int) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			}).Timeout(25*time.Millisecond).CircuitBreaker(2, time.Second)

			for range 2 {
				if _, err := step(t.Context(), 1); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("err = %v, want context.DeadlineExceeded", err)
				}
			}
			if _, err := step(t.Context(), 1); !errors.Is(err, automi.ErrCircuitOpen) {
				t.Fatalf("after threshold err = %v, want ErrCircuitOpen", err)
			}
		})
	})

	t.Run("non-positive duration is no-op and nil receiver returns ErrNilFunc", func(t *testing.T) {
		base := automi.Do(func(_ context.Context, v int) (int, error) { return v + 1, nil })
		got, err := base.Timeout(0)(t.Context(), 5)
		if err != nil || got != 6 {
			t.Fatalf("Timeout(0) = (%d, %v), want (6, nil)", got, err)
		}

		var nilStep automi.Step[int, int]
		if _, err := nilStep.Timeout(time.Second)(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("nil receiver err = %v, want ErrNilFunc", err)
		}
	})
}

func TestStepRecover(t *testing.T) {
	errFail := errors.New("lookup failed")
	errEscalate := errors.New("escalated")

	t.Run("returns fallback, escalates error, or returns sentinel", func(t *testing.T) {
		step := automi.Do(func(_ context.Context, key string) (string, error) {
			switch key {
			case "ok":
				return "live", nil
			case "skip":
				return "", automi.ErrSkip
			case "stop":
				return "", automi.ErrStop
			default:
				return "", errFail
			}
		}).Recover(func(_ context.Context, key string, _ error) (string, error) {
			switch key {
			case "fallback":
				return "cached", nil
			case "drop":
				return "", automi.ErrSkip
			case "halt":
				return "", automi.ErrStop
			default:
				return "", errEscalate
			}
		})

		got, err := automi.FromSlice([]string{"ok", "skip", "fallback", "drop", "halt", "fail"}).
			TryMap(step).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []string{"live", "cached"}) {
			t.Fatalf("Collect() = (%v, %v), want ([live cached], nil)", got, err)
		}

		if _, err := step(t.Context(), "fail"); !errors.Is(err, errEscalate) {
			t.Fatalf("escalate err = %v, want errEscalate", err)
		}
	})

	t.Run("handles nil handler and nil receiver", func(t *testing.T) {
		step := automi.Do(func(_ context.Context, _ int) (int, error) {
			return 0, errFail
		}).Recover(nil)
		if _, err := step(t.Context(), 1); !errors.Is(err, errFail) {
			t.Fatalf("nil handler err = %v, want errFail", err)
		}

		var nilStep automi.Step[int, int]
		if _, err := nilStep.Recover(func(_ context.Context, _ int, _ error) (int, error) {
			return 1, nil
		})(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("nil receiver err = %v, want ErrNilFunc", err)
		}
	})
}

func TestStepDoErrAndRun(t *testing.T) {
	t.Run("adapts Step with Retry and OnError for Each and ParEach", func(t *testing.T) {
		var attempts atomic.Int32
		var mu sync.Mutex
		var delivered []int
		var skipped []int

		sideEffect := automi.DoErr(func(_ context.Context, v int) error {
			if v == 2 && attempts.Add(1) == 1 {
				return errors.New("transient sink err")
			}
			if v == 3 {
				return errors.New("permanent err")
			}
			mu.Lock()
			delivered = append(delivered, v)
			mu.Unlock()
			return nil
		}).
			Retry(2, 0).
			OnError(func(_ context.Context, v int, _ error) error {
				mu.Lock()
				skipped = append(skipped, v)
				mu.Unlock()
				return automi.ErrSkip
			})

		if err := automi.FromSlice([]int{1, 2, 3, 4}).ParEach(t.Context(), 2, sideEffect.Run); err != nil {
			t.Fatalf("ParEach() err = %v", err)
		}
		slices.Sort(delivered)
		if want := []int{1, 2, 4}; !slices.Equal(delivered, want) {
			t.Fatalf("delivered = %v, want %v", delivered, want)
		}
		if want := []int{3}; !slices.Equal(skipped, want) {
			t.Fatalf("skipped = %v, want %v", skipped, want)
		}

		var eachSeen []int
		eachStep := automi.DoErr(func(_ context.Context, v int) error {
			if v == 2 {
				return automi.ErrStop
			}
			eachSeen = append(eachSeen, v)
			return nil
		})
		if err := automi.FromSlice([]int{1, 2, 3}).Each(t.Context(), eachStep.Run); err != nil {
			t.Fatalf("Each() err = %v", err)
		}
		if !slices.Equal(eachSeen, []int{1}) {
			t.Fatalf("eachSeen = %v, want [1]", eachSeen)
		}
	})

	t.Run("nil fn and nil receiver return ErrNilFunc", func(t *testing.T) {
		if _, err := automi.DoErr[int](nil)(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("DoErr(nil) err = %v, want ErrNilFunc", err)
		}
		var nilStep automi.Step[int, int]
		if err := nilStep.Run(t.Context(), 1); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("nil Run err = %v, want ErrNilFunc", err)
		}
	})
}
