package automi_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"

	"github.com/vladimirvivien/automi"
)

type sliceSource[T any] struct {
	items []T
}

func (s sliceSource[T]) Stream(ctx context.Context) iter.Seq2[T, error] {
	return automi.FromSlice(s.items).All(ctx)
}

func TestSources(t *testing.T) {
	errBoom := errors.New("boom")

	tests := []struct {
		name    string
		ctx     func() context.Context
		build   func() automi.Stream[int]
		want    []int
		wantErr error
	}{
		{
			name:  "zero value stream is empty",
			ctx:   context.Background,
			build: func() automi.Stream[int] { return automi.Stream[int]{} },
			want:  nil,
		},
		{
			name:  "From custom Source",
			ctx:   context.Background,
			build: func() automi.Stream[int] { return automi.From(sliceSource[int]{items: []int{1, 2, 3}}) },
			want:  []int{1, 2, 3},
		},
		{
			name:    "From nil Source yields ErrNilSource",
			ctx:     context.Background,
			build:   func() automi.Stream[int] { return automi.From[int](nil) },
			wantErr: automi.ErrNilSource,
		},
		{
			name:  "FromSlice emits items in order",
			ctx:   context.Background,
			build: func() automi.Stream[int] { return automi.FromSlice([]int{10, 20, 30}) },
			want:  []int{10, 20, 30},
		},
		{
			name: "FromSlice respects canceled context",
			ctx: func() context.Context {
				c, cancel := context.WithCancel(context.Background())
				cancel()
				return c
			},
			build:   func() automi.Stream[int] { return automi.FromSlice([]int{1, 2}) },
			wantErr: context.Canceled,
		},
		{
			name:  "FromSeq wraps iter.Seq",
			ctx:   context.Background,
			build: func() automi.Stream[int] { return automi.FromSeq(slices.Values([]int{4, 5, 6})) },
			want:  []int{4, 5, 6},
		},
		{
			name:  "FromSeq nil is empty",
			ctx:   context.Background,
			build: func() automi.Stream[int] { return automi.FromSeq[int](nil) },
			want:  nil,
		},
		{
			name: "FromSeq2 skips ErrSkip and yields items",
			ctx:  context.Background,
			build: func() automi.Stream[int] {
				return automi.FromSeq2(func(yield func(int, error) bool) {
					if !yield(1, nil) {
						return
					}
					if !yield(99, automi.ErrSkip) {
						return
					}
					yield(2, nil)
				})
			},
			want: []int{1, 2},
		},
		{
			name: "FromSeq2 stops on non-skip error",
			ctx:  context.Background,
			build: func() automi.Stream[int] {
				return automi.FromSeq2(func(yield func(int, error) bool) {
					if !yield(1, nil) {
						return
					}
					yield(0, errBoom)
				})
			},
			wantErr: errBoom,
		},
		{
			name: "FromFunc handles ErrSkip and io.EOF",
			ctx:  context.Background,
			build: func() automi.Stream[int] {
				i := 0
				return automi.FromFunc(func(context.Context) (int, error) {
					i++
					switch i {
					case 1:
						return 10, nil
					case 2:
						return 0, automi.ErrSkip
					case 3:
						return 20, nil
					default:
						return 0, io.EOF
					}
				})
			},
			want: []int{10, 20},
		},
		{
			name: "FromFunc propagates fatal error",
			ctx:  context.Background,
			build: func() automi.Stream[int] {
				return automi.FromFunc(func(context.Context) (int, error) {
					return 0, errBoom
				})
			},
			wantErr: errBoom,
		},
		{
			name:    "FromFunc nil yields ErrNilFunc",
			ctx:     context.Background,
			build:   func() automi.Stream[int] { return automi.FromFunc[int](nil) },
			wantErr: automi.ErrNilFunc,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.build().Collect(tc.ctx())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Collect() err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && !slices.Equal(got, tc.want) {
				t.Fatalf("Collect() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFromChanAndToChan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := make(chan int)
		go func() {
			defer close(in)
			for i := 1; i <= 5; i++ {
				in <- i
			}
		}()

		out := make(chan int, 5)
		err := automi.FromChan(in).
			Map(func(n int) int { return n * 10 }).
			Into(t.Context(), automi.ToChan(out, automi.CloseOnDone()))
		if err != nil {
			t.Fatalf("Into(ToChan) err = %v", err)
		}

		var got []int
		for v := range out {
			got = append(got, v)
		}
		if want := []int{10, 20, 30, 40, 50}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		in := make(chan int, 1)
		in <- 1
		cancel()

		_, err := automi.FromChan(in).Collect(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled FromChan err = %v, want context.Canceled", err)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		in := make(chan int)
		producerDone := make(chan struct{})
		go func() {
			defer close(producerDone)
			for i := 0; ; i++ {
				select {
				case <-ctx.Done():
					return
				case in <- i:
				}
			}
		}()

		got, err := automi.FromChan(in).Take(3).Collect(ctx)
		if err != nil {
			t.Fatalf("Take(3) err = %v", err)
		}
		if want := []int{0, 1, 2}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		cancel()
		<-producerDone
	})
}

func TestSyncOperators(t *testing.T) {
	t.Run("chained fused operators", func(t *testing.T) {
		var tapped []int
		normalize := func(s automi.Stream[string]) automi.Stream[int] {
			return s.TryMap(func(_ context.Context, raw string) (int, error) {
				if raw == "skip" {
					return 0, automi.ErrSkip
				}
				return strconv.Atoi(raw)
			})
		}

		got, err := automi.FromSlice([]string{"1", "skip", "2", "3", "4", "5"}).
			Through(normalize).
			Drop(1).
			Filter(func(n int) bool { return n%2 == 0 || n == 5 }).
			Tap(func(n int) { tapped = append(tapped, n) }).
			Map(func(n int) int { return n * 2 }).
			Take(2).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if want := []int{4, 8}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if wantTap := []int{2, 4}; !slices.Equal(tapped, wantTap) {
			t.Fatalf("tapped = %v, want %v", tapped, wantTap)
		}
	})

	t.Run("Take(0) does not pull upstream", func(t *testing.T) {
		pulled := false
		src := automi.FromFunc(func(context.Context) (int, error) {
			pulled = true
			return 1, nil
		})
		got, err := src.Take(0).Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if len(got) != 0 || pulled {
			t.Fatalf("got=%v pulled=%v, want empty and unpulled", got, pulled)
		}
	})

	t.Run("FlatMap handles nil iter and early break cleanly", func(t *testing.T) {
		s := automi.FromSlice([]int{0, 2, 3, 4}).
			FlatMap(func(n int) iter.Seq[int] {
				if n == 0 {
					return nil
				}
				return slices.Values([]int{n, n * 10})
			})

		var got []int
		for v, err := range s.All(t.Context()) {
			if err != nil {
				t.Fatalf("All() err = %v", err)
			}
			got = append(got, v)
			if len(got) == 3 {
				break
			}
		}
		if want := []int{2, 20, 3}; !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestSinksAndTerminals(t *testing.T) {
	ctx := t.Context()

	sum, err := automi.FromSlice([]int{1, 2, 3, 4}).
		Reduce(ctx, 10, func(acc, v int) int { return acc + v })
	if err != nil || sum != 20 {
		t.Fatalf("Reduce() = (%d, %v), want (20, nil)", sum, err)
	}

	grouped, err := automi.FromSlice([]string{"ant", "ape", "bear"}).
		GroupBy(ctx, func(s string) byte { return s[0] })
	if err != nil {
		t.Fatalf("GroupBy() err = %v", err)
	}
	if !slices.Equal(grouped['a'], []string{"ant", "ape"}) || !slices.Equal(grouped['b'], []string{"bear"}) {
		t.Fatalf("GroupBy() = %v", grouped)
	}

	var eachOut []int
	err = automi.FromSlice([]int{1, 2, 3}).Each(ctx, func(_ context.Context, v int) error {
		if v == 2 {
			return automi.ErrSkip
		}
		eachOut = append(eachOut, v)
		return nil
	})
	if err != nil || !slices.Equal(eachOut, []int{1, 3}) {
		t.Fatalf("Each() = (%v, %v), want ([1 3], nil)", eachOut, err)
	}

	if err := automi.FromSlice([]int{1, 2}).Into(ctx, automi.Discard[int]()); err != nil {
		t.Fatalf("Discard() err = %v", err)
	}

	err = automi.FromSlice([]int{1}).Into(ctx, nil)
	if !errors.Is(err, automi.ErrNilSink) {
		t.Fatalf("Into(nil) err = %v, want ErrNilSink", err)
	}

	err = automi.FromSlice([]int{1}).Into(ctx, automi.ToChan[int](nil, automi.CloseOnDone()))
	if !errors.Is(err, automi.ErrNilSink) {
		t.Fatalf("ToChan(nil) err = %v, want ErrNilSink", err)
	}

	err = automi.FromSlice([]int{1}).Into(ctx, automi.ToSlice[int](nil))
	if !errors.Is(err, automi.ErrNilSink) {
		t.Fatalf("ToSlice(nil) err = %v, want ErrNilSink", err)
	}
}

func TestErrStop(t *testing.T) {
	t.Run("FromSeq2 and FromFunc stop cleanly on ErrStop", func(t *testing.T) {
		seqGot, err := automi.FromSeq2(func(yield func(int, error) bool) {
			if !yield(1, nil) {
				return
			}
			if !yield(0, automi.ErrStop) {
				return
			}
			t.Fatal("FromSeq2 continued pulling after ErrStop")
		}).Collect(t.Context())
		if err != nil || !slices.Equal(seqGot, []int{1}) {
			t.Fatalf("FromSeq2 ErrStop = (%v, %v), want ([1], nil)", seqGot, err)
		}

		pulls := 0
		funcGot, err := automi.FromFunc(func(context.Context) (int, error) {
			pulls++
			switch pulls {
			case 1:
				return 10, nil
			case 2:
				return 0, automi.ErrStop
			default:
				t.Fatal("FromFunc pulled after ErrStop")
				return 0, nil
			}
		}).Collect(t.Context())
		if err != nil || !slices.Equal(funcGot, []int{10}) {
			t.Fatalf("FromFunc ErrStop = (%v, %v), want ([10], nil)", funcGot, err)
		}
	})

	t.Run("TryMap ErrStop stops upstream channel producer cleanly", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			upstreamDone := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			go func() {
				defer close(upstreamDone)
				for i := 1; ; i++ {
					select {
					case in <- i:
					case <-ctx.Done():
						return
					}
				}
			}()

			got, err := automi.FromChan(in).
				TryMap(func(_ context.Context, v int) (int, error) {
					if v == 3 {
						return 0, automi.ErrStop
					}
					return v * 10, nil
				}).
				Collect(ctx)
			if err != nil {
				t.Fatalf("Collect() err = %v, want nil", err)
			}
			if want := []int{10, 20}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			cancel()
			<-upstreamDone
		})
	})

	t.Run("Each and ToFunc stop cleanly on ErrStop and cancel upstream", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			in := make(chan int)
			upstreamDone := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			go func() {
				defer close(upstreamDone)
				for i := 1; ; i++ {
					select {
					case in <- i:
					case <-ctx.Done():
						return
					}
				}
			}()

			var seen []int
			err := automi.FromChan(in).
				Buffer(4).
				Each(ctx, func(_ context.Context, v int) error {
					if v == 3 {
						return automi.ErrStop
					}
					seen = append(seen, v)
					return nil
				})
			if err != nil {
				t.Fatalf("Each() err = %v, want nil", err)
			}
			if want := []int{1, 2}; !slices.Equal(seen, want) {
				t.Fatalf("seen = %v, want %v", seen, want)
			}
			cancel()
			<-upstreamDone
		})
	})
}
