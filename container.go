package ioc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/luminyra/coll"
	"github.com/luminyra/conc"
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

	// ErrClosed reports a resolution after Close on a Container created
	// with FinalClose, or of a value handed over with Adopt that Close has
	// closed.
	ErrClosed = errors.New("ioc: container closed")
)

// Checker is implemented by services that report their health on
// [Container.Check]. A Container is itself a Checker.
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
// carries the chain of builds it runs in, which is how cycles are detected.
// The provider may use it from several goroutines, for example to resolve
// independent dependencies in parallel, but every such use must end before
// the provider returns.
type Container struct {
	reg   *registry
	frame *frame // the build this Container's provider runs, nil at the root
}

// id identifies a registration: a default key by its type, so that types of
// the same name from different packages do not meet, and a named Key by its
// name.
type id struct {
	typ  reflect.Type
	name string
}

type registry struct {
	mu     sync.Mutex
	byType map[reflect.Type]*service // default keys
	byName map[string]*service       // named keys
	labels map[string]int            // registrations by plain label, to tell equal labels apart
	active map[uint64]*frame         // the innermost build running on each goroutine, see adopt
	order  []*service                // services in build completion order
	final  bool                      // Close ends the Container, see FinalClose
	late   func(error)               // receives late close errors, see LateCloseErrors
	closed bool
}

type service struct {
	id    id
	owned bool       // Close closes the value
	mu    sync.Mutex // held while the service is checked or built
	build func(*Container) (any, error)
	value fp.Option[any]
	owner *frame // the build in progress, protected by registry.mu
}

// frame is one service being built: its provider and the goroutines that
// provider resolves with. Its parent is the build that resolves the service,
// so the frames from the root to a frame form its resolution chain. A frame
// cannot finish before its descendants, which build the services it
// resolves, so a wait by any of them is a wait of the frame too. The
// registry uses these waits to refuse a wait that would close a cycle.
type frame struct {
	parent *frame
	svc    *service         // the service being built; parent and svc never change
	waits  map[*service]int // services waited for in this frame or below it, protected by registry.mu
	goid   uint64           // the goroutine that runs the provider, see adopt
	outer  *frame           // the build this one interrupted on that goroutine, or nil
}

// builds reports whether f or one of its ancestors builds s, so that
// resolving s from f would wait for f itself. f may be nil.
func (f *frame) builds(s *service) bool {
	for ; f != nil; f = f.parent {
		if f.svc == s {
			return true
		}
	}
	return false
}

// path returns the services built by the chain of frames ending at f, from
// the root. f may be nil.
func (f *frame) path() []*service {
	var path []*service
	for ; f != nil; f = f.parent {
		path = append(path, f.svc)
	}
	slices.Reverse(path)
	return path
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

// Option configures a Container in New.
type Option func(*Container)

// FinalClose makes Close final: after Close, every resolution fails with
// ErrClosed, and a build that was still running when Close began is closed
// as soon as it finishes. By default, a Container can be used again after
// Close, building its services anew.
func FinalClose() Option {
	return func(c *Container) { c.reg.final = true }
}

// LateCloseErrors sets report to receive the error of closing a service
// that a final Close (see [FinalClose]) could not wait for: one whose build
// was still running when Close began and is closed as soon as it finishes.
// No Close call can return that error, so by default it is dropped. report
// runs on the goroutine that closes the service, and a panic while closing
// reaches it as an error.
func LateCloseErrors(report func(error)) Option {
	return func(c *Container) { c.reg.late = report }
}

// New returns an empty Container.
func New(options ...Option) *Container {
	c := &Container{reg: &registry{
		byType: make(map[reflect.Type]*service),
		byName: make(map[string]*service),
		labels: make(map[string]int),
		active: make(map[uint64]*frame),
	}}
	for _, option := range options {
		option(c)
	}
	return c
}

// Provide registers build as the provider of the default service of type T.
// See [Key.Provide].
func (c *Container) Provide[T any](build func(*Container) (T, error)) {
	provide(c, typeID[T](), build)
}

// Supply registers value as the default service of type T. See [Key.Supply].
func (c *Container) Supply[T any](value T) {
	supply(c, typeID[T](), value, false)
}

// Adopt registers value as the default service of type T and hands it to the
// Container, which closes it on Close. See [Key.Adopt].
func (c *Container) Adopt[T any](value T) {
	supply(c, typeID[T](), value, true)
}

// Resolve returns the default service of type T, as in c.Resolve[*sql.DB]().
// See [Key.Resolve].
func (c *Container) Resolve[T any]() (T, error) {
	return resolve[T](c, typeID[T]())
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

func (r *registry) add(s *service) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.get(s.id) != nil {
		panic(fmt.Sprintf("ioc: service %q already registered", r.label(s.id)))
	}
	if s.id.typ != nil {
		r.byType[s.id.typ] = s
	} else {
		r.byName[s.id.name] = s
	}
	r.labels[s.id.plain()]++
}

// plain returns the name of a named key, or the name of the type of a default
// key, such as "*sql.DB".
func (k id) plain() string {
	if k.typ == nil {
		return k.name
	}
	return k.typ.String()
}

// label returns the name under which k is shown: its plain name, or for a
// default key whose plain name another registration shares, the type name
// with its import path, such as "*text/template.Template". r.mu must be
// held.
func (r *registry) label(k id) string {
	if k.typ != nil && r.labels[k.plain()] > 1 {
		return qualified(k.typ)
	}
	return k.plain()
}

// route renders a resolution chain. r.mu must be held.
func (r *registry) route(chain ...[]*service) string {
	var names []string
	for _, services := range chain {
		for _, s := range services {
			names = append(names, r.label(s.id))
		}
	}
	return strings.Join(names, " -> ")
}

// labelOf is label for callers that do not hold r.mu.
func (r *registry) labelOf(k id) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.label(k)
}

// wait records that frame f is about to wait for the lock of s. If the build
// holding s needs, directly or through the builds it waits for, a frame that
// cannot finish before f, the builds would wait for each other forever; wait
// reports that cycle as ErrCycle instead.
func (r *registry) wait(f *frame, s *service) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if route, ok := r.cycle(f, s, make(map[*service]bool)); ok {
		return fmt.Errorf("%w: %s", ErrCycle, r.route(f.path(), []*service{s}, route))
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

// claim records that a new frame, below parent, builds s on goroutine g,
// and returns it.
func (r *registry) claim(s *service, parent *frame, g uint64) *frame {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := &frame{parent: parent, svc: s, goid: g, outer: r.active[g]}
	r.active[g] = f
	s.owner = f
	return f
}

// release records that s, built by f, is no longer being built. A build
// ends on the goroutine that claimed it, so f is that goroutine's innermost
// build.
func (r *registry) release(s *service, f *frame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.owner = nil
	if f.outer != nil {
		r.active[f.goid] = f.outer
	} else {
		delete(r.active, f.goid)
	}
}

// adopt returns the innermost build running on the calling goroutine, or
// nil. A resolution through a root Container carries no frame, but when a
// provider resolves with a root Container it captured instead of the one it
// received, the resolution still runs inside that provider's build: adopt
// finds the build, so that the resolution joins its chain and a cycle
// through it fails with ErrCycle instead of deadlocking. Nothing else ties
// such a resolution to the build, so this one path needs the goroutine's
// identity, which Go offers only through goid. Resolutions with the
// Container a provider received never need it.
func (r *registry) adopt() *frame {
	r.mu.Lock()
	idle := len(r.active) == 0
	r.mu.Unlock()
	if idle {
		return nil
	}
	g := goid()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[g]
}

// goid returns the ID of the calling goroutine, read from the header of its
// stack trace, "goroutine 18 [running]:". Only adopt and the bookkeeping it
// reads use it.
func goid() uint64 {
	var buf [64]byte
	header := bytes.TrimPrefix(buf[:runtime.Stack(buf[:], false)], []byte("goroutine "))
	id, _, _ := bytes.Cut(header, []byte(" "))
	n, _ := strconv.ParseUint(string(id), 10, 64)
	return n
}

// get returns the service under k or nil. r.mu must be held.
func (r *registry) get(k id) *service {
	if k.typ != nil {
		return r.byType[k.typ]
	}
	return r.byName[k.name]
}

// lookup returns the service under k, or the error for resolving it.
func (r *registry) lookup(k id) (*service, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	s := r.get(k)
	if s == nil {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, r.label(k))
	}
	return s, nil
}

func (c *Container) resolve(k id) (any, error) {
	s, err := c.reg.lookup(k)
	if err != nil {
		return nil, err
	}
	// A service that this chain is building cannot be waited for: its
	// build is further up the chain and ends only after this resolution.
	if c.frame.builds(s) {
		return nil, fmt.Errorf("%w: %s", ErrCycle, c.reg.routeOf(c.frame.path(), []*service{s}))
	}

	// f is the build this resolution runs in: c's, or for a root Container
	// used inside a provider, the build adopt finds, looked up only when
	// the resolution has to wait or build.
	f, adopted := c.frame, c.frame != nil
	if !s.mu.TryLock() {
		if !adopted {
			f, adopted = c.reg.adopt(), true
			if f.builds(s) {
				return nil, fmt.Errorf("%w: %s: %q is resolved again while it is being built; resolve dependencies with the Container the provider receives",
					ErrCycle, c.reg.routeOf(f.path(), []*service{s}), c.reg.labelOf(s.id))
			}
		}
		if err := c.lock(f, s); err != nil {
			return nil, err
		}
	}
	defer s.mu.Unlock()
	if value, ok := s.value.Get(); ok {
		return value, nil
	}
	if !adopted {
		f = c.reg.adopt()
	}
	child := c.reg.claim(s, f, goid())
	defer c.reg.release(s, child) // before the deferred unlock, so waiters never see a stale owner
	v, err := build(s, &Container{reg: c.reg, frame: child})
	if err != nil {
		if !errors.Is(err, ErrCycle) && !errors.Is(err, ErrClosed) {
			err = fmt.Errorf("ioc: build %q: %w", c.reg.labelOf(s.id), err)
		}
		return nil, err
	}
	return c.reg.record(s, v)
}

// lock waits for the lock of s, which another build is checking or
// building, on behalf of build f, or reports the cycle that waiting would
// close. The lock is free unless another build holds it, so resolving a
// built service never gets here. A resolution outside every build, f nil,
// holds nothing that others could wait for, so its waits can never close a
// cycle and are not recorded.
func (c *Container) lock(f *frame, s *service) error {
	if f != nil {
		if err := c.reg.wait(f, s); err != nil {
			return err
		}
	}
	s.mu.Lock()
	if f != nil {
		c.reg.unwait(f, s)
	}
	return nil
}

// record stores v, just built, as the value of s, whose lock is held.
func (r *registry) record(s *service, v any) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		// Close has already taken the services to close: nobody would
		// close this one.
		if s.owned {
			label, report := r.label(s.id), r.late
			go func() {
				err := conc.Protect(func() error { return closeService(context.Background(), v) })
				if err != nil && report != nil {
					report(fmt.Errorf("ioc: close %q: %w", label, err))
				}
			}()
		}
		return nil, ErrClosed
	}
	s.value = fp.Some(v)
	r.order = append(r.order, s)
	return v, nil
}

// routeOf is route for callers that do not hold r.mu.
func (r *registry) routeOf(chain ...[]*service) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.route(chain...)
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

// Registered returns the names of all registered services, sorted. A
// service registered with a Key is named by the Key, and one registered by
// type by the type's name, such as "*sql.DB"; when two types of the same name
// from different packages are registered, both are named with their import
// paths, such as "*text/template.Template".
func (c *Container) Registered() []string {
	c.reg.mu.Lock()
	defer c.reg.mu.Unlock()
	names := make([]string, 0, len(c.reg.byType)+len(c.reg.byName))
	for _, s := range c.reg.byType {
		names = append(names, c.reg.label(s.id))
	}
	for name := range c.reg.byName {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Built returns the names of the built services in build order, named as
// in Registered.
func (c *Container) Built() []string {
	c.reg.mu.Lock()
	defer c.reg.mu.Unlock()
	return coll.Map(c.reg.order, func(s *service) string { return c.reg.label(s.id) })
}

// Check calls Check on every built service that implements Checker,
// concurrently, waits for all of them, and joins the failures, each wrapped
// with the service name as in "ioc: check \"*sql.DB\": ...". It returns nil
// when every check passes, so a Container is itself a Checker and fits a
// readiness check such as srv's App.Check:
//
//	app.Check("ioc", c.Check)
//
// A service built under several keys, such as a pool also provided as an
// interface, is checked once, under the key it was first built for. A
// panicking Check is reported as that service's error. Use [errors.Is] or
// [errors.As] on the result to look for a particular failure.
func (c *Container) Check(ctx context.Context) error {
	services := slices.DeleteFunc(c.builtServices(), func(svc builtService) bool {
		_, ok := svc.value.(Checker)
		return !ok
	})
	failures := make([]error, len(services))
	var wg sync.WaitGroup
	for i, svc := range services {
		wg.Go(func() {
			if err := conc.Protect(func() error { return svc.value.(Checker).Check(ctx) }); err != nil {
				failures[i] = fmt.Errorf("ioc: check %q: %w", svc.name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(failures...)
}

// Close releases the built services in reverse build order, so a service is
// closed before the services it depends on. It closes the services built by
// providers and the values handed over with Adopt, but not the values
// registered with Supply, which stay with the caller who created them. Every
// service is then reset, so a later Resolve builds it again, unless the
// Container was created with FinalClose or the service was adopted: both
// fail with ErrClosed. Errors are joined and wrapped with the service name. Close makes a Container itself a Closer.
//
// A service registered under several keys, such as a pool also provided as
// an interface, is closed once, in the place of its first build, and not at
// all when one of the keys has it from Supply. A panicking close is reported
// as that service's error, a *[conc.Panic], and the other services are still
// closed. Close waits for each service until ctx ends. Once it has ended,
// Close no longer waits: it reports context.Cause(ctx), which is ctx.Err()
// unless ctx was canceled with a cause, for each service that has not
// finished closing, still asks the remaining services to close, and returns,
// leaving the unfinished closes running.
//
// Each service belongs to the Close call that found it built. A Close called
// while another is running has nothing left to close and returns at once,
// without waiting for the first.
func (c *Container) Close(ctx context.Context) error {
	c.reg.mu.Lock()
	order := c.reg.order
	c.reg.order = nil
	c.reg.closed = c.reg.final
	c.reg.mu.Unlock()

	values := make([]any, len(order))
	first := make(map[any]int)
	supplied := make(map[any]bool)
	for i, s := range order {
		s.mu.Lock()
		values[i] = s.value.OrZero()
		s.value = fp.None[any]()
		s.mu.Unlock()
		if id, ok := identity(values[i]); ok {
			if _, seen := first[id]; !seen {
				first[id] = i
			}
			if !s.owned {
				supplied[id] = true
			}
		}
	}

	var errs []error
	for i, s := range slices.Backward(order) {
		if !s.owned {
			continue
		}
		if id, ok := identity(values[i]); ok && (first[id] != i || supplied[id]) {
			continue
		}
		if err := closeBounded(ctx, values[i]); err != nil {
			errs = append(errs, fmt.Errorf("ioc: close %q: %w", c.reg.labelOf(s.id), err))
		}
	}
	return errors.Join(errs...)
}

// closeBounded closes v and waits for it until ctx ends, leaving the close
// running in the background after that.
func closeBounded(ctx context.Context, v any) error {
	switch v.(type) {
	case Closer, shutdowner, io.Closer:
	default:
		return nil
	}
	_, err := conc.Bounded(ctx, 0, func(context.Context) (struct{}, error) {
		return struct{}{}, closeService(ctx, v)
	})
	return err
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

// identity returns a comparable identity for a service that is a reference,
// so that a service registered under several keys is recognized. Pointers to
// zero-size values may share an address, so they have no identity.
func identity(v any) (any, bool) {
	t := reflect.TypeOf(v)
	if t == nil {
		return nil, false
	}
	switch t.Kind() {
	case reflect.Pointer:
		return v, t.Elem().Size() > 0
	case reflect.Chan, reflect.UnsafePointer:
		return v, true
	}
	return nil, false
}

// qualified returns the name of t with the import paths of the named types
// it is made of, such as "*text/template.Template" or
// "[]*text/template.Template", to tell apart types whose names are equal.
func qualified(t reflect.Type) string {
	if t.Name() != "" {
		if t.PkgPath() == "" {
			return t.String()
		}
		return t.PkgPath() + "." + t.Name()
	}
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + qualified(t.Elem())
	case reflect.Slice:
		return "[]" + qualified(t.Elem())
	case reflect.Array:
		return "[" + strconv.Itoa(t.Len()) + "]" + qualified(t.Elem())
	case reflect.Map:
		return "map[" + qualified(t.Key()) + "]" + qualified(t.Elem())
	}
	return t.String()
}

type builtService struct {
	name  string
	value any
}

// builtServices returns a snapshot of the built services in build order,
// each service once under the key it was first built for.
func (c *Container) builtServices() []builtService {
	c.reg.mu.Lock()
	order := slices.Clone(c.reg.order)
	c.reg.mu.Unlock()
	result := make([]builtService, 0, len(order))
	seen := make(map[any]bool)
	for _, s := range order {
		s.mu.Lock()
		value, ok := s.value.Get()
		s.mu.Unlock()
		if !ok {
			continue
		}
		if id, ok := identity(value); ok {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		result = append(result, builtService{name: c.reg.labelOf(s.id), value: value})
	}
	return result
}
