package automi

import (
	"context"
	"errors"
	"iter"
	"sync"
)

// Concat emits all elements from each stream sequentially in argument order.
func Concat[T any](streams ...Stream[T]) Stream[T] {
	if len(streams) == 0 {
		return Stream[T]{seq: emptySeq[T]}
	}
	if len(streams) == 1 {
		return streams[0]
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			for _, st := range streams {
				if cerr := ctx.Err(); cerr != nil {
					var zero T
					yield(zero, cerr)
					return
				}
				for v, err := range st.iter(ctx) {
					if err != nil {
						var zero T
						yield(zero, err)
						return
					}
					if !yield(v, nil) {
						return
					}
				}
			}
		}
	}}
}

// Merge concurrently fans in elements from multiple streams into a single stream.
// An error or early termination cancels all sibling streams and awaits teardown.
func Merge[T any](streams ...Stream[T]) Stream[T] {
	if len(streams) == 0 {
		return Stream[T]{seq: emptySeq[T]}
	}
	if len(streams) == 1 {
		return streams[0]
	}
	return Stream[T]{seq: func(ctx context.Context) iter.Seq2[T, error] {
		return func(yield func(T, error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			out := make(chan streamMsg[T], len(streams))
			var producersWG sync.WaitGroup
			var closerWG sync.WaitGroup

			defer func() {
				cancel()
				closerWG.Wait()
			}()

			for _, st := range streams {
				producersWG.Add(1)
				go func(st Stream[T]) {
					defer producersWG.Done()
					for v, err := range st.iter(innerCtx) {
						msg := streamMsg[T]{val: v, err: err, hasErr: err != nil}
						select {
						case out <- msg:
						case <-innerCtx.Done():
							return
						}
						if msg.hasErr {
							return
						}
					}
				}(st)
			}

			closerWG.Add(1)
			go func() {
				defer closerWG.Done()
				producersWG.Wait()
				close(out)
			}()

			for msg := range out {
				if msg.hasErr {
					var zero T
					yield(zero, msg.err)
					return
				}
				if !yield(msg.val, nil) {
					return
				}
			}
			if cerr := innerCtx.Err(); cerr != nil {
				var zero T
				yield(zero, cerr)
			}
		}
	}}
}

// Zip pairs elements by position from a and b, stopping when either stream ends.
// Remaining elements from the longer stream are canceled and cleaned up on return.
func Zip[A, B any](a Stream[A], b Stream[B]) Stream[Pair[A, B]] {
	return Stream[Pair[A, B]]{seq: func(ctx context.Context) iter.Seq2[Pair[A, B], error] {
		return func(yield func(Pair[A, B], error) bool) {
			innerCtx, cancel := context.WithCancel(ctx)
			nextA, stopA := iter.Pull2(a.iter(innerCtx))
			nextB, stopB := iter.Pull2(b.iter(innerCtx))
			defer func() {
				// Cancel before stopping pull coroutines so blocked upstream sources unblock immediately.
				cancel()
				stopA()
				stopB()
			}()

			for {
				va, erra, oka := nextA()
				if !oka {
					return
				}
				if erra != nil {
					var zero Pair[A, B]
					yield(zero, erra)
					return
				}

				vb, errb, okb := nextB()
				if !okb {
					return
				}
				if errb != nil {
					var zero Pair[A, B]
					yield(zero, errb)
					return
				}

				if !yield(Pair[A, B]{First: va, Second: vb}, nil) {
					return
				}
			}
		}
	}}
}

// FanOut broadcasts every element from s into all provided sinks concurrently.
// A non-nil error from the upstream stream or any sink cancels all siblings and returns the error.
func FanOut[T any](ctx context.Context, s Stream[T], sinks ...Sink[T]) error {
	ctx = normalizeCtx(ctx)
	for _, sink := range sinks {
		if sink == nil {
			return ErrNilSink
		}
	}
	switch len(sinks) {
	case 0:
		return s.Into(ctx, Discard[T]())
	case 1:
		return s.Into(ctx, sinks[0])
	}

	innerCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	chs := make([]chan T, len(sinks))
	doneChs := make([]chan struct{}, len(sinks))
	for i := range sinks {
		chs[i] = make(chan T, 16)
		doneChs[i] = make(chan struct{})
	}

	var (
		mu       sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if firstErr == nil || (errors.Is(firstErr, context.Canceled) && !errors.Is(err, context.Canceled)) {
			firstErr = err
		}
	}

	var wg sync.WaitGroup
	for i, sink := range sinks {
		wg.Add(1)
		go func(sink Sink[T], ch <-chan T, done chan struct{}) {
			defer wg.Done()
			defer close(done)
			if err := sink.Consume(innerCtx, FromChan(ch).iter(innerCtx)); err != nil {
				recordErr(err)
				cancel()
			}
		}(sink, chs[i], doneChs[i])
	}

	func() {
		defer func() {
			for _, ch := range chs {
				close(ch)
			}
		}()

		for v, err := range s.iter(innerCtx) {
			if err != nil {
				recordErr(err)
				cancel()
				return
			}
			active := 0
			for i := range chs {
				select {
				case chs[i] <- v:
					active++
				case <-doneChs[i]:
				case <-innerCtx.Done():
					recordErr(innerCtx.Err())
					return
				}
			}
			if active == 0 {
				return
			}
		}
	}()

	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	return firstErr
}
