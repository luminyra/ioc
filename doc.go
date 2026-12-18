// Package ioc is a type-safe dependency injection container for Go 1.27.
//
// # Resolving by type
//
// A service is addressed by its type through the generic methods of
// [Container]: [Container.Provide] registers a lazily built service,
// [Container.Supply] registers a ready value, and [Container.Resolve] returns
// it, building its dependencies first. A provider receives the Container to
// resolve its own dependencies:
//
//	c := ioc.New()
//	c.Supply(cfg)
//	c.Provide(func(c *ioc.Container) (*DB, error) {
//		return OpenDB(c.Need[*Config]())
//	})
//	db := c.MustResolve[*DB]()
//
// Inside a provider, [Container.Need] returns a dependency or, when it
// cannot be built, ends the provider with that error, so each dependency
// needs no error check. [Container.Resolve] returns the error instead.
//
// # Several services of one type
//
// A [Key] names a service and carries its type, so a named lookup always
// returns the type it was declared with:
//
//	var Replica = ioc.Key[*DB]("db.replica")
//
//	Replica.Provide(c, openReplica)
//	replica, err := Replica.Resolve(c)
//
// # Lifecycle
//
// Each service is a singleton within its Container and is built on first
// resolution. [Container.Close] closes the built services in reverse build
// order, through [Closer], a Shutdown(context.Context) error method such as
// [net/http.Server.Shutdown], or [io.Closer], so a service is closed before
// the services it depends on. It closes what providers built and values
// handed over with [Container.Adopt], but not values registered with
// [Container.Supply], which stay with their creator. [Container.Check]
// checks the services that implement [Checker], supplied ones included,
// concurrently and returns their joined failures. A service registered under several
// keys is closed and checked once. [FinalClose] makes Close final.
//
// # Concurrency
//
// A Container is safe for concurrent use, and concurrent resolutions of a
// service build it once. A dependency cycle is reported with [ErrCycle], both
// when a resolution chain revisits a service and when chains resolving
// concurrently would wait for each other's services: a chain checks for such
// a cycle before it waits, instead of deadlocking. A provider may resolve its
// dependencies on several goroutines with the Container it received, as long
// as they finish before the provider returns.
//
// The package is inspired by samber/do and uber-go/dig.
package ioc
