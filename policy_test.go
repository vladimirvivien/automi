package automi_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vladimirvivien/automi"
)

func TestPolicyZeroAndNilFunc(t *testing.T) {
	var zero automi.Policy
	called := false
	if err := zero.Do(t.Context(), func(_ context.Context) error {
		called = true
		return nil
	}); err != nil || !called {
		t.Fatalf("zero.Do = (%v, called=%v), want (nil, true)", err, called)
	}

	if err := automi.NewPolicy().Do(t.Context(), nil); !errors.Is(err, automi.ErrNilFunc) {
		t.Fatalf("NewPolicy().Do(nil) err = %v, want ErrNilFunc", err)
	}

	sentinel := errors.New("boom")
	if err := zero.Do(t.Context(), func(_ context.Context) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("zero.Do err = %v, want %v", err, sentinel)
	}
}

func TestPolicyRetry(t *testing.T) {
	t.Run("retries transient failure with exponential backoff and MaxDelay", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			var timestamps []time.Time
			pol := automi.NewPolicy().Retry(4, 10*time.Millisecond,
				automi.Multiplier(3),
				automi.MaxDelay(25*time.Millisecond),
			)

			err := pol.Do(t.Context(), func(_ context.Context) error {
				timestamps = append(timestamps, time.Now())
				attempts++
				if attempts < 4 {
					return errors.New("transient")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Do err = %v", err)
			}
			if attempts != 4 {
				t.Fatalf("attempts = %d, want 4", attempts)
			}
			if d1 := timestamps[1].Sub(timestamps[0]); d1 != 10*time.Millisecond {
				t.Fatalf("first backoff = %v, want 10ms", d1)
			}
			if d2 := timestamps[2].Sub(timestamps[1]); d2 != 25*time.Millisecond {
				t.Fatalf("second backoff = %v, want 25ms (capped)", d2)
			}
			if d3 := timestamps[3].Sub(timestamps[2]); d3 != 25*time.Millisecond {
				t.Fatalf("third backoff = %v, want 25ms (capped)", d3)
			}
		})
	})

	t.Run("jitter stays bounded within fraction and MaxDelay", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			start := time.Now()
			pol := automi.NewPolicy().Retry(2, 100*time.Millisecond,
				automi.Jitter(0.5),
				automi.MaxDelay(120*time.Millisecond),
			)

			err := pol.Do(t.Context(), func(_ context.Context) error {
				attempts++
				return errors.New("fail")
			})
			if err == nil || attempts != 2 {
				t.Fatalf("Do = (%v, attempts=%d), want (err, 2)", err, attempts)
			}
			elapsed := time.Since(start)
			if elapsed < 50*time.Millisecond || elapsed > 120*time.Millisecond {
				t.Fatalf("jittered delay = %v, want in [50ms, 120ms]", elapsed)
			}
		})
	})

	t.Run("RetryIf and non-retryable sentinels stop immediately", func(t *testing.T) {
		retryableErr := errors.New("retryable")
		fatalErr := errors.New("fatal")

		pol := automi.NewPolicy().Retry(5, 0, automi.RetryIf(func(err error) bool {
			return errors.Is(err, retryableErr)
		}))

		var fatalCalls int
		err := pol.Do(t.Context(), func(_ context.Context) error {
			fatalCalls++
			return fatalErr
		})
		if !errors.Is(err, fatalErr) || fatalCalls != 1 {
			t.Fatalf("fatal = (%v, calls=%d), want (fatalErr, 1)", err, fatalCalls)
		}

		for _, tc := range []struct {
			name string
			err  error
		}{
			{"ErrSkip", automi.ErrSkip},
			{"ErrStop", automi.ErrStop},
			{"ErrCircuitOpen", automi.ErrCircuitOpen},
			{"context.Canceled", context.Canceled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls int
				got := automi.NewPolicy().Retry(4, 0).Do(t.Context(), func(_ context.Context) error {
					calls++
					return tc.err
				})
				if !errors.Is(got, tc.err) || calls != 1 {
					t.Fatalf("got (%v, calls=%d), want (%v, 1)", got, calls, tc.err)
				}
			})
		}
	})

	t.Run("stops retrying when parent context cancels during backoff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			var calls int
			pol := automi.NewPolicy().Retry(5, 50*time.Millisecond)

			done := make(chan error, 1)
			go func() {
				done <- pol.Do(ctx, func(_ context.Context) error {
					calls++
					return errors.New("transient")
				})
			}()

			time.Sleep(10 * time.Millisecond)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			if calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
		})
	})

	t.Run("clamps attempts < 1 to 1 and negative backoff to 0", func(t *testing.T) {
		var calls int
		err := automi.NewPolicy().Retry(0, -time.Second).Do(t.Context(), func(_ context.Context) error {
			calls++
			return errors.New("fail")
		})
		if err == nil || calls != 1 {
			t.Fatalf("got (%v, calls=%d), want (err, 1)", err, calls)
		}
	})
}

func TestPolicyTimeoutOrdering(t *testing.T) {
	t.Run("inner Timeout applies per attempt and stays retryable", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			pol := automi.NewPolicy().
				Timeout(20*time.Millisecond).
				Retry(3, 5*time.Millisecond)

			err := pol.Do(t.Context(), func(ctx context.Context) error {
				attempts++
				if attempts < 3 {
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Do err = %v", err)
			}
			if attempts != 3 {
				t.Fatalf("attempts = %d, want 3", attempts)
			}
		})
	})

	t.Run("outer Timeout bounds overall retry sequence", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			pol := automi.NewPolicy().
				Retry(5, 30*time.Millisecond).
				Timeout(50 * time.Millisecond)

			err := pol.Do(t.Context(), func(_ context.Context) error {
				attempts++
				return errors.New("still failing")
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Do err = %v, want context.DeadlineExceeded", err)
			}
			if attempts != 2 {
				t.Fatalf("attempts = %d, want 2", attempts)
			}
		})
	})

	t.Run("non-positive timeout is a no-op", func(t *testing.T) {
		pol := automi.NewPolicy().Timeout(0).Timeout(-time.Second)
		if err := pol.Do(t.Context(), func(ctx context.Context) error {
			if _, ok := ctx.Deadline(); ok {
				return errors.New("unexpected deadline")
			}
			return nil
		}); err != nil {
			t.Fatalf("Do err = %v", err)
		}
	})
}

func TestPolicyCircuitBreaker(t *testing.T) {
	t.Run("closed to open to half-open to closed transitions", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			boom := errors.New("down")
			fail := true
			pol := automi.NewPolicy().CircuitBreaker(2, 100*time.Millisecond)

			// Two failures trip the breaker.
			for range 2 {
				if err := pol.Do(t.Context(), func(_ context.Context) error {
					if fail {
						return boom
					}
					return nil
				}); !errors.Is(err, boom) {
					t.Fatalf("err = %v, want %v", err, boom)
				}
			}

			// Fast-fail while open.
			invoked := false
			err := pol.Do(t.Context(), func(_ context.Context) error {
				invoked = true
				return nil
			})
			if !errors.Is(err, automi.ErrCircuitOpen) || invoked {
				t.Fatalf("open call = (%v, invoked=%v), want (ErrCircuitOpen, false)", err, invoked)
			}

			// Wait for resetAfter; failing probe re-opens breaker.
			time.Sleep(100 * time.Millisecond)
			if err := pol.Do(t.Context(), func(_ context.Context) error { return boom }); !errors.Is(err, boom) {
				t.Fatalf("failing probe err = %v, want %v", err, boom)
			}
			if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); !errors.Is(err, automi.ErrCircuitOpen) {
				t.Fatalf("post-probe open err = %v, want ErrCircuitOpen", err)
			}

			// Wait again; succeeding probe closes breaker.
			time.Sleep(100 * time.Millisecond)
			fail = false
			if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); err != nil {
				t.Fatalf("succeeding probe err = %v", err)
			}
			if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); err != nil {
				t.Fatalf("closed call err = %v", err)
			}
		})
	})

	t.Run("ignores ErrSkip, ErrStop, and canceled parent ctx", func(t *testing.T) {
		pol := automi.NewPolicy().CircuitBreaker(1, time.Hour)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_ = pol.Do(t.Context(), func(_ context.Context) error { return automi.ErrSkip })
		_ = pol.Do(t.Context(), func(_ context.Context) error { return automi.ErrStop })
		_ = pol.Do(ctx, func(_ context.Context) error { return errors.New("canceled") })

		if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); err != nil {
			t.Fatalf("breaker tripped unexpectedly: %v", err)
		}
	})

	t.Run("allows only one concurrent half-open probe and recovers from probe panic", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pol := automi.NewPolicy().CircuitBreaker(1, 50*time.Millisecond)
			_ = pol.Do(t.Context(), func(_ context.Context) error { return errors.New("trip") })
			time.Sleep(50 * time.Millisecond)

			entered := make(chan struct{})
			release := make(chan struct{})
			probeDone := make(chan any, 1)

			go func() {
				defer func() { probeDone <- recover() }()
				_ = pol.Do(t.Context(), func(_ context.Context) error {
					close(entered)
					<-release
					panic("probe panic")
				})
			}()

			<-entered
			if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); !errors.Is(err, automi.ErrCircuitOpen) {
				t.Fatalf("concurrent half-open call err = %v, want ErrCircuitOpen", err)
			}

			close(release)
			if r := <-probeDone; r != "probe panic" {
				t.Fatalf("recovered = %v, want probe panic", r)
			}

			// Breaker should have re-opened after probe panic.
			if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); !errors.Is(err, automi.ErrCircuitOpen) {
				t.Fatalf("post-panic call err = %v, want ErrCircuitOpen", err)
			}
		})
	})

	t.Run("copies share breaker while branches from base policy stay independent", func(t *testing.T) {
		base := automi.NewPolicy().Retry(1, 0)
		branchA := base.CircuitBreaker(1, time.Hour)
		branchACopy := branchA
		branchB := base.CircuitBreaker(1, time.Hour)

		_ = branchA.Do(t.Context(), func(_ context.Context) error { return errors.New("trip A") })

		if err := branchACopy.Do(t.Context(), func(_ context.Context) error { return nil }); !errors.Is(err, automi.ErrCircuitOpen) {
			t.Fatalf("branchACopy err = %v, want shared ErrCircuitOpen", err)
		}
		if err := branchB.Do(t.Context(), func(_ context.Context) error { return nil }); err != nil {
			t.Fatalf("branchB err = %v, want independent nil", err)
		}
	})
}

func TestPolicyNodeIntegration(t *testing.T) {
	t.Run("FromFunc maps io.EOF to ErrStop so policy never retries or trips breaker", func(t *testing.T) {
		var calls int
		pol := automi.NewPolicy().Retry(4, 0).CircuitBreaker(1, time.Hour)
		items := []int{1, 2}

		got, err := automi.FromFunc(func(_ context.Context) (int, error) {
			calls++
			if len(items) == 0 {
				return 0, io.EOF
			}
			v := items[0]
			items = items[1:]
			return v, nil
		}, pol).Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect err = %v", err)
		}
		if !slices.Equal(got, []int{1, 2}) || calls != 3 {
			t.Fatalf("got (%v, calls=%d), want ([1 2], 3)", got, calls)
		}
		// Breaker must remain closed after clean EOF.
		if err := pol.Do(t.Context(), func(_ context.Context) error { return nil }); err != nil {
			t.Fatalf("breaker tripped on io.EOF: %v", err)
		}
	})

	t.Run("FromFunc retries transient errors under Policy", func(t *testing.T) {
		var attempts int
		pol := automi.NewPolicy().Retry(3, 0)
		got, err := automi.FromFunc(func(_ context.Context) (int, error) {
			attempts++
			if attempts == 1 {
				return 0, errors.New("transient poll error")
			}
			if attempts == 2 {
				return 42, nil
			}
			return 0, io.EOF
		}, pol).Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{42}) || attempts != 3 {
			t.Fatalf("got (%v, %v, attempts=%d), want ([42], nil, 3)", got, err, attempts)
		}
	})

	t.Run("multiple Policy options compose in order on TryMap", func(t *testing.T) {
		var attempts atomic.Int32
		retryPol := automi.NewPolicy().Retry(2, 0)
		cbPol := automi.NewPolicy().CircuitBreaker(1, time.Hour)

		got, err := automi.FromSlice([]int{1, 2}).
			TryMap(func(_ context.Context, n int) (int, error) {
				if n == 1 && attempts.Add(1) == 1 {
					return 0, errors.New("recoverable")
				}
				return n * 10, nil
			}, retryPol, cbPol).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{10, 20}) {
			t.Fatalf("got (%v, %v), want ([10 20], nil)", got, err)
		}
	})

	t.Run("ParMap and ToFunc execute under Policy", func(t *testing.T) {
		var (
			mu       sync.Mutex
			mapTries = make(map[int]int)
			sinkTry  int
			out      []int
		)
		pol := automi.NewPolicy().Retry(2, 0)

		err := automi.FromSlice([]int{1, 2, 3}).
			ParMap(func(_ context.Context, n int) (int, error) {
				mu.Lock()
				mapTries[n]++
				try := mapTries[n]
				mu.Unlock()
				if n == 2 && try == 1 {
					return 0, errors.New("transient map error")
				}
				return n * 2, nil
			}, automi.Workers(2), automi.Ordered(), pol).
			Into(t.Context(), automi.ToFunc(func(_ context.Context, v int) error {
				if v == 4 {
					sinkTry++
					if sinkTry == 1 {
						return errors.New("transient sink error")
					}
				}
				out = append(out, v)
				return nil
			}, pol))
		if err != nil || !slices.Equal(out, []int{2, 4, 6}) {
			t.Fatalf("got (%v, %v), want ([2 4 6], nil)", out, err)
		}
	})

	t.Run("Policy.Do enables plain-Go fallback replacing Recover", func(t *testing.T) {
		pol := automi.NewPolicy().Retry(2, 0)
		got, err := automi.FromSlice([]string{"ok", "missing"}).
			TryMap(func(ctx context.Context, key string) (string, error) {
				var val string
				err := pol.Do(ctx, func(_ context.Context) error {
					if key == "missing" {
						return errors.New("not found")
					}
					val = "hit:" + key
					return nil
				})
				if err != nil {
					return "fallback:" + key, nil
				}
				return val, nil
			}).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []string{"hit:ok", "fallback:missing"}) {
			t.Fatalf("got (%v, %v)", got, err)
		}
	})
}
