<img align="right" src="https://images.luminyra.dev/luminyra/github/ioc/logo-v5.webp" alt="Two wooden pieces with matching dovetail joints." width="96" height="96">

# ioc

[![Go Reference](https://pkg.go.dev/badge/github.com/luminyra/ioc.svg)](https://pkg.go.dev/github.com/luminyra/ioc)
[![CI](https://github.com/luminyra/ioc/actions/workflows/ci.yml/badge.svg)](https://github.com/luminyra/ioc/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/luminyra/ioc)](https://goreportcard.com/report/github.com/luminyra/ioc)
[![Go 1.27+](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/doc/devel/release)

ioc assembles your application for you. You tell it how to build each part, such as the config, the database pool, the repositories and the HTTP server, and it builds them in the right order, only when they are needed, and shuts them down in reverse order when the program exits.

Parts are looked up by their Go type, `c.Resolve[*sql.DB]()`, so asking for something that does not fit is a compile error rather than a runtime surprise.

- **Resolve by type.** Go 1.27 generic methods on the container; no reflection-based injection, no struct tags, no string lookups.
- **Typed keys for named parts.** `ioc.Key[*sql.DB]("orders.replica")` names one of several values of the same type and still returns that type.
- **Ordered startup and shutdown.** Services are built lazily on first use and closed in reverse build order through `Close`, `Shutdown(ctx)` or `io.Closer`.
- **Safe by default.** Concurrent requests build a service once, and dependency cycles are reported with the full path instead of deadlocking.
- **Fast lookups.** Resolving a built service takes about 14 ns and does not allocate.

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/ioc/cover.webp" alt="An amber joint and a blue block hover above matching sockets." width="640">
</p>

## Contents

- [When to use it](#when-to-use-it) · [Install](#install) · [Getting started](#getting-started)
- [Common tasks](#common-tasks) · [How it works](#how-it-works) · [Performance](#performance) · [API at a glance](#api-at-a-glance)

## When to use it

ioc pays off in services with many parts and a real lifecycle: connection pools, clients, background workers and servers that must start in dependency order and close cleanly.

For a small program, wiring constructors by hand in `main` is simpler and perfectly idiomatic; keep doing that until the wiring becomes a chore. If you prefer all wiring checked and generated at compile time, consider [google/wire](https://github.com/google/wire).

## Install

```sh
go get github.com/luminyra/ioc
```

ioc requires Go 1.27 or later and depends only on the standard library and the Luminyra foundation libraries `coll` and `fp`.

## Getting started

Copy the program into `main.go` and run it with `go run .`:

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/luminyra/ioc"
)

type Config struct{ DSN string }

type DB struct{ dsn string }

// Close is called by the container when it shuts down.
func (db *DB) Close() error {
	fmt.Println("closing database")
	return nil
}

type OrderService struct{ db *DB }

func newDB(c *ioc.Container) (*DB, error) {
	cfg := c.Need[*Config]()
	fmt.Println("connecting to", cfg.DSN)
	return &DB{dsn: cfg.DSN}, nil
}

func newOrderService(c *ioc.Container) (*OrderService, error) {
	return &OrderService{db: c.Need[*DB]()}, nil
}

func main() {
	c := ioc.New()
	c.Supply(&Config{DSN: "postgres://localhost/orders"}) // a ready value
	c.Provide(newDB)                                    // built on first use
	c.Provide(newOrderService)

	// Asking for the service builds it and everything it depends on.
	orders := c.MustResolve[*OrderService]()
	fmt.Println("order service ready:", orders.db != nil)

	// Close shuts services down in reverse build order.
	if err := c.Close(context.Background()); err != nil {
		log.Fatal(err)
	}
}
```

```text
connecting to postgres://localhost/orders
order service ready: true
closing database
```

A provider is an ordinary function `func(*ioc.Container) (T, error)`: it takes what it needs from the container it receives and returns the service. `Provide` infers the service type from that return type. `c.Need[T]()` returns a dependency; if it cannot be built, the provider stops there and fails with that error, so a provider needs no error check per dependency.

<p align="center">
  <a href="https://images.luminyra.dev/luminyra/github/ioc/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/ioc/demo.webp" alt="The first lookup builds the database and service. The second reuses the service instance, and closing the container closes the database." width="760"></a>
</p>

## Common tasks

### Register values and providers

```go
c.Supply(cfg)            // a value you already have, and keep: Close leaves it alone
c.Adopt(pool)            // a value you hand over: Close closes it
c.Provide(newDB)         // func(*ioc.Container) (*DB, error), built on first Resolve; Close closes it
c.Provide(newHTTPServer) // dependencies are resolved inside the provider
```

Whoever creates a value closes it. The container closes what its providers build and what you `Adopt`; a value you `Supply` stays yours, so close it yourself, after the container. An adopted value cannot be built again, so once `Close` has closed it, resolving it fails with `ioc.ErrClosed`. `Check` checks supplied values all the same.

Registering the same type twice panics, because it is always a wiring mistake.

### Resolve services

```go
server, err := c.Resolve[*http.Server]() // returns an error if anything fails to build
logger := c.MustResolve[*slog.Logger]()  // panics instead; fine in main
```

Each service is built once per container and reused afterwards. If a provider returns an error, nothing is cached and the next `Resolve` tries again.

### Take dependencies in a provider

```go
c.Provide(func(c *ioc.Container) (*OrderService, error) {
	return NewOrderService(c.Need[*DB](), c.Need[*slog.Logger](), c.Need[Clock]()), nil
})
```

`Need` is `Resolve` for providers. When a dependency fails to build, `Need` does not return: the provider stops, its deferred functions run, and its build fails with the same error `Resolve` would have given, such as `ioc: build "*OrderService": ioc: build "*DB": connection refused`. Use `Resolve` instead where a provider can do without a dependency. Call `Need` only on the provider's own goroutine; elsewhere it panics like `MustResolve`. `Need` stops the provider with a panic, so a provider with its own deferred `recover` must panic again with any value it does not handle, or it swallows the failure.

In short: `Need` in providers, `Resolve` where the caller handles the error, and `MustResolve` in `main`, where a missing service should stop the program.

### Decide what to register

Register the parts that are shared or have a lifecycle: the config, the logger, pools and clients, servers, and the services that several others use. Build the small parts that one provider alone needs, such as a repository over the database, right inside that provider:

```go
c.Provide(func(c *ioc.Container) (*OrderService, error) {
	db := c.Need[*sql.DB]()
	return NewOrderService(NewOrderRepository(db), NewCustomerRepository(db)), nil
})
```

Fewer registrations keep the wiring short and readable. Register a part as soon as a second provider needs it, or when a test wants to replace it.

### Register several services of the same type

```go
var (
	Primary = ioc.Key[*sql.DB]("orders.primary")
	Replica = ioc.Key[*sql.DB]("orders.replica")
)

Primary.Provide(c, openPrimary)
Replica.Provide(c, openReplica)

replica, err := Replica.Resolve(c) // a *sql.DB, no type assertion
```

### Shut down cleanly

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
if err := c.Close(ctx); err != nil {
	log.Printf("shutdown: %v", err) // every service is still attempted; errors are joined
}
```

A service is closed if it has `Close(ctx) error` (`ioc.Closer`), `Shutdown(ctx) error` like `*http.Server`, or `Close() error` (`io.Closer`). After `Close`, services are rebuilt on the next `Resolve`, except the ones you adopted, which stay closed. Create the container with `ioc.New(ioc.FinalClose())` to make `Close` final instead: every later resolution fails with `ioc.ErrClosed`, so a request handler still running after shutdown cannot open a pool nobody will close. A build that was still running when that `Close` began is closed as soon as it finishes; pass `ioc.LateCloseErrors(func(error))` to receive the error of that close, which no `Close` call can return.

A service registered under several keys, such as a pool that is also provided as the interface its users resolve, is closed once, in the place of its first build, and not at all if it was supplied. A panicking close is reported as that service's error, a `*conc.Panic` with the panic value and stack, and the others are still closed. `Close` waits for each service until `ctx` ends; after that it reports `context.Cause(ctx)`, such as `context.DeadlineExceeded`, for every service that has not finished closing, still asks the remaining ones to close, and returns without waiting for them.

### Report health

`Check` runs the checks of the services that implement `ioc.Checker` concurrently and joins the failures, each naming its service, so a container plugs straight into a readiness check such as [srv](https://pkg.go.dev/github.com/luminyra/srv)'s:

```go
app.Check("ioc", c.Check) // "ioc: check \"*sql.DB\": connection refused"
```

It returns `nil` when every check passes, checks a service registered under several keys once, and reports a panicking `Check` as a failure. A `Container` is itself an `ioc.Checker`.

### Handle wiring errors

```go
_, err := c.Resolve[*OrderService]()
switch {
case errors.Is(err, ioc.ErrNotFound):     // nothing registered for a type or key
case errors.Is(err, ioc.ErrCycle):        // a service depends on itself, e.g. "a -> b -> a"
case errors.Is(err, ioc.ErrTypeMismatch): // a key was registered with another type
}
```

### Swap parts in tests

Build a fresh container in each test and supply fakes where production code provides real services:

```go
c := ioc.New()
c.Supply[OrderStore](fakeStore{}) // the interface your service resolves
c.Provide(newOrderService)
```

## How it works

- `Provide`, `Supply` and `Adopt` register under `DefaultKey[T]()`, which identifies the service by the type itself and is named after it, such as `"*sql.DB"`; a `Key[T]` registers under its own name, and one named after `T` is the default key. Lookups are by key, and the stored value of a named key is checked against `T`. Two types of the same name from different packages, such as `*text/template.Template` and `*html/template.Template`, are different services; `Registered`, `Built`, `Check` and errors then name both with their import paths.
- A provider receives a `*Container` that records the resolution path, which is how cycles are detected. Do not keep that value after the provider returns.
- A `Container` is safe for concurrent use; concurrent resolutions of the same service build it once. A cycle is reported with `ErrCycle` even when it spans several goroutines, such as one resolving `a` (which needs `b`) while another resolves `b` (which needs `a`): before a resolution waits for a service that another one is building, it checks that the other is not, directly or through others, waiting for it. A provider may resolve its dependencies in parallel with the `Container` it received, as long as those goroutines finish before it returns. The check runs only when a resolution has to wait, so resolving a built service stays at about 16 ns with no allocations.
- The `Container` a provider receives carries the chain of builds it runs in, and a resolution checks that chain before it waits, so a provider that needs, even from another goroutine, a service its own chain is building gets `ErrCycle`.
- A provider that resolves with another `Container` than the one it received, such as a root `Container` captured in a closure, still gets `ErrCycle` for a cycle through it instead of deadlocking: a root resolution that has to wait or build joins the chain of the build running on its goroutine. Prefer the `Container` the provider receives all the same; a captured root `Container` used on a goroutine the provider starts is not tied to the build.
- `Need` ends a provider by panicking with a value that only the build of that provider recovers, so it works however deeply providers nest, and any other panic passes through unchanged.
- `Registered` and `Built` list service names, which helps when debugging wiring.

## Performance

Measured with the benchmarks in this repository (`make bench`; Go 1.27.3, darwin/arm64, Apple M4, median of 6 runs). Run them on your hardware for numbers that matter to you.

| Operation | Time | Allocations |
| --- | --- | --- |
| `c.Resolve[*Config]()` on a built service | 16 ns | 0 |
| `key.Resolve(c)` on a built service | 19 ns | 0 |

Resolving is a map lookup under a lock, cheap enough to call per request. Resolving once at startup and passing the service along is still the clearest design.

## API at a glance

| Task | API |
| --- | --- |
| Create | `New`, `FinalClose`, `LateCloseErrors` |
| Register | `Container.Provide`, `Container.Supply`, `Container.Adopt`, `Key.Provide`, `Key.Supply`, `Key.Adopt` |
| Resolve | `Container.Resolve`, `Container.MustResolve`, `Key.Resolve`, `Key.MustResolve`, `DefaultKey` |
| Take dependencies in a provider | `Container.Need`, `Key.Need` |
| Lifecycle | `Container.Close`, `Container.Check`, `Closer`, `Checker` |
| Introspect | `Container.Registered`, `Container.Built` |
| Errors | `ErrNotFound`, `ErrCycle`, `ErrTypeMismatch` |

The full reference with runnable examples is on [pkg.go.dev](https://pkg.go.dev/github.com/luminyra/ioc). Run the [registration and lifecycle examples](example_test.go) from a checkout with `make examples`.

## Versioning

ioc follows [semantic versioning](https://semver.org). Until v1.0.0, a minor release may change the API; every change is listed in the [changelog](CHANGELOG.md). It supports the two most recent Go releases, starting with Go 1.27.

## Contributing

Questions, bug reports and pull requests are welcome. See the [contributing guide](https://github.com/luminyra/.github/blob/main/CONTRIBUTING.md), and report security issues as described in the [security policy](https://github.com/luminyra/.github/blob/main/SECURITY.md).

ioc was inspired by [samber/do](https://github.com/samber/do) and [uber-go/dig](https://github.com/uber-go/dig). It is released under the [MIT License](LICENSE).
