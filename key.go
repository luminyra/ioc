package ioc

import (
	"fmt"
	"reflect"

	"github.com/luminyra/fp"
)

// Key identifies a service of type T by name. Use it to register several
// services of the same type:
//
//	var Replica = ioc.Key[*sql.DB]("db.replica")
//
// Container's generic methods use the default key of T, DefaultKey[T]().
type Key[T any] string

// DefaultKey returns the key that Container's generic methods use for T,
// named after the type, such as "*sql.DB". A default key identifies its
// service by the type itself, so types of the same name from different
// packages, such as *text/template.Template and *html/template.Template, are
// different services; a Key[T] whose name is the name of T is the default
// key of T.
func DefaultKey[T any]() Key[T] {
	return Key[T](reflect.TypeFor[T]().String())
}

// id returns the registration k names: the type T when k is its default key.
func (k Key[T]) id() id {
	if t := reflect.TypeFor[T](); string(k) == t.String() {
		return id{typ: t}
	}
	return id{name: string(k)}
}

func typeID[T any]() id { return id{typ: reflect.TypeFor[T]()} }

func provide[T any](c *Container, k id, build func(*Container) (T, error)) {
	c.reg.add(&service{id: k, owned: true, build: func(c *Container) (any, error) { return build(c) }})
}

func supply[T any](c *Container, k id, value T, owned bool) {
	s := &service{
		id:    k,
		owned: owned,
		// Close has reset the service by the time this runs. A supplied
		// value is still good; an adopted one has been closed.
		build: func(*Container) (any, error) {
			if owned {
				return nil, fmt.Errorf("%w: %q was adopted and is closed", ErrClosed, k.plain())
			}
			return value, nil
		},
		value: fp.Some[any](value),
	}
	c.reg.add(s)
	c.reg.mu.Lock()
	c.reg.order = append(c.reg.order, s)
	c.reg.mu.Unlock()
}

func resolve[T any](c *Container, k id) (T, error) {
	var zero T
	v, err := c.resolve(k)
	if err != nil {
		return zero, err
	}
	if v == nil {
		return zero, nil
	}
	typed, ok := v.(T)
	if !ok {
		got, want := reflect.TypeOf(v), reflect.TypeFor[T]()
		if got.String() == want.String() {
			// Types from different packages can share a name.
			return zero, fmt.Errorf("%w: service %q is %s, not %s", ErrTypeMismatch, k.plain(), qualified(got), qualified(want))
		}
		return zero, fmt.Errorf("%w: service %q is %T, not %s", ErrTypeMismatch, k.plain(), v, want)
	}
	return typed, nil
}

// Provide registers build as the provider of the service under k. The service
// is built on first resolution and then reused, and Close closes it. A build
// error is returned to the caller, and build runs again on the next
// resolution. Provide panics when k is already registered.
func (k Key[T]) Provide(c *Container, build func(*Container) (T, error)) {
	provide(c, k.id(), build)
}

// Supply registers value as the already built service under k. The value
// stays the caller's: Close does not close it, although Check
// still checks it. Use Adopt to hand it to the Container. Supply panics when
// k is already registered.
func (k Key[T]) Supply(c *Container, value T) {
	supply(c, k.id(), value, false)
}

// Adopt registers value as the already built service under k and hands it
// to the Container, which closes it on Close like a service it built. The
// Container cannot build it again, so resolving it after Close fails with
// ErrClosed. Adopt panics when k is already registered.
func (k Key[T]) Adopt(c *Container, value T) {
	supply(c, k.id(), value, true)
}

// Resolve returns the service under k, building it and its dependencies on
// first use. Errors wrap ErrNotFound, ErrCycle, ErrTypeMismatch, ErrClosed or
// the provider's error.
func (k Key[T]) Resolve(c *Container) (T, error) {
	return resolve[T](c, k.id())
}

// MustResolve is like Resolve but panics on error. Use it where a missing
// service is a programming error, such as in main.
func (k Key[T]) MustResolve(c *Container) T {
	v, err := k.Resolve(c)
	if err != nil {
		panic(err)
	}
	return v
}

// Need returns the service under k for the provider that received c, and
// ends that provider if it cannot. A provider that resolves its
// dependencies with Need needs no error check for each:
//
//	c.Provide(func(c *ioc.Container) (*OrderService, error) {
//		return NewOrderService(c.Need[*DB](), c.Need[*slog.Logger]()), nil
//	})
//
// When resolving fails, Need does not return: the provider stops, and its
// build fails with the error Resolve would have returned, just as if the
// provider had returned it. Deferred functions in the provider still run.
// Need stops the provider with a panic, so a provider that recovers panics
// itself must panic again with any value it does not handle; otherwise it
// swallows the failure and returns a service without the dependency.
//
// Call Need only on the provider's own goroutine, with the Container that
// provider received. Anywhere else, such as on a goroutine the provider
// started or on the root Container in main, Need behaves like MustResolve
// and panics with the error.
func (k Key[T]) Need(c *Container) T {
	v, err := k.Resolve(c)
	if err != nil {
		if c.frame == nil {
			panic(err)
		}
		panic(needFailure{c: c, err: err})
	}
	return v
}
