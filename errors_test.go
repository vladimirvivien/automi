package automi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"runtime"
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

type validationErr struct {
	Item string
	Msg  string
}

func (e *validationErr) Error() string {
	return e.Item + ": " + e.Msg
}

type temporaryErr interface {
	error
	Temporary() bool
}

type tempFailure struct {
	msg string
}

func (e *tempFailure) Error() string   { return e.msg }
func (e *tempFailure) Temporary() bool { return true }

func TestErrorIntoTypedMatching(t *testing.T) {
	t.Run("routes *csv.ParseError via MapSink to ToCSV while healthy rows flow", func(t *testing.T) {
		csvData := "id,val\n1,10\n2,bad,extra\n3,30\n4\n5,50\n"

		var parseErrCSV bytes.Buffer
		errSink := automi.MapSink(func(e *csv.ParseError) []string {
			return []string{strconv.Itoa(e.Line), e.Err.Error()}
		}, automi.ToCSV(&parseErrCSV))

		got, err := automi.FromCSV(strings.NewReader(csvData), automi.SkipHeader()).
			ErrorInto(errSink).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		wantRows := [][]string{{"1", "10"}, {"3", "30"}, {"5", "50"}}
		if len(got) != len(wantRows) {
			t.Fatalf("got %d rows %v, want %v", len(got), got, wantRows)
		}
		for i := range wantRows {
			if !slices.Equal(got[i], wantRows[i]) {
				t.Fatalf("row[%d] = %v, want %v", i, got[i], wantRows[i])
			}
		}

		// Line 3 ("2,bad,extra") and Line 5 ("4") both trigger ErrFieldCount.
		out := parseErrCSV.String()
		if !strings.Contains(out, "3,") || !strings.Contains(out, "5,") {
			t.Fatalf("parseErrCSV = %q, want parse errors for lines 3 and 5", out)
		}
	})

	t.Run("routes wrapped *validationErr to slog ToFunc and StreamSink Batch", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

		slogSink := automi.ToFunc(func(ctx context.Context, ve *validationErr) error {
			logger.WarnContext(ctx, "validation failed", "item", ve.Item, "msg", ve.Msg)
			return nil
		})

		got, err := automi.FromSlice([]string{"ok1", "bad1", "ok2"}).
			TryMap(func(_ context.Context, s string) (string, error) {
				if strings.HasPrefix(s, "bad") {
					return "", fmt.Errorf("parse: %w", &validationErr{Item: s, Msg: "invalid prefix"})
				}
				return strings.ToUpper(s), nil
			}).
			ErrorInto(slogSink).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if want := []string{"OK1", "OK2"}; !slices.Equal(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
		if !strings.Contains(logBuf.String(), `"item":"bad1"`) {
			t.Fatalf("slog output = %q, want item=bad1", logBuf.String())
		}

		var batches [][]*validationErr
		batchSink := automi.StreamSink(func(ctx context.Context, errs automi.Stream[*validationErr]) error {
			return automi.Batch(errs, automi.MaxSize(2)).Into(ctx, automi.ToSlice(&batches))
		})
		got, err = automi.FromSlice([]string{"a", "bad1", "bad2", "bad3", "b"}).
			TryMap(func(_ context.Context, s string) (string, error) {
				if strings.HasPrefix(s, "bad") {
					return "", &validationErr{Item: s, Msg: "rejected"}
				}
				return s, nil
			}).
			ErrorInto(batchSink).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() with StreamSink err = %v", err)
		}
		if want := []string{"a", "b"}; !slices.Equal(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
		if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 1 {
			t.Fatalf("batches = %v, want batch sizes [2, 1]", batches)
		}
	})

	t.Run("supports catch-all error and custom error interfaces", func(t *testing.T) {
		var caught []error
		got, err := automi.FromSlice([]int{1, 2, 3}).
			TryMap(func(_ context.Context, n int) (int, error) {
				if n == 2 {
					return 0, errors.New("bad two")
				}
				return n * 10, nil
			}).
			ErrorInto(automi.ToSlice(&caught)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{10, 30}) {
			t.Fatalf("Collect() = (%v, %v)", got, err)
		}
		if len(caught) != 1 || caught[0].Error() != "bad two" {
			t.Fatalf("caught = %v, want [bad two]", caught)
		}

		var tempErrs []temporaryErr
		got, err = automi.FromSlice([]int{1, 2, 3}).
			TryMap(func(_ context.Context, n int) (int, error) {
				if n == 2 {
					return 0, fmt.Errorf("wrapped: %w", &tempFailure{msg: "retry later"})
				}
				return n, nil
			}).
			ErrorInto(automi.ToSlice(&tempErrs)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{1, 3}) {
			t.Fatalf("Collect() = (%v, %v)", got, err)
		}
		if len(tempErrs) != 1 || !tempErrs[0].Temporary() {
			t.Fatalf("tempErrs = %v, want 1 temporary error", tempErrs)
		}
	})
}

func TestErrorIntoStackedTriageAndScoping(t *testing.T) {
	t.Run("stacked ErrorInto performs ordered triage and unmatched errors fail fast", func(t *testing.T) {
		errDB := errors.New("database unreachable")
		csvInput := "row\nok\nbad,extra\nfail-val\nfail-db\n"

		var parseErrs []*csv.ParseError
		var valErrs []*validationErr

		pipeline := func(input string, catchAll automi.Sink[error]) ([]string, error) {
			s := automi.FromCSV(strings.NewReader(input), automi.SkipHeader()).
				TryMap(func(_ context.Context, row []string) (string, error) {
					switch row[0] {
					case "fail-val":
						return "", &validationErr{Item: row[0], Msg: "bad content"}
					case "fail-db":
						return "", errDB
					default:
						return row[0], nil
					}
				}).
				ErrorInto(automi.ToSlice(&parseErrs)).
				ErrorInto(automi.ToSlice(&valErrs))
			if catchAll != nil {
				s = s.ErrorInto(catchAll)
			}
			return s.Collect(t.Context())
		}

		// Without catch-all, errDB stops the pipeline fail-fast after routing parse & validation errors.
		_, err := pipeline(csvInput, nil)
		if !errors.Is(err, errDB) {
			t.Fatalf("pipeline(no catchAll) err = %v, want errDB", err)
		}
		if len(parseErrs) != 1 || len(valErrs) != 1 {
			t.Fatalf("parseErrs=%d valErrs=%d, want 1 and 1", len(parseErrs), len(valErrs))
		}

		// Specific inner sink wins before outer catch-all; no double delivery.
		parseErrs = nil
		valErrs = nil
		var catchAllErrs []error
		got, err := pipeline("row\nok\nbad,extra\nfail-val\nfail-db\nafter\n", automi.ToSlice(&catchAllErrs))
		if err != nil {
			t.Fatalf("pipeline(with catchAll) err = %v", err)
		}
		if want := []string{"ok", "after"}; !slices.Equal(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
		if len(parseErrs) != 1 || len(valErrs) != 1 || len(catchAllErrs) != 1 {
			t.Fatalf("counts parse=%d val=%d catchAll=%d, want 1/1/1", len(parseErrs), len(valErrs), len(catchAllErrs))
		}
		if !errors.Is(catchAllErrs[0], errDB) {
			t.Fatalf("catchAllErrs[0] = %v, want errDB", catchAllErrs[0])
		}
	})

	t.Run("upstream scoping only catches upstream of ErrorInto mount point", func(t *testing.T) {
		errDownstream := errors.New("downstream transform failed")
		var csvErrs []*csv.ParseError

		_, err := automi.FromCSV(strings.NewReader("h\na\nb,c\nd\n"), automi.SkipHeader()).
			ErrorInto(automi.ToSlice(&csvErrs)).
			TryMap(func(_ context.Context, row []string) (string, error) {
				if row[0] == "d" {
					return "", errDownstream
				}
				return row[0], nil
			}).
			Collect(t.Context())
		if !errors.Is(err, errDownstream) {
			t.Fatalf("err = %v, want errDownstream", err)
		}
		if len(csvErrs) != 1 {
			t.Fatalf("len(csvErrs) = %d, want 1", len(csvErrs))
		}
	})
}

func TestErrorIntoStageCoverage(t *testing.T) {
	errItem := errors.New("item failed")

	t.Run("FromFunc and FromSeq2", func(t *testing.T) {
		idx := 0
		var funcErrs []error
		got, err := automi.FromFunc(func(context.Context) (int, error) {
			idx++
			switch idx {
			case 1, 3:
				return idx, nil
			case 2:
				return 0, errItem
			default:
				return 0, io.EOF
			}
		}).ErrorInto(automi.ToSlice(&funcErrs)).Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{1, 3}) || len(funcErrs) != 1 {
			t.Fatalf("FromFunc = (%v, %v, errs=%v)", got, err, funcErrs)
		}

		var seqErrs []error
		got, err = automi.FromSeq2(func(yield func(int, error) bool) {
			if !yield(10, nil) {
				return
			}
			if !yield(0, errItem) {
				return
			}
			yield(20, nil)
		}).ErrorInto(automi.ToSlice(&seqErrs)).Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{10, 20}) || len(seqErrs) != 1 {
			t.Fatalf("FromSeq2 = (%v, %v, errs=%v)", got, err, seqErrs)
		}
	})

	t.Run("TryFlatMap", func(t *testing.T) {
		var flatErrs []error
		got, err := automi.FromSlice([]int{1, 2}).
			TryFlatMap(func(_ context.Context, n int) iter.Seq2[int, error] {
				return func(yield func(int, error) bool) {
					if !yield(n*10, nil) {
						return
					}
					if n == 1 {
						if !yield(0, errItem) {
							return
						}
					}
					yield(n*10+1, nil)
				}
			}).ErrorInto(automi.ToSlice(&flatErrs)).Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{10, 11, 20, 21}) || len(flatErrs) != 1 {
			t.Fatalf("TryFlatMap = (%v, %v, errs=%v)", got, err, flatErrs)
		}
	})

	t.Run("ParMap serial, unordered, and Ordered with race-free ToSlice", func(t *testing.T) {
		items := make([]int, 20)
		for i := range items {
			items[i] = i
		}
		parFn := func(_ context.Context, n int) (int, error) {
			if n%5 == 0 {
				return 0, &validationErr{Item: strconv.Itoa(n), Msg: "div5"}
			}
			return n, nil
		}

		for _, tc := range []struct {
			name    string
			opts    []automi.ParOption
			ordered bool
		}{
			{name: "Workers(1) serial", opts: []automi.ParOption{automi.Workers(1)}, ordered: true},
			{name: "Workers(4) unordered", opts: []automi.ParOption{automi.Workers(4)}, ordered: false},
			{name: "Workers(4) Ordered", opts: []automi.ParOption{automi.Workers(4), automi.Ordered()}, ordered: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var errs []*validationErr
				got, err := automi.FromSlice(items).
					ParMap(parFn, tc.opts...).
					ErrorInto(automi.ToSlice(&errs)).
					Collect(t.Context())
				if err != nil {
					t.Fatalf("Collect() err = %v", err)
				}
				if len(errs) != 4 {
					t.Fatalf("len(errs) = %d, want 4", len(errs))
				}
				var want []int
				for _, n := range items {
					if n%5 != 0 {
						want = append(want, n)
					}
				}
				if tc.ordered {
					if !slices.Equal(got, want) {
						t.Fatalf("got = %v, want ordered %v", got, want)
					}
				} else {
					slices.Sort(got)
					if !slices.Equal(got, want) {
						t.Fatalf("sorted got = %v, want %v", got, want)
					}
				}
			})
		}
	})
}

func TestErrorIntoGuardrailsAndFailFastBoundaries(t *testing.T) {
	t.Run("Step policies run before ErrorInto and take precedence", func(t *testing.T) {
		var attempts atomic.Int32
		var transientSink []error

		// Transient error recovers after 1 retry -> ErrorInto receives nothing.
		stepRetryRecovered := automi.Do(func(_ context.Context, n int) (int, error) {
			if n == 2 && attempts.Add(1) == 1 {
				return 0, errors.New("transient")
			}
			return n, nil
		}).Retry(2, 0)

		got, err := automi.FromSlice([]int{1, 2, 3}).
			TryMap(stepRetryRecovered).
			ErrorInto(automi.ToSlice(&transientSink)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{1, 2, 3}) || len(transientSink) != 0 {
			t.Fatalf("step retry recovered = (%v, %v, errs=%v)", got, err, transientSink)
		}

		// Step.Recover supplies fallback -> ErrorInto receives nothing.
		var recoverSink []error
		stepRecover := automi.Do(func(_ context.Context, n int) (int, error) {
			if n == 2 {
				return 0, errors.New("boom")
			}
			return n, nil
		}).Recover(func(_ context.Context, n int, _ error) (int, error) {
			return -n, nil
		})

		got, err = automi.FromSlice([]int{1, 2, 3}).
			TryMap(stepRecover).
			ErrorInto(automi.ToSlice(&recoverSink)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []int{1, -2, 3}) || len(recoverSink) != 0 {
			t.Fatalf("step recover = (%v, %v, errs=%v)", got, err, recoverSink)
		}

		// Step.OnError handles and returns ErrSkip -> ErrorInto does not receive it again.
		var onErrCalled bool
		var stepSink []error
		stepOnErr := automi.Do(func(_ context.Context, n int) (int, error) {
			if n == 2 {
				return 0, errors.New("step failure")
			}
			return n, nil
		}).OnError(func(_ context.Context, _ int, _ error) error {
			onErrCalled = true
			return automi.ErrSkip
		})

		got, err = automi.FromSlice([]int{1, 2, 3}).
			TryMap(stepOnErr).
			ErrorInto(automi.ToSlice(&stepSink)).
			Collect(t.Context())
		if err != nil || !onErrCalled || !slices.Equal(got, []int{1, 3}) || len(stepSink) != 0 {
			t.Fatalf("step OnError = (%v, %v, onErr=%v, errs=%v)", got, err, onErrCalled, stepSink)
		}

		// Escaping ErrCircuitOpen routes to ErrorInto once retries & breaker reject.
		var cbErrs []error
		cbStep := automi.Do(func(_ context.Context, n int) (int, error) {
			return 0, errors.New("dep down")
		}).CircuitBreaker(1, time.Hour)

		got, err = automi.FromSlice([]int{1, 2}).
			TryMap(cbStep).
			ErrorInto(automi.ToSlice(&cbErrs)).
			Collect(t.Context())
		if err != nil || len(got) != 0 || len(cbErrs) != 2 || !errors.Is(cbErrs[1], automi.ErrCircuitOpen) {
			t.Fatalf("circuit breaker escaping = (%v, %v, errs=%v)", got, err, cbErrs)
		}
	})

	t.Run("nested independent streams inside callbacks are never hijacked by outer ErrorInto", func(t *testing.T) {
		errInner := errors.New("inner pipeline failed")
		var outerErrs []error
		var callbackSawInnerErr bool

		_, err := automi.FromSlice([]int{1, 2}).
			TryMap(func(ctx context.Context, n int) (int, error) {
				_, innerErr := automi.FromSlice([]int{n}).
					TryMap(func(_ context.Context, _ int) (int, error) {
						return 0, errInner
					}).
					Collect(ctx)
				if errors.Is(innerErr, errInner) {
					callbackSawInnerErr = true
					return n, nil // callback caught inner error itself
				}
				return 0, errors.New("inner error was unexpectedly swallowed")
			}).
			ErrorInto(automi.ToSlice(&outerErrs)).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("outer Collect() err = %v", err)
		}
		if !callbackSawInnerErr || len(outerErrs) != 0 {
			t.Fatalf("callbackSawInnerErr=%v outerErrs=%v", callbackSawInnerErr, outerErrs)
		}

		// Also verify inside ParMap workers.
		callbackSawInnerErr = false
		_, err = automi.FromSlice([]int{1}).
			ParMap(func(ctx context.Context, n int) (int, error) {
				_, innerErr := automi.FromSlice([]int{n}).
					TryMap(func(_ context.Context, _ int) (int, error) {
						return 0, errInner
					}).
					Collect(ctx)
				if !errors.Is(innerErr, errInner) {
					return 0, errors.New("inner error was swallowed inside ParMap")
				}
				return n, nil
			}, automi.Workers(2)).
			ErrorInto(automi.ToSlice(&outerErrs)).
			Collect(t.Context())
		if err != nil || len(outerErrs) != 0 {
			t.Fatalf("ParMap nested stream err=%v outerErrs=%v", err, outerErrs)
		}
	})

	t.Run("nil sink, wiring errors, panics, parent cancellation, and unresumable I/O remain fail-fast", func(t *testing.T) {
		var caught []error

		if _, err := automi.FromSlice([]int{1}).ErrorInto[error](nil).Collect(t.Context()); !errors.Is(err, automi.ErrNilSink) {
			t.Fatalf("ErrorInto(nil) err = %v, want ErrNilSink", err)
		}
		if _, err := automi.FromCSV(nil).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, automi.ErrNilReader) {
			t.Fatalf("FromCSV(nil) err = %v, want ErrNilReader", err)
		}
		if _, err := automi.FromSlice([]int{1}).Filter(nil).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, automi.ErrNilFunc) {
			t.Fatalf("Filter(nil) err = %v, want ErrNilFunc", err)
		}
		if _, err := automi.FromSlice([]int{1}).RateLimit(0).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, automi.ErrInvalidRate) {
			t.Fatalf("RateLimit(0) err = %v, want ErrInvalidRate", err)
		}

		// ParMap worker panics across serial, unordered, and Ordered().
		for _, opts := range [][]automi.ParOption{
			{automi.Workers(1)},
			{automi.Workers(2)},
			{automi.Workers(2), automi.Ordered()},
		} {
			caught = nil
			_, err := automi.FromSlice([]int{1}).
				ParMap(func(context.Context, int) (int, error) {
					panic("worker boom")
				}, opts...).
				ErrorInto(automi.ToSlice(&caught)).
				Collect(t.Context())
			if err == nil || !strings.Contains(err.Error(), "automi: worker panic: worker boom") {
				t.Fatalf("ParMap(%v) panic err = %v, want worker panic", opts, err)
			}
			if len(caught) != 0 {
				t.Fatalf("worker panic unexpectedly routed to ErrorInto: %v", caught)
			}
		}

		// Parent context cancellation.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		caught = nil
		_, err := automi.FromSlice([]int{1, 2}).
			TryMap(func(c context.Context, _ int) (int, error) { return 0, c.Err() }).
			ErrorInto(automi.ToSlice(&caught)).
			Collect(ctx)
		if !errors.Is(err, context.Canceled) || len(caught) != 0 {
			t.Fatalf("canceled ctx err=%v caught=%v", err, caught)
		}

		// Unresumable I/O errors: FromReader, FromLines (ErrTooLong + Read error), FromCSV non-parse reader error, FromCSV SkipHeader error.
		errIO := errors.New("disk read failed")
		caught = nil
		if _, err := automi.FromReader(&errReader{err: errIO}, 16).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, errIO) || len(caught) != 0 {
			t.Fatalf("FromReader IO err=%v caught=%v", err, caught)
		}
		if _, err := automi.FromLines(strings.NewReader("toolong\n"), automi.MaxLineSize(4)).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, bufio.ErrTooLong) || len(caught) != 0 {
			t.Fatalf("FromLines ErrTooLong err=%v caught=%v", err, caught)
		}
		if _, err := automi.FromLines(&errReader{err: errIO}).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, errIO) || len(caught) != 0 {
			t.Fatalf("FromLines IO err=%v caught=%v", err, caught)
		}
		if _, err := automi.FromCSV(&errReader{chunks: [][]byte{[]byte("h\na\n"), nil}, err: errIO}, automi.SkipHeader()).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); !errors.Is(err, errIO) || len(caught) != 0 {
			t.Fatalf("FromCSV IO err=%v caught=%v", err, caught)
		}
		if _, err := automi.FromCSV(strings.NewReader("\"unclosed-header"), automi.SkipHeader()).ErrorInto(automi.ToSlice(&caught)).Collect(t.Context()); err == nil || len(caught) != 0 {
			t.Fatalf("FromCSV SkipHeader parse err=%v caught=%v", err, caught)
		}
	})
}

func TestErrorIntoLifecycleFlushIsolationBudgetAndLeaks(t *testing.T) {
	t.Run("flushes partial error batch cleanly before Into returns", func(t *testing.T) {
		var batches [][]error
		errSink := automi.StreamSink(func(ctx context.Context, errs automi.Stream[error]) error {
			return automi.Batch(errs, automi.MaxSize(100)).Into(ctx, automi.ToSlice(&batches))
		})

		got, err := automi.FromSlice([]int{1, 2, 3, 4}).
			TryMap(func(_ context.Context, n int) (int, error) {
				if n%2 == 0 {
					return 0, fmt.Errorf("err-%d", n)
				}
				return n, nil
			}).
			ErrorInto(errSink).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if !slices.Equal(got, []int{1, 3}) {
			t.Fatalf("got = %v, want [1 3]", got)
		}
		if len(batches) != 1 || len(batches[0]) != 2 {
			t.Fatalf("batches = %v, want 1 flushed batch of 2 errors", batches)
		}
	})

	t.Run("auxiliary sink error cancels main pipeline and surfaces sink error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			errSinkBoom := errors.New("error sink write failure")
			itemCount := 0
			upstream := automi.FromFunc(func(ctx context.Context) (int, error) {
				itemCount++
				if itemCount == 1 {
					return 1, nil
				}
				// Wait for cancellation after failing on item 1.
				<-ctx.Done()
				return 0, ctx.Err()
			})

			_, err := upstream.
				TryMap(func(_ context.Context, n int) (int, error) {
					return 0, fmt.Errorf("item-%d", n)
				}).
				ErrorInto(automi.ToFunc(func(_ context.Context, _ error) error {
					return errSinkBoom
				})).
				Collect(t.Context())
			if !errors.Is(err, errSinkBoom) {
				t.Fatalf("err = %v, want errSinkBoom", err)
			}
		})
	})

	t.Run("IsolateErrors keeps main pipeline running when auxiliary error sink fails", func(t *testing.T) {
		errSinkFail := errors.New("dlq unavailable")
		var isolated atomic.Int32
		failingErrSink := automi.ToFunc(func(_ context.Context, _ error) error {
			return errSinkFail
		})

		got, err := automi.FromSlice([]int{1, 2, 3, 4, 5}).
			TryMap(func(_ context.Context, n int) (int, error) {
				if n%2 == 0 {
					return 0, fmt.Errorf("bad-%d", n)
				}
				return n, nil
			}).
			ErrorInto(automi.IsolateErrors(failingErrSink, func(e error) {
				if errors.Is(e, errSinkFail) {
					isolated.Add(1)
				}
			})).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v, want nil", err)
		}
		if want := []int{1, 3, 5}; !slices.Equal(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
		if isolated.Load() != 1 {
			t.Fatalf("isolated = %d, want 1", isolated.Load())
		}
	})

	t.Run("BufferSink DropOldest keeps slow error sink from stalling main pipeline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var (
				mainMu   sync.Mutex
				mainGot  []int
				slowMu   sync.Mutex
				slowGot  []error
				slowGate = make(chan struct{})
				mainDone = make(chan struct{})
			)

			const total = 40
			items := make([]int, total)
			for i := range items {
				items[i] = i + 1
			}

			var runErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				runErr = automi.FromSlice(items).
					TryMap(func(_ context.Context, n int) (int, error) {
						if n%2 == 0 {
							return 0, fmt.Errorf("bad-%d", n)
						}
						return n, nil
					}).
					ErrorInto(automi.BufferSink(automi.ToFunc(func(ctx context.Context, e error) error {
						select {
						case <-slowGate:
						case <-ctx.Done():
							return ctx.Err()
						}
						slowMu.Lock()
						slowGot = append(slowGot, e)
						slowMu.Unlock()
						return nil
					}), 2, automi.DropOldest())).
					Into(t.Context(), automi.ToFunc(func(_ context.Context, v int) error {
						mainMu.Lock()
						mainGot = append(mainGot, v)
						n := len(mainGot)
						mainMu.Unlock()
						if n == total/2 {
							close(mainDone)
						}
						return nil
					}))
			}()

			<-mainDone
			close(slowGate)
			<-done

			if runErr != nil {
				t.Fatalf("Into() err = %v", runErr)
			}
			slowMu.Lock()
			gotSlow := len(slowGot)
			slowMu.Unlock()
			if gotSlow >= total/2 {
				t.Fatalf("expected slow error sink to drop overflow items; received all %d", gotSlow)
			}
		})
	})

	t.Run("error budget via Take(N) stops main stream cleanly on exceeded budget", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var recorded []error
			budgetReached := make(chan struct{})
			budgetSink := automi.StreamSink(func(ctx context.Context, errs automi.Stream[error]) error {
				err := errs.Take(2).Into(ctx, automi.ToSlice(&recorded))
				close(budgetReached)
				return err
			})

			seq := 0
			got, err := automi.FromFunc(func(_ context.Context) (int, error) {
				seq++
				if seq == 3 {
					// Wait deterministically for the error sink to finish its Take(2) budget and close.
					<-budgetReached
					synctest.Wait()
				}
				return seq, nil
			}).
				TryMap(func(_ context.Context, n int) (int, error) {
					if n >= 1 && n <= 3 {
						return 0, fmt.Errorf("err-%d", n)
					}
					return n, nil
				}).
				ErrorInto(budgetSink).
				Collect(t.Context())
			if err != nil {
				t.Fatalf("Collect() err = %v, want clean stop (nil)", err)
			}
			if len(got) != 0 {
				t.Fatalf("got = %v, want [] (stopped at error budget)", got)
			}
			if len(recorded) != 2 {
				t.Fatalf("len(recorded) = %d, want 2", len(recorded))
			}
		})
	})

	t.Run("early downstream exit flushes queued errors and parent cancel unblocks sink without leaks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var errs []error
			got, err := automi.FromSlice([]int{1, 2, 3, 4, 5, 6}).
				TryMap(func(_ context.Context, n int) (int, error) {
					if n == 2 {
						return 0, errors.New("skip-2")
					}
					return n, nil
				}).
				ErrorInto(automi.ToSlice(&errs)).
				Take(2).
				Collect(t.Context())
			if err != nil {
				t.Fatalf("Take(2).Collect() err = %v", err)
			}
			if want := []int{1, 3}; !slices.Equal(got, want) {
				t.Fatalf("got = %v, want %v", got, want)
			}
			if len(errs) != 1 || errs[0].Error() != "skip-2" {
				t.Fatalf("errs = %v, want [skip-2]", errs)
			}
		})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			sinkEntered := make(chan struct{})
			done := make(chan struct{})
			var runErr error

			go func() {
				defer close(done)
				_, runErr = automi.FromSlice([]int{1, 2}).
					TryMap(func(_ context.Context, _ int) (int, error) {
						return 0, errors.New("trigger")
					}).
					ErrorInto(automi.ToFunc(func(sctx context.Context, _ error) error {
						select {
						case <-sinkEntered:
						default:
							close(sinkEntered)
						}
						<-sctx.Done()
						return sctx.Err()
					})).
					Collect(ctx)
			}()

			<-sinkEntered
			cancel()
			<-done

			if !errors.Is(runErr, context.Canceled) {
				t.Fatalf("Collect() err = %v, want context.Canceled", runErr)
			}
		})

		base := runtime.NumGoroutine()
		var errs []error
		_, err := automi.FromSlice([]int{1, 2, 3, 4, 5}).
			TryMap(func(_ context.Context, n int) (int, error) {
				if n%2 == 0 {
					return 0, fmt.Errorf("err-%d", n)
				}
				return n, nil
			}).
			ErrorInto(automi.ToSlice(&errs)).
			Take(2).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if len(errs) != 1 {
			t.Fatalf("errs = %v, want 1 flushed error", errs)
		}
		if got := runtime.NumGoroutine(); got > base+1 {
			t.Fatalf("goroutines leaked: before=%d after=%d", base, got)
		}
	})
}
