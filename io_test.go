package automi_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vladimirvivien/automi"
)

type errReader struct {
	chunks [][]byte
	idx    int
	err    error
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.idx < len(r.chunks) {
		n := copy(p, r.chunks[r.idx])
		r.idx++
		if r.idx == len(r.chunks) {
			return n, r.err
		}
		return n, nil
	}
	return 0, r.err
}

type failWriter struct {
	err error
}

func (w failWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestCSVSourceAndSink(t *testing.T) {
	input := "name;score\nAlice;10\nBob;20\n"
	var out bytes.Buffer

	err := automi.FromCSV(strings.NewReader(input), automi.Comma(';'), automi.SkipHeader()).
		Map(func(row []string) []string {
			return []string{strings.ToUpper(row[0]), row[1]}
		}).
		Into(t.Context(), automi.ToCSV(&out))
	if err != nil {
		t.Fatalf("CSV pipeline err = %v", err)
	}
	want := "ALICE,10\nBOB,20\n"
	if out.String() != want {
		t.Fatalf("out = %q, want %q", out.String(), want)
	}

	if _, err := automi.FromCSV(nil).Collect(t.Context()); !errors.Is(err, automi.ErrNilReader) {
		t.Fatalf("FromCSV(nil) err = %v, want ErrNilReader", err)
	}
	if err := automi.FromSlice([][]string{{"a"}}).Into(t.Context(), automi.ToCSV(nil)); !errors.Is(err, automi.ErrNilWriter) {
		t.Fatalf("ToCSV(nil) err = %v, want ErrNilWriter", err)
	}
	if err := automi.FromSlice([][]string{{"a"}}).Into(t.Context(), automi.ToCSV(failWriter{err: errors.New("write err")})); err == nil {
		t.Fatal("expected error from failing CSV writer")
	}
	if _, err := automi.FromCSV(strings.NewReader("a,b\n\"unterminated")).Collect(t.Context()); err == nil {
		t.Fatal("expected malformed CSV parse error")
	}
}

func TestFromLines(t *testing.T) {
	got, err := automi.FromLines(strings.NewReader("alpha\nbeta\ngamma\n")).Collect(t.Context())
	if err != nil {
		t.Fatalf("FromLines() err = %v", err)
	}
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(got, want) {
		t.Fatalf("got = %v, want %v", got, want)
	}

	if _, err := automi.FromLines(nil).Collect(t.Context()); !errors.Is(err, automi.ErrNilReader) {
		t.Fatalf("FromLines(nil) err = %v, want ErrNilReader", err)
	}

	t.Run("MaxLineSize lifts default 64KiB cap and enforces smaller limits", func(t *testing.T) {
		longLine := strings.Repeat("a", 80*1024)
		got, err := automi.FromLines(strings.NewReader(longLine+"\nshort\n"), automi.MaxLineSize(128*1024)).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("FromLines(MaxLineSize(128KiB)) err = %v", err)
		}
		if len(got) != 2 || len(got[0]) != len(longLine) || got[1] != "short" {
			t.Fatalf("unexpected lines read: len=%d firstLen=%d", len(got), len(got[0]))
		}

		_, err = automi.FromLines(strings.NewReader(strings.Repeat("x", 20)+"\n"), automi.MaxLineSize(8)).
			Collect(t.Context())
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("FromLines(MaxLineSize(8)) err = %v, want bufio.ErrTooLong", err)
		}

		// Non-positive and nil options are ignored cleanly.
		got, err = automi.FromLines(strings.NewReader("ok\n"), nil, automi.MaxLineSize(0), automi.MaxLineSize(-5)).
			Collect(t.Context())
		if err != nil || !slices.Equal(got, []string{"ok"}) {
			t.Fatalf("ignored opts = (%v, %v), want ([ok], nil)", got, err)
		}
	})
}

func TestFromReaderAndToWriter(t *testing.T) {
	t.Run("emits isolated chunks compatible with ParMap and handles n > 0 with EOF", func(t *testing.T) {
		r := &errReader{
			chunks: [][]byte{[]byte("abc"), []byte("defg")},
			err:    io.EOF,
		}
		got, err := automi.FromReader(r, automi.ChunkSize(8)).
			ParMap(func(_ context.Context, chunk []byte) (string, error) {
				return strings.ToUpper(string(chunk)), nil
			}, automi.Workers(2), automi.Ordered()).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("Collect() err = %v", err)
		}
		if want := []string{"ABC", "DEFG"}; !slices.Equal(got, want) {
			t.Fatalf("got = %v, want %v", got, want)
		}
	})

	t.Run("writes string and byte slices to io.Writer", func(t *testing.T) {
		var buf bytes.Buffer
		err := automi.FromSlice([]string{"hello ", "world"}).
			Into(t.Context(), automi.ToWriter[string](&buf))
		if err != nil {
			t.Fatalf("ToWriter(string) err = %v", err)
		}
		if buf.String() != "hello world" {
			t.Fatalf("buf = %q, want %q", buf.String(), "hello world")
		}

		if err := automi.FromSlice([][]byte{[]byte("x")}).Into(t.Context(), automi.ToWriter[[]byte](nil)); !errors.Is(err, automi.ErrNilWriter) {
			t.Fatalf("ToWriter(nil) err = %v, want ErrNilWriter", err)
		}
		if _, err := automi.FromReader(nil, automi.ChunkSize(16)).Collect(t.Context()); !errors.Is(err, automi.ErrNilReader) {
			t.Fatalf("FromReader(nil) err = %v, want ErrNilReader", err)
		}

		// Default chunk size and ignored non-positive/nil options.
		big := bytes.Repeat([]byte("a"), 32*1024+10)
		chunks, err := automi.FromReader(bytes.NewReader(big), nil, automi.ChunkSize(0), automi.ChunkSize(-4)).
			Collect(t.Context())
		if err != nil {
			t.Fatalf("FromReader(default) err = %v", err)
		}
		if len(chunks) != 2 || len(chunks[0]) != 32*1024 || len(chunks[1]) != 10 {
			t.Fatalf("default chunks = (%d, sizes=%v), want (2, [32768 10])", len(chunks), []int{len(chunks[0]), len(chunks[1])})
		}
	})
}

func TestEndToEndConcurrentPipeline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		csvData := "id,val\n1,10\n2,bad\n3,30\n4,5\n5,50\n"

		type record struct {
			id  string
			val int
		}

		var (
			mu       sync.Mutex
			dlq      []string
			attempts = make(map[string]int)
		)

		pol := automi.NewPolicy().
			Retry(2, 5*time.Millisecond).
			CircuitBreaker(5, time.Second)

		rows := automi.FromCSV(strings.NewReader(csvData), automi.SkipHeader()).
			ParMap(func(_ context.Context, row []string) (record, error) {
				mu.Lock()
				attempts[row[0]]++
				tryCount := attempts[row[0]]
				mu.Unlock()

				// Simulate a single transient error on id=3 recovered by Retry.
				if row[0] == "3" && tryCount == 1 {
					return record{}, errors.New("transient lookup error")
				}
				v, err := strconv.Atoi(row[1])
				if err != nil {
					mu.Lock()
					dlq = append(dlq, row[0])
					mu.Unlock()
					return record{}, automi.ErrSkip
				}
				return record{id: row[0], val: v}, nil
			}, automi.Workers(3), automi.Ordered(), pol).
			Filter(func(r record) bool { return r.val >= 10 }).
			RateLimit(100, automi.Burst(10))

		var batches [][]record
		err := automi.Batch(rows, automi.MaxSize(2), automi.MaxWait(50*time.Millisecond)).
			Into(t.Context(), automi.ToFunc(func(_ context.Context, b []record) error {
				batches = append(batches, b)
				return nil
			}))
		if err != nil {
			t.Fatalf("pipeline err = %v", err)
		}

		if len(dlq) != 1 || dlq[0] != "2" {
			t.Fatalf("dlq = %v, want [2]", dlq)
		}
		if len(batches) != 2 ||
			!slices.Equal(batches[0], []record{{id: "1", val: 10}, {id: "3", val: 30}}) ||
			!slices.Equal(batches[1], []record{{id: "5", val: 50}}) {
			t.Fatalf("batches = %+v", batches)
		}
	})
}
