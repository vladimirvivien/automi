# API Reference

All exported symbols belong to `package automi` (`import "github.com/vladimirvivien/automi"`).

## Core Types

```go
type Stream[T any] struct { /* unexported fields */ }

type Source[T any] interface {
	Stream(context.Context) iter.Seq2[T, error]
}

type Sink[T any] interface {
	Consume(context.Context, iter.Seq2[T, error]) error
}

type SinkFunc[T any] func(context.Context, iter.Seq2[T, error]) error
func (f SinkFunc[T]) Consume(ctx context.Context, seq iter.Seq2[T, error]) error

type Pair[A, B any] struct {
	First  A
	Second B
}

type Policy struct { /* unexported fields */ }

type Routes[T any] struct { /* unexported fields */ }
```

---

## Sentinel Variables

```go
var (
	ErrSkip           = errors.New("automi: skip item")
	ErrStop           = errors.New("automi: stop stream")
	ErrNilSource      = errors.New("automi: nil source")
	ErrNilSink        = errors.New("automi: nil sink")
	ErrNilFunc        = errors.New("automi: nil function")
	ErrNilReader      = errors.New("automi: nil reader")
	ErrNilWriter      = errors.New("automi: nil writer")
	ErrCircuitOpen    = errors.New("automi: circuit breaker open")
	ErrInvalidRate    = errors.New("automi: rate limit must be positive")
	ErrUnknownRoute   = errors.New("automi: unknown route")
	ErrDuplicateRoute = errors.New("automi: duplicate route")
)
```

---

## Sources

```go
func From[T any](src Source[T]) Stream[T]
func FromSlice[T any](xs []T) Stream[T]
func FromChan[T any](ch <-chan T) Stream[T]
func FromSeq[T any](seq iter.Seq[T]) Stream[T]
func FromSeq2[T any](seq iter.Seq2[T, error]) Stream[T]
func FromFunc[T any](next func(context.Context) (T, error), opts ...FuncOption) Stream[T]
func FromCSV(r io.Reader, opts ...CSVOption) Stream[[]string]
func FromLines(r io.Reader, opts ...LinesOption) Stream[string]
func FromReader(r io.Reader, opts ...ReaderOption) Stream[[]byte]
```

---

## Stream Methods

### Synchronous Stages

```go
func (s Stream[T]) Filter(pred func(T) bool) Stream[T]
func (s Stream[T]) Take(n int) Stream[T]
func (s Stream[T]) TakeWhile(pred func(T) bool) Stream[T]
func (s Stream[T]) Drop(n int) Stream[T]
func (s Stream[T]) DropWhile(pred func(T) bool) Stream[T]
func (s Stream[T]) Dedup(eq func(a, b T) bool) Stream[T]
func (s Stream[T]) Tap(fn func(T)) Stream[T]
func (s Stream[T]) Each(fn func(context.Context, T) error, opts ...EachOption) Stream[T]
func (s Stream[T]) Map[U any](fn func(T) U) Stream[U]
func (s Stream[T]) Scan[U any](init U, fn func(U, T) U) Stream[U]
func (s Stream[T]) TryMap[U any](fn func(context.Context, T) (U, error), opts ...TryOption) Stream[U]
func (s Stream[T]) FlatMap[U any](fn func(T) iter.Seq[U]) Stream[U]
func (s Stream[T]) TryFlatMap[U any](fn func(context.Context, T) iter.Seq2[U, error]) Stream[U]
func (s Stream[T]) Through[U any](stage func(Stream[T]) Stream[U]) Stream[U]
```

### Concurrency & Flow Control Methods

```go
func (s Stream[T]) ParMap[U any](fn func(context.Context, T) (U, error), opts ...ParOption) Stream[U]
func (s Stream[T]) ParEach(fn func(context.Context, T) error, opts ...ParOption) Stream[T]
func (s Stream[T]) Buffer(size int, opts ...BufferOption) Stream[T]
func (s Stream[T]) BufferDrop(size int, onDrop func(T), opts ...BufferOption) Stream[T]
func (s Stream[T]) RateLimit(perSec float64, opts ...RateOption) Stream[T]
func (s Stream[T]) Debounce(d time.Duration) Stream[T]
func (s Stream[T]) Sample(d time.Duration) Stream[T]
```

### Error Routing Methods

```go
func (s Stream[T]) ErrorInto[E error](sink Sink[E]) Stream[T]
```

### Terminal Methods

```go
func (s Stream[T]) All(ctx context.Context) iter.Seq2[T, error]
func (s Stream[T]) Into(ctx context.Context, sink Sink[T]) error
func (s Stream[T]) Collect(ctx context.Context) ([]T, error)
func (s Stream[T]) First(ctx context.Context) (T, bool, error)
func (s Stream[T]) Count(ctx context.Context) (int, error)
func (s Stream[T]) Reduce[U any](ctx context.Context, init U, fn func(U, T) U) (U, error)
func (s Stream[T]) GroupBy[K comparable](ctx context.Context, keyFn func(T) K) (map[K][]T, error)
```

---

## Policy Constructors & Methods

```go
func NewPolicy() Policy
func (p Policy) Timeout(d time.Duration) Policy
func (p Policy) Retry(attempts int, initialBackoff time.Duration, opts ...RetryOption) Policy
func (p Policy) CircuitBreaker(threshold int, resetAfter time.Duration) Policy
func (p Policy) Do(ctx context.Context, fn func(context.Context) error) error
```

`Policy` implements `FuncOption`, `TryOption`, `EachOption`, and `ParOption`.

---

## Package-Level Combinators

```go
func Batch[T any](s Stream[T], opts ...BatchOption) Stream[[]T]
func Concat[T any](streams ...Stream[T]) Stream[T]
func Merge[T any](streams ...Stream[T]) Stream[T]
func Zip[A, B any](a Stream[A], b Stream[B]) Stream[Pair[A, B]]
```

---

## Sinks & Routing

```go
func Discard[T any]() Sink[T]
func ToSlice[T any](dst *[]T) Sink[T]
func ToChan[T any](ch chan<- T, opts ...ChanOption) Sink[T]
func ToFunc[T any](fn func(context.Context, T) error, opts ...FuncOption) Sink[T]
func ToWriter[T ~[]byte | ~string](w io.Writer) Sink[T]
func ToCSV(w io.Writer, opts ...CSVOption) Sink[[]string]

func SinkStream[T any](fn func(context.Context, Stream[T]) error) Sink[T]
func SinkIsolate[T any](sink Sink[T], onErr func(error)) Sink[T]
func SinkRoute[T any](opts ...RouteOption[T]) Sink[T]

func (r Routes[T]) Has(key string) bool
func (r Routes[T]) Send(key string, item T) error
func (r Routes[T]) SendAll(item T) error
```

---

## Option Types & Constructors

```go
type FuncOption interface { /* unexported methods */ }   // implemented by Policy
type TryOption interface { /* unexported methods */ }    // implemented by Policy
type EachOption interface { /* unexported methods */ }   // implemented by Policy

type ParOption interface { /* unexported methods */ }    // implemented by Policy and below
func Workers(n int) ParOption
func Ordered() ParOption
func BufferSize(n int) ParOption

type RouteOption[T any] func(*routeConfig[T])
func Route[T any](key string, sink Sink[T]) RouteOption[T]
func Fallback[T any](sink Sink[T]) RouteOption[T]
func Router[T any](fn func(context.Context, Routes[T], T) error) RouteOption[T]

type BatchOption func(*batchConfig)
func MaxSize(n int) BatchOption
func MaxWait(d time.Duration) BatchOption

type BufferOption func(*bufferConfig)
func Block() BufferOption
func DropOldest() BufferOption
func DropNewest() BufferOption

type RateOption func(*rateConfig)
func Burst(n int) RateOption

type RetryOption func(*retryConfig)
func Multiplier(m float64) RetryOption
func MaxDelay(d time.Duration) RetryOption
func Jitter(fraction float64) RetryOption
func RetryIf(pred func(error) bool) RetryOption

type ChanOption func(*chanConfig)
func CloseOnDone() ChanOption

type CSVOption func(*csvConfig)
func Comma(r rune) CSVOption
func SkipHeader() CSVOption

type LinesOption func(*linesConfig)
func MaxLineSize(n int) LinesOption

type ReaderOption func(*readerConfig)
func ChunkSize(n int) ReaderOption
```
