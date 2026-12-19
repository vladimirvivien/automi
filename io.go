package automi

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"iter"
	"slices"
)

const defaultChunkSize = 32 * 1024

var (
	// ErrNilReader indicates a nil io.Reader was passed to an I/O source.
	ErrNilReader = errors.New("automi: nil reader")
	// ErrNilWriter indicates a nil io.Writer was passed to an I/O sink.
	ErrNilWriter = errors.New("automi: nil writer")
)

type csvConfig struct {
	comma      rune
	skipHeader bool
}

// CSVOption configures FromCSV and ToCSV formatting and parsing behavior.
type CSVOption func(*csvConfig)

// Comma sets the field delimiter rune for CSV reading or writing.
func Comma(r rune) CSVOption {
	return func(c *csvConfig) {
		if r > 0 {
			c.comma = r
		}
	}
}

// SkipHeader causes FromCSV to discard the first non-empty record before emitting rows.
func SkipHeader() CSVOption {
	return func(c *csvConfig) {
		c.skipHeader = true
	}
}

// FromCSV streams CSV rows from r as []string slices.
func FromCSV(r io.Reader, opts ...CSVOption) Stream[[]string] {
	if r == nil {
		return errStream[[]string](ErrNilReader)
	}
	var cfg csvConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	return Stream[[]string]{seq: func(ctx context.Context) iter.Seq2[[]string, error] {
		return func(yield func([]string, error) bool) {
			cr := csv.NewReader(r)
			if cfg.comma > 0 {
				cr.Comma = cfg.comma
			}

			if cfg.skipHeader {
				if cerr := ctx.Err(); cerr != nil {
					yield(nil, cerr)
					return
				}
				if _, err := cr.Read(); err != nil {
					if errors.Is(err, io.EOF) {
						return
					}
					yield(nil, err)
					return
				}
			}

			for {
				if cerr := ctx.Err(); cerr != nil {
					yield(nil, cerr)
					return
				}
				rec, err := cr.Read()
				if err != nil {
					if errors.Is(err, io.EOF) {
						return
					}
					var parseErr *csv.ParseError
					if errors.As(err, &parseErr) {
						err = resolveErr(ctx, err)
						if errors.Is(err, ErrSkip) {
							continue
						}
						if errors.Is(err, ErrStop) {
							return
						}
					}
					yield(nil, err)
					return
				}
				if !yield(rec, nil) {
					return
				}
			}
		}
	}}
}

type linesConfig struct {
	maxLineSize int
}

// LinesOption configures FromLines scanning behavior.
type LinesOption func(*linesConfig)

// MaxLineSize sets the maximum line length in bytes accepted by FromLines.
// Values <= 0 are ignored, preserving bufio.Scanner's default limit.
func MaxLineSize(n int) LinesOption {
	return func(c *linesConfig) {
		if n > 0 {
			c.maxLineSize = n
		}
	}
}

// FromLines streams text lines from r using bufio.Scanner.
func FromLines(r io.Reader, opts ...LinesOption) Stream[string] {
	if r == nil {
		return errStream[string](ErrNilReader)
	}
	var cfg linesConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return Stream[string]{seq: func(ctx context.Context) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			sc := bufio.NewScanner(r)
			if cfg.maxLineSize > 0 {
				sc.Buffer(make([]byte, min(4096, cfg.maxLineSize)), cfg.maxLineSize)
			}
			for sc.Scan() {
				if cerr := ctx.Err(); cerr != nil {
					yield("", cerr)
					return
				}
				if !yield(sc.Text(), nil) {
					return
				}
			}
			if err := sc.Err(); err != nil {
				yield("", err)
			}
		}
	}}
}

type readerConfig struct {
	chunkSize int
}

// ReaderOption configures FromReader chunking behavior.
type ReaderOption func(*readerConfig)

// ChunkSize sets the maximum chunk size in bytes read by FromReader.
// Values <= 0 are ignored, preserving the 32 KiB default.
func ChunkSize(n int) ReaderOption {
	return func(c *readerConfig) {
		if n > 0 {
			c.chunkSize = n
		}
	}
}

// FromReader streams chunks read from r as fresh []byte slices up to the configured chunk size.
// Defaults to 32 KiB chunks when ChunkSize is omitted or <= 0.
func FromReader(r io.Reader, opts ...ReaderOption) Stream[[]byte] {
	if r == nil {
		return errStream[[]byte](ErrNilReader)
	}
	cfg := readerConfig{chunkSize: defaultChunkSize}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	chunkSize := cfg.chunkSize
	return Stream[[]byte]{seq: func(ctx context.Context) iter.Seq2[[]byte, error] {
		return func(yield func([]byte, error) bool) {
			buf := make([]byte, chunkSize)
			for {
				if cerr := ctx.Err(); cerr != nil {
					yield(nil, cerr)
					return
				}
				n, err := r.Read(buf)
				if n > 0 {
					if !yield(slices.Clone(buf[:n]), nil) {
						return
					}
				}
				if err != nil {
					if errors.Is(err, io.EOF) {
						return
					}
					yield(nil, err)
					return
				}
			}
		}
	}}
}

// ToCSV returns a Sink that writes []string rows to w as CSV and flushes on completion.
func ToCSV(w io.Writer, opts ...CSVOption) Sink[[]string] {
	var cfg csvConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return SinkFunc[[]string](func(_ context.Context, seq iter.Seq2[[]string, error]) error {
		if w == nil {
			return ErrNilWriter
		}
		cw := csv.NewWriter(w)
		if cfg.comma > 0 {
			cw.Comma = cfg.comma
		}

		for row, err := range seq {
			if err != nil {
				cw.Flush()
				return err
			}
			if werr := cw.Write(row); werr != nil {
				cw.Flush()
				return werr
			}
		}
		cw.Flush()
		return cw.Error()
	})
}

// ToWriter returns a Sink that writes []byte or string items directly to w.
func ToWriter[T ~[]byte | ~string](w io.Writer) Sink[T] {
	return SinkFunc[T](func(_ context.Context, seq iter.Seq2[T, error]) error {
		if w == nil {
			return ErrNilWriter
		}
		for v, err := range seq {
			if err != nil {
				return err
			}
			var werr error
			switch x := any(v).(type) {
			case string:
				_, werr = io.WriteString(w, x)
			case []byte:
				_, werr = w.Write(x)
			default:
				_, werr = w.Write([]byte(v))
			}
			if werr != nil {
				return werr
			}
		}
		return nil
	})
}
