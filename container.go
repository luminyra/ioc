package ioc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/luminyra/coll"
	"github.com/luminyra/fp"
)

var (
	// ErrNotFound reports that no service is registered under a key.
	ErrNotFound = errors.New("ioc: service not found")

	// ErrCycle reports that building a service requires itself, on one
	// resolution chain or across chains resolving concurrently.
	ErrCycle = errors.New("ioc: dependency cycle")

	// ErrTypeMismatch reports that a service is not of the requested type.
	ErrTypeMismatch = errors.New("ioc: type mismatch")
)

// Checker is implemented by services that report their health on
// [Container.Check].
type Checker interface {
	Check(ctx context.Context) error
}

// Closer is implemented by services that release resources on
// [Container.Close]. Services with Shutdown([context.Context]) error, such as
// *[net/http.Server], or with [io.Closer]'s Close() error are closed as well.
type Closer interface {
	Close(ctx context.Context) error
}

type shutdowner interface {
	Shutdown(ctx context.Context) error
}

// Container holds services and builds them lazily. Create it with New. A
// provider receives a *Container to resolve its own dependencies; that value
// tracks the resolution path for cycle detection. The provider may use it
// from several goroutines, for example to resolve independent dependencies
// in parallel, but every such use must end before the provider returns.
type Container struct {
	reg   *registry
	path  []string // names being built on this resolution chain
	frame *frame   // the service this Container's provider builds, nil at the root
}

type registry struct {
	mu       sync.Mutex
	services map[string]*service
	order    []string // names in build completion order
}

type service struct {
	name  string
	mu    sync.Mutex // held while the service is checked or built
	build func(*Container) (any, error)
	value fp.Option[any]
	owner *frame // the build in progress, protected by registry.mu
}

// frame is one service being built: its provider and the goroutines that
// provider resolves with. A frame cannot finish before its descendants,
// which build the services it resolves, so a wait by any of them is a wait
// of the frame too. The registry uses these waits to refuse a wait that
// would close a cycle.
type frame struct {
	parent *frame
	waits  map[*service]int // services waited for in this frame or below it, protected by registry.mu
}

// contains reports whether f is d or one of its ancestors, so that d cannot
// finish before f does.
func (f *frame) contains(d *frame) bool {
	for ; d != nil; d = d.parent {
		if d == f {
			return true
		}
	}
	return false
}

// New returns an empty Container.
func New() *Container {
	return &Container{reg: &registry{services: make(map[string]*service)}}
}

// Provide registers build as the provider of the default service of type T.
// See [Key.Provide].
func (c *Container) Provide[T any](build func(*Container) (T, error)) {
	DefaultKey[T]().Provide(c, build)
}

// Supply registers value as the default service of type T. See [Key.Supply].
func (c *Container) Supply[T any](value T) {
	DefaultKey[T]().Supply(c, value)
}

// Resolve returns the default service of type T, as in c.Resolve[*sql.DB]().
// See [Key.Resolve].
func (c *Container) Resolve[T any]() (T, error) {
	return DefaultKey[T]().Resolve(c)
}

// MustResolve is like Resolve but panics on error.
func (c *Container) MustResolve[T any]() T {
	return DefaultKey[T]().MustResolve(c)
}

// Need returns the default service of type T for a provider, as in
// c.Need[*sql.DB](). See [Key.Need].
func (c *Container) Need[T any]() T {
	return DefaultKey[T]().Need(c)
}

func (r *registry) add(name string, s *service) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.services[name]; ok {
		panic(fmt.Sprintf("ioc: service %q already registered", name))
	}
	s.name = name
	r.services[name] = s
}

// wait records that frame f is about to wait for the lock of s. If the build
// holding s needs, directly or through the builds it waits for, a frame that
// cannot finish before f, the builds would wait for each other forever; wait
// reports that cycle as ErrCycle instead. path is the resolution path of f.
func (r *registry) wait(f *frame, s *service, path []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if route, ok := r.cycle(f, s, make(map[*service]bool)); ok {
		names := append(slices.Clip(path), s.name)
		names = append(names, coll.Map(route, func(t *service) string { return t.name })...)
		return fmt.Errorf("%w: %s", ErrCycle, strings.Join(names, " -> "))
	}
	for a := f; a != nil; a = a.parent {
		if a.waits == nil {
			a.waits = make(map[*service]int)
		}
		a.waits[s]++
	}
	return nil
}

// cycle reports whether waiting for s would make f wait for itself: the
// build holding s is f or an ancestor of f, or it waits for a service whose
// build does, and so on. The route lists the services waited for after s.
// Every wait goes through wait, which refuses to close a cycle, and seen
// bounds the walk all the same. r.mu must be held.
func (r *registry) cycle(f *frame, s *service, seen map[*service]bool) ([]*service, bool) {
	h := s.owner
	if h == nil || seen[s] {
		return nil, false
	}
	seen[s] = true
	if h.contains(f) {
		return nil, true
	}
	for t := range h.waits {
		if route, ok := r.cycle(f, t, seen); ok {
			return append([]*service{t}, route...), true
		}
	}
	return nil, false
}

// unwait records that f no longer waits for s.
func (r *registry) unwait(f *frame, s *service) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for a := f; a != nil; a = a.parent {
		if a.waits[s]--; a.waits[s] == 0 {
			delete(a.waits, s)
		}
	}
}

// claim records that a new frame, below parent, builds s, and returns it.
func (r *registry) claim(s *service, parent *frame) *frame {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.owner = &frame{parent: parent}
	return s.owner
}

// release records that s is no longer being built.
func (r *registry) release(s *service) {
	r.mu.Lock()
	s.owner = nil
	r.mu.Unlock()
}

func (r *registry) lookup(name string) *service {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.services[name]
}

func (c *Container) resolve(name string) (any, error) {
	if slices.Contains(c.path, name) {
		return nil, fmt.Errorf("%w: %s -> %s", ErrCycle, strings.Join(c.path, " -> "), name)
	}
	s := c.reg.lookup(name)
	if s == nil {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, name)
	}

	// The lock is free unless another build is checking or building s, so
	// resolving a built service never touches the waits between builds. A
	// root Resolve holds nothing that others could wait for, so its waits
	// can never close a cycle and are not recorded.
	if !s.mu.TryLock() {
		if c.frame != nil {
			if err := c.reg.wait(c.frame, s, c.path); err != nil {
				return nil, err
			}
		}
		s.mu.Lock()
		if c.frame != nil {
			c.reg.unwait(c.frame, s)
		}
	}
	defer s.mu.Unlock()
	if value, ok := s.value.Get(); ok {
		return value, nil
	}
	f := c.reg.claim(s, c.frame)
	defer c.reg.release(s) // before the deferred unlock, so waiters never see a stale owner
	v, err := build(s, &Container{reg: c.reg, path: append(slices.Clip(c.path), name), frame: f})
	if err != nil {
		if errors.Is(err, ErrCycle) {
			return nil, err
		}
		return nil, fmt.Errorf("ioc: build %q: %w", name, err)
	}
	s.value = fp.Some(v)
	c.reg.mu.Lock()
	c.reg.order = append(c.reg.order, name)
	c.reg.mu.Unlock()
	return v, nil
}

// needFailure is the panic value with which Need ends a provider. It holds
// the container the provider received, so that only that provider's build
// takes it for its own.
type needFailure struct {
	c   *Container
	err error
}

// Error lets a Need that escapes every provider, such as one called on a
// goroutine, crash with a readable message.
func (f needFailure) Error() string { return f.err.Error() }

func (f needFailure) Unwrap() error { return f.err }

// build runs the provider of s with c, turning a failed Need on c into the
// provider's error.
func build(s *service, c *Container) (v any, err error) {
	defer func() {
		if r := recover(); r != nil {
			failure, ok := r.(needFailure)
			if !ok || failure.c != c {
				panic(r)
			}
			v, err = nil, failure.err
		}
	}()
	return s.build(c)
}

// Registered returns the names of all registered services, sorted.
func (c *Container) Registered() []string {
	c.reg.mu.Lock()
	defer c.reg.mu.Unlock()
	return slices.Sorted(maps.Keys(c.reg.services))
}

// Built returns the names of the built services in build order.
func (c *Container) Built() []string {
	c.reg.mu.Lock()
	defer c.reg.mu.Unlock()
	return slices.Clone(c.reg.order)
}

// Check calls Check on every built service that implements Checker and
// returns the results by service name.
func (c *Container) Check(ctx context.Context) map[string]error {
	result := make(map[string]error)
	for name, v := range c.builtServices() {
		if checker, ok := v.(Checker); ok {
			result[name] = checker.Check(ctx)
		}
	}
	return result
}

// Close releases the built services in reverse build order, so a service is
// closed before the services it depends on. Every service is then reset, so
// a later Resolve builds it again. Errors are joined and wrapped with the
// service name. Close makes a Container itself a Closer.
func (c *Container) Close(ctx context.Context) error {
	c.reg.mu.Lock()
	order := c.reg.order
	c.reg.order = nil
	c.reg.mu.Unlock()

	var errs []error
	for _, name := range slices.Backward(order) {
		s := c.reg.lookup(name)
		s.mu.Lock()
		v := s.value.OrZero()
		s.value = fp.None[any]()
		s.mu.Unlock()

		if err := closeService(ctx, v); err != nil {
			errs = append(errs, fmt.Errorf("ioc: close %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func closeService(ctx context.Context, v any) error {
	switch svc := v.(type) {
	case Closer:
		return svc.Close(ctx)
	case shutdowner:
		return svc.Shutdown(ctx)
	case io.Closer:
		return svc.Close()
	}
	return nil
}

// builtServices returns a snapshot of the built services by name.
func (c *Container) builtServices() map[string]any {
	names := c.Built()
	result := make(map[string]any, len(names))
	for _, name := range names {
		s := c.reg.lookup(name)
		s.mu.Lock()
		if value, ok := s.value.Get(); ok {
			result[name] = value
		}
		s.mu.Unlock()
	}
	return result
}
