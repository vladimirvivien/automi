package automi_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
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
