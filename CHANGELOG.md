# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `Container.Need` and `Key.Need` take a dependency inside a provider without an error check: when the dependency fails to build, the provider stops and fails with that error.
- The README explains what to register and what to build inside a provider.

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
