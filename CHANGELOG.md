# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.4.2] - 2026-12-29

Released as `v0.4.2`.

### Dependencies

- [`ioc`](https://github.com/luminyra/ioc/compare/v0.4.1...v0.4.2) updates its Go module dependencies, including `conc v0.6.0`.

## [0.4.1] - 2026-12-23

Released as `v0.4.1`.

### Fixed

- Resolving a value registered with `Adopt` after `Close` fails with `ErrClosed`. Before, the container returned the closed value, and the next `Close` closed it again. Supplied values are still returned and provided services are still built again.

### Changed

- The documentation of `Close` says that a call made while another is running returns at once.

## [0.4.0] - 2026-12-20

Released as `v0.4.0`.

### Added

- `LateCloseErrors` option: receives the error of closing a service whose build finished after a final `Close`, which was previously dropped without a trace.

## [0.3.1] - 2026-12-18

Released as `v0.3.1`.

### Changed

- A panicking `Close` or `Check` is now reported as a `*conc.Panic` from `github.com/luminyra/conc` v0.5.0, which keeps the panic value and stack and unwraps a panicked error. Its text changes from `panic: <value>` to `conc: task panicked: <value>`, as in `ioc: close "db": conc: task panicked: boom`. Use `errors.AsType[*conc.Panic]` or `errors.As` to recognize it.
- `Container.Close` reports `context.Cause(ctx)` instead of `ctx.Err()` for a service that has not finished closing when `ctx` ends; they differ only for a context canceled with a cause. A close that calls `runtime.Goexit` is reported as `conc.ErrGoexit` instead of keeping `Close` waiting until `ctx` ends.

## [0.3.0] - 2026-12-18

Released as `v0.3.0`.

### Changed

- **Breaking:** `Container.Check` returns one `error` instead of a `map[string]error`: it runs the checks concurrently and joins the failures, each wrapped as `ioc: check "<name>": ...`, and returns `nil` when every check passes. A `Container` is therefore itself a `Checker`. Use `errors.Is` or `errors.As` on the result to find a particular failure.
- Cycle detection follows the chain of builds carried by the `Container` a provider receives, without reading goroutine IDs. Only a resolution through a root `Container` that has to wait or build looks up the build running on its goroutine, so that a cycle through a captured root `Container` still returns `ErrCycle`. Such a resolution now also joins that build's chain, so its waits take part in the cross-goroutine cycle check, and the error names the whole route, such as `a -> b -> a`.

### Removed

- **Breaking:** `Container.Probe`. Use `Container.Check`, which now has the same behavior, as in `app.Check("ioc", c.Check)`.

## [0.2.0] - 2026-12-14

Released as `v0.2.0`.

### Added

- `Container.Need` and `Key.Need` take a dependency inside a provider without an error check: when the dependency fails to build, the provider stops and fails with that error.
- The README explains what to register and what to build inside a provider.
- `Container.Adopt` and `Key.Adopt` register a ready value and hand it to the container, which closes it on `Close`.
- `FinalClose`, an option for `New`, makes `Close` final: later resolutions fail with the new `ErrClosed`, and a build still running when `Close` began is closed when it finishes. `New` now takes options; `ioc.New()` is unchanged.
- `Container.Probe` runs the checks of the built services concurrently and joins the failures, each wrapped as `ioc: check "<name>": ...`, so it can be registered as one readiness check, as in `app.Check("ioc", c.Probe)`.

### Changed

- **Breaking:** `Close` no longer closes values registered with `Supply`: whoever creates a value closes it. Register a value with `Adopt` to have the container close it as before. A service that a provider returns but that was also supplied, such as an interface alias of a supplied pool, is not closed either. `Check` and `Probe` still check supplied values.
- **Breaking:** a default key identifies its service by type, not by the type's name, so types of the same name from different packages, such as `*text/template.Template` and `*html/template.Template`, are different services instead of colliding. Names shown by `Registered`, `Built`, `Check`, `Probe`, `Close` and errors stay as before, such as `"*sql.DB"`, except that two types sharing a name are both shown with their import paths. A `Key[T]` named after `T` is the default key of `T`, as before; a `Key` of another type with that name is no longer the same service.
- Resolving a named `Key` takes a few nanoseconds more, since it compares the name with the name of its type.
- `Close` waits for each service only until its context ends. A service whose close is still running then fails with the context's error, and the remaining services are still asked to close instead of waiting behind it. A panicking close or `Check` is reported as that service's error instead of crashing the caller and skipping the other services.

### Fixed

- A service registered under several keys, such as a pool also provided as the interface its users resolve, is closed and checked once instead of once per key. It closes in the place of its first build. Pointers to zero-size values are still closed per key, since distinct ones may share an address.
- A dependency cycle through a provider that resolves with a captured root `Container` instead of the one it received returns `ErrCycle` instead of deadlocking.
- A type mismatch between two types whose names are equal but whose packages differ names both types with their import paths.

## [0.1.2] - 2026-12-09

### Changed

- Use `coll` and `fp` internally. The public API and behavior are unchanged.

## [0.1.1] - 2026-12-01

### Fixed

- A provider that resolves its dependencies on several goroutines with the `Container` it received no longer gets a false `ErrCycle` when one goroutine waits for a service another one is building. A real cycle across those goroutines is still reported.

## [0.1.0] - 2026-11-26

### Added

- Dependency injection container with generic `Provide`, `Supply` and `Resolve` methods, typed `Key[T]` names, health checks and ordered shutdown.
- Dependency cycles across concurrent resolutions, such as one goroutine resolving `a -> b` while another resolves `b -> a`, are reported with `ErrCycle` instead of deadlocking.
- Benchmarks (`make bench`).
- A Makefile with the development tasks (`make help`).
- Requires Go 1.27 or later.
