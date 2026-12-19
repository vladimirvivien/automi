# Installation

Automi requires **Go 1.27** or later. Concrete generic methods on `Stream[T]` (`Map[U]`, `Scan[U]`, `TryMap[U]`, `ParMap[U]`, `FlatMap[U]`, `TryFlatMap[U]`, `Through[U]`, `ErrorInto[E]`, `Reduce[U]`, `GroupBy[K]`) depend on Go 1.27 toolchain support.

## Add the Dependency

Verify your installed Go toolchain version first:

```sh
go version
# go version go1.27.0 ...
```

Install the root package in your Go module:

```sh
go get github.com/vladimirvivien/automi
```

Import the package in Go source files:

```go
import "github.com/vladimirvivien/automi"
```

## Module Footprint

All streaming primitives live in the single root package `github.com/vladimirvivien/automi`. The `go.mod` file declares zero third-party dependencies, so adding Automi brings no transitive packages or CGo requirements into your build.

Next: run your first pipeline in the [Quickstart](quickstart.md).
