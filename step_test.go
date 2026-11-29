package automi_test

import (
	"context"
	"errors"
	"slices"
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
			{name: "ErrCircuitOpen", err: automi.ErrCircuitOpen},
			{name: "context.Canceled", err: context.Canceled},
			{name: "context.DeadlineExceeded", err: context.DeadlineExceeded},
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
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, probeErr = step(t.Context(), 1)
			}()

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
