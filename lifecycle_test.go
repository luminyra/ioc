package ioc

import (
	"context"
	"errors"
	htmltemplate "html/template"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	texttemplate "text/template"
	"time"

	"github.com/luminyra/conc"
)

// store is the interface a pool is often also registered under.
type store interface{ Get() string }

// pool fails a second Close, like *os.File or a net.Listener.
type pool struct {
	log    *[]string
	closed atomic.Int32
	checks atomic.Int32
}

func (p *pool) Get() string { return "row" }

func (p *pool) Close() error {
	*p.log = append(*p.log, "pool")
	if p.closed.Add(1) > 1 {
		return errors.New("already closed")
	}
	return nil
}

func (p *pool) Check(context.Context) error {
	p.checks.Add(1)
	return nil
}

type cache struct{ log *[]string }

func (c *cache) Close() error {
	*c.log = append(*c.log, "cache")
	return nil
}

func TestCloseOnceUnderSeveralKeys(t *testing.T) {
	var log []string
	c := New()
	c.Provide(func(*Container) (*pool, error) { return &pool{log: &log}, nil })
	c.Provide(func(c *Container) (*cache, error) {
		c.Need[*pool]()
		return &cache{log: &log}, nil
	})
	c.Provide(func(c *Container) (store, error) { return c.Need[*pool](), nil })
	c.MustResolve[*cache]()
	p := c.MustResolve[store]().(*pool)

	if err := c.Check(t.Context()); err != nil || p.checks.Load() != 1 {
		t.Fatalf("Check = %v after %d checks", err, p.checks.Load())
	}

	if err := c.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	// The pool closes once, in the place of its first build: after the cache
	// that depends on it, although the alias was built last.
	if !slices.Equal(log, []string{"cache", "pool"}) {
		t.Fatalf("close order = %v", log)
	}
	if built := c.Built(); len(built) != 0 {
		t.Fatalf("built after Close = %v", built)
	}
}

type zero struct{}

var zeroCloses atomic.Int32

func (*zero) Close() error {
	zeroCloses.Add(1)
	return nil
}

func TestCloseDistinctZeroSizeServices(t *testing.T) {
	zeroCloses.Store(0)
	c := New()
	Key[*zero]("a").Adopt(c, &zero{})
	Key[*zero]("b").Adopt(c, &zero{})
	if err := c.Close(t.Context()); err != nil || zeroCloses.Load() != 2 {
		t.Fatalf("Close = %v after %d closes, want 2", err, zeroCloses.Load())
	}
}

type closeFunc func() error

func (f closeFunc) Close() error { return f() }

func TestCloseRecoversPanics(t *testing.T) {
	var log []string
	c := New()
	c.Adopt(&cache{log: &log})
	Key[io.Closer]("bad").Adopt(c, closeFunc(func() error { panic("boom") }))
	err := c.Close(t.Context())
	if err == nil || !strings.HasPrefix(err.Error(), `ioc: close "bad": conc: task panicked: boom`) {
		t.Fatalf("Close = %v", err)
	}
	if p, ok := errors.AsType[*conc.Panic](err); !ok || p.Value != "boom" {
		t.Fatalf("Close = %v, want a *conc.Panic", err)
	}
	if !strings.Contains(err.Error(), "lifecycle_test.go") {
		t.Errorf("panic error has no stack: %v", err)
	}
	if !slices.Equal(log, []string{"cache"}) {
		t.Fatalf("services closed = %v", log)
	}

	panicErr := errors.New("closed twice")
	Key[io.Closer]("err").Adopt(c, closeFunc(func() error { panic(panicErr) }))
	if err := c.Close(t.Context()); !errors.Is(err, panicErr) {
		t.Fatalf("Close = %v, want it to wrap the panic error", err)
	}
}

func TestCloseStopsWaitingWhenContextEnds(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	closed := make(chan struct{})
	c := New()
	Key[io.Closer]("first").Adopt(c, closeFunc(func() error {
		close(closed)
		return nil
	}))
	Key[io.Closer]("stuck").Adopt(c, closeFunc(func() error {
		<-release
		return nil
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := c.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), `ioc: close "stuck": context deadline exceeded`) {
		t.Fatalf("Close = %v", err)
	}
	// The service built before the stuck one is still asked to close.
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the service after the stuck one was not closed")
	}
}

type checkFunc func(context.Context) error

func (f checkFunc) Check(ctx context.Context) error { return f(ctx) }

func TestCheck(t *testing.T) {
	c := New()
	if err := c.Check(t.Context()); err != nil {
		t.Fatalf("Check on an empty container = %v", err)
	}
	down := errors.New("down")
	Key[Checker]("db").Supply(c, checkFunc(func(context.Context) error { return down }))
	Key[Checker]("cache").Supply(c, checkFunc(func(context.Context) error { panic("boom") }))
	Key[Checker]("mail").Supply(c, checkFunc(func(context.Context) error { return nil }))
	err := c.Check(t.Context())
	if !errors.Is(err, down) || !strings.Contains(err.Error(), `ioc: check "db": down`) ||
		!strings.Contains(err.Error(), `ioc: check "cache": conc: task panicked: boom`) || strings.Contains(err.Error(), "mail") {
		t.Fatalf("Check = %v", err)
	}
	// The failures come in build order, one per failing service.
	if failures := err.(interface{ Unwrap() []error }).Unwrap(); len(failures) != 2 ||
		!strings.HasPrefix(failures[0].Error(), `ioc: check "db"`) {
		t.Fatalf("Check failures = %q", failures)
	}
}

func TestContainerIsAChecker(t *testing.T) {
	inner := New()
	down := errors.New("down")
	Key[Checker]("db").Supply(inner, checkFunc(func(context.Context) error { return down }))
	outer := New()
	Key[Checker]("inner").Supply(outer, inner)
	if err := outer.Check(t.Context()); !errors.Is(err, down) ||
		!strings.Contains(err.Error(), `ioc: check "inner": ioc: check "db": down`) {
		t.Fatalf("Check = %v", err)
	}
}

func TestCheckRunsConcurrently(t *testing.T) {
	c := New()
	both := make(chan struct{})
	var arrived atomic.Int32
	wait := checkFunc(func(ctx context.Context) error {
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	Key[Checker]("a").Supply(c, wait)
	Key[Checker]("b").Supply(c, wait)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.Check(ctx); err != nil {
		t.Fatalf("Check = %v", err)
	}
}

func TestRootContainerCycle(t *testing.T) {
	a, b := Key[int]("a"), Key[int]("b")
	root := New()
	// The providers capture root instead of using the Container they receive.
	a.Provide(root, func(*Container) (int, error) { return b.Resolve(root) })
	b.Provide(root, func(*Container) (int, error) { return a.Resolve(root) })

	done := make(chan error, 1)
	go func() {
		_, err := a.Resolve(root)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCycle) || !strings.Contains(err.Error(), `"a" is resolved again while it is being built`) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cycle through the root Container deadlocked")
	}
}

func TestMixedContainerCycle(t *testing.T) {
	a, b := Key[int]("a"), Key[int]("b")
	root := New()
	a.Provide(root, func(*Container) (int, error) { return b.Resolve(root) })
	b.Provide(root, a.Resolve) // the right Container, but its chain starts at b

	done := make(chan error, 1)
	go func() {
		_, err := a.Resolve(root)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCycle) || !strings.Contains(err.Error(), "b -> a") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cycle through the root Container deadlocked")
	}
}

func TestRootContainerWaitsForAnotherGoroutine(t *testing.T) {
	root := New()
	building := make(chan struct{})
	release := make(chan struct{})
	root.Provide(func(*Container) (*config, error) {
		close(building)
		<-release
		return &config{dsn: "slow"}, nil
	})
	first := make(chan *config)
	go func() { first <- root.MustResolve[*config]() }()
	<-building
	second := make(chan *config)
	go func() { second <- root.MustResolve[*config]() }()
	time.Sleep(10 * time.Millisecond) // let the second Resolve wait
	close(release)
	if a, b := <-first, <-second; a != b {
		t.Fatal("concurrent resolutions built two services")
	}
}

func TestDefaultKeysOfEqualNames(t *testing.T) {
	c := New()
	text, html := texttemplate.New("text"), htmltemplate.New("html")
	c.Supply(text)
	if got := c.Registered(); !slices.Equal(got, []string{"*template.Template"}) {
		t.Fatalf("registered = %v", got)
	}
	c.Supply(html)
	if got, err := c.Resolve[*texttemplate.Template](); got != text || err != nil {
		t.Fatalf("text template = %v, %v", got, err)
	}
	if got, err := c.Resolve[*htmltemplate.Template](); got != html || err != nil {
		t.Fatalf("html template = %v, %v", got, err)
	}
	want := []string{"*html/template.Template", "*text/template.Template"}
	if got := c.Registered(); !slices.Equal(got, want) {
		t.Fatalf("registered = %v, want %v", got, want)
	}
	if got := c.Built(); !slices.Equal(got, []string{"*text/template.Template", "*html/template.Template"}) {
		t.Fatalf("built = %v", got)
	}
	if _, err := c.Resolve[[]*texttemplate.Template](); err == nil || err.Error() != `ioc: service not found: "[]*template.Template"` {
		t.Fatalf("not found = %v", err)
	}

	// A Key named after its type is the default key; other names are not.
	if got := DefaultKey[*htmltemplate.Template]().MustResolve(c); got != html {
		t.Fatal("DefaultKey resolved another service")
	}
	if got := Key[*htmltemplate.Template]("*template.Template").MustResolve(c); got != html {
		t.Fatal("a Key named after its type resolved another service")
	}
	named := Key[*texttemplate.Template]("tpl")
	named.Supply(c, text)
	if _, err := Key[*htmltemplate.Template]("tpl").Resolve(c); !errors.Is(err, ErrTypeMismatch) ||
		!strings.Contains(err.Error(), "*text/template.Template, not *html/template.Template") {
		t.Fatalf("err = %v", err)
	}

	defer func() {
		if msg, _ := recover().(string); msg != `ioc: service "*html/template.Template" already registered` {
			t.Fatalf("panic = %q", msg)
		}
	}()
	c.Supply(html)
}

func TestQualified(t *testing.T) {
	for _, tc := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[[]*texttemplate.Template](), "[]*text/template.Template"},
		{reflect.TypeFor[[2]texttemplate.Template](), "[2]text/template.Template"},
		{reflect.TypeFor[map[string]*texttemplate.Template](), "map[string]*text/template.Template"},
		{reflect.TypeFor[func()](), "func()"},
	} {
		if got := qualified(tc.typ); got != tc.want {
			t.Errorf("qualified(%s) = %q, want %q", tc.typ, got, tc.want)
		}
	}
}

func TestSupplyStaysWithTheCaller(t *testing.T) {
	var log []string
	c := New()
	supplied := &pool{log: &log}
	c.Supply(supplied)
	// An interface alias built by a provider is still the caller's pool.
	c.Provide(func(c *Container) (store, error) { return c.Need[*pool](), nil })
	Key[*cache]("adopted").Adopt(c, &cache{log: &log})
	c.Provide(func(*Container) (*cache, error) { return &cache{log: &log}, nil })
	c.MustResolve[store]()
	c.MustResolve[*cache]()

	if err := c.Check(t.Context()); err != nil || supplied.checks.Load() != 1 {
		t.Fatalf("Check = %v after %d checks of the supplied pool", err, supplied.checks.Load())
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(log, []string{"cache", "cache"}) || supplied.closed.Load() != 0 {
		t.Fatalf("closed %v, supplied pool closed %d times", log, supplied.closed.Load())
	}
}

func TestFinalClose(t *testing.T) {
	var log []string
	c := New(FinalClose())
	c.Supply(&config{})
	c.Provide(func(*Container) (*cache, error) { return &cache{log: &log}, nil })
	c.MustResolve[*cache]()
	if err := c.Close(t.Context()); err != nil || !slices.Equal(log, []string{"cache"}) {
		t.Fatalf("Close = %v, closed %v", err, log)
	}
	if _, err := c.Resolve[*cache](); !errors.Is(err, ErrClosed) {
		t.Fatalf("Resolve after Close = %v", err)
	}
	if _, err := c.Resolve[*config](); !errors.Is(err, ErrClosed) {
		t.Fatalf("Resolve of a supplied value after Close = %v", err)
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestFinalCloseDuringBuild(t *testing.T) {
	c := New(FinalClose())
	building, release := make(chan struct{}), make(chan struct{})
	closed := make(chan struct{})
	c.Provide(func(*Container) (io.Closer, error) {
		close(building)
		<-release
		return closeFunc(func() error { close(closed); return nil }), nil
	})
	c.Provide(func(c *Container) (*config, error) {
		c.Need[io.Closer]()
		return &config{}, nil
	})
	resolved := make(chan error, 1)
	go func() {
		_, err := c.Resolve[*config]()
		resolved <- err
	}()
	<-building
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-resolved; !errors.Is(err, ErrClosed) || strings.Contains(err.Error(), "build") {
		t.Fatalf("Resolve finishing after Close = %v", err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the service built after Close was not closed")
	}
}

func TestLateCloseErrors(t *testing.T) {
	reported := make(chan error, 1)
	c := New(FinalClose(), LateCloseErrors(func(err error) { reported <- err }))
	building, release := make(chan struct{}), make(chan struct{})
	boom := errors.New("boom")
	c.Provide(func(*Container) (io.Closer, error) {
		close(building)
		<-release
		return closeFunc(func() error { return boom }), nil
	})
	resolved := make(chan error, 1)
	go func() {
		_, err := c.Resolve[io.Closer]()
		resolved <- err
	}()
	<-building
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-resolved; !errors.Is(err, ErrClosed) {
		t.Fatalf("Resolve finishing after Close = %v", err)
	}
	select {
	case err := <-reported:
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "ioc: close") {
			t.Fatalf("late close error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the late close error was not reported")
	}
}

// The container cannot rebuild a value it was handed, so once Close has closed
// it, it must not be handed out again or closed a second time.
func TestAdoptedServiceIsGoneAfterClose(t *testing.T) {
	var log []string
	c := New()
	c.Adopt(&cache{log: &log})
	c.Supply(&config{})
	builds := 0
	c.Provide(func(c *Container) (*pool, error) {
		builds++
		return &pool{log: &log}, nil
	})
	type user struct{}
	c.Provide(func(c *Container) (*user, error) {
		c.Need[*cache]()
		return &user{}, nil
	})
	c.MustResolve[*pool]()
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Resolve[*cache](); !errors.Is(err, ErrClosed) || v != nil {
		t.Errorf("Resolve of a closed adopted value = %v, %v, want ErrClosed", v, err)
	}
	if _, err := c.Resolve[*user](); !errors.Is(err, ErrClosed) {
		t.Errorf("Resolve of a service that needs it = %v, want ErrClosed", err)
	}
	if _, err := c.Resolve[*config](); err != nil {
		t.Errorf("Resolve of a supplied value = %v", err)
	}
	if _, err := c.Resolve[*pool](); err != nil || builds != 2 {
		t.Errorf("Resolve of a provided service = %v after %d builds, want a second build", err, builds)
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"pool", "cache", "pool"}; !slices.Equal(log, want) {
		t.Errorf("closed %v, want %v", log, want)
	}
}
