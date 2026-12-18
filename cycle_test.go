package ioc

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// resolveTogether resolves keys concurrently, one goroutine each, after every
// provider has started, so that each goroutine holds its own service while it
// resolves the next one.
func resolveTogether(t *testing.T, names ...string) []error {
	t.Helper()
	c := New()
	var started sync.WaitGroup
	started.Add(len(names))
	for i, name := range names {
		next := Key[int](names[(i+1)%len(names)])
		var first sync.Once // a provider runs again after a failed build
		Key[int](name).Provide(c, func(c *Container) (int, error) {
			first.Do(func() {
				started.Done()
				started.Wait()
			})
			return next.Resolve(c)
		})
	}
	errs := make([]error, len(names))
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i, name := range names {
			wg.Go(func() { _, errs[i] = Key[int](name).Resolve(c) })
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent resolutions of a cycle deadlocked")
	}
	return errs
}

func TestCycleAcrossConcurrentResolutions(t *testing.T) {
	for _, names := range [][]string{{"a", "b"}, {"a", "b", "c"}} {
		t.Run(strings.Join(names, ""), func(t *testing.T) {
			for range 50 {
				for i, err := range resolveTogether(t, names...) {
					if !errors.Is(err, ErrCycle) {
						t.Fatalf("resolving %s: %v, want ErrCycle", names[i], err)
					}
				}
			}
		})
	}
}

func TestCrossChainCycleMessage(t *testing.T) {
	// The chain that detects the cycle names it from its own path; the other
	// chain then finds the same cycle on its own path.
	want := map[string]bool{"a -> b -> a": true, "b -> a -> b": true}
	for _, err := range resolveTogether(t, "a", "b") {
		_, path, _ := strings.Cut(err.Error(), ErrCycle.Error()+": ")
		if !want[path] {
			t.Fatalf("cycle error %q, want one of %v", err, want)
		}
	}
}

func TestConcurrentSharedDependenciesAreNotCycles(t *testing.T) {
	// A diamond resolved from every node at once, many times: chains wait
	// for each other, but never in a cycle.
	for range 200 {
		c := New()
		leaf := Key[int]("leaf")
		leaf.Provide(c, func(*Container) (int, error) {
			time.Sleep(time.Microsecond)
			return 1, nil
		})
		mids := []Key[int]{"left", "right"}
		for _, mid := range mids {
			mid.Provide(c, func(c *Container) (int, error) { return leaf.Resolve(c) })
		}
		top := Key[int]("top")
		top.Provide(c, func(c *Container) (int, error) {
			l, err := mids[0].Resolve(c)
			if err != nil {
				return 0, err
			}
			r, err := mids[1].Resolve(c)
			return l + r, err
		})
		var wg sync.WaitGroup
		for _, k := range []Key[int]{top, mids[1], mids[0], leaf, top} {
			wg.Go(func() {
				if _, err := k.Resolve(c); err != nil {
					t.Error(fmt.Errorf("resolving %s: %w", string(k), err))
				}
			})
		}
		wg.Wait()
	}
}

// resolveInParallel registers a provider for top that resolves deps on one
// goroutine each, with the Container it received.
func resolveInParallel(c *Container, top Key[int], deps ...Key[int]) {
	top.Provide(c, func(c *Container) (int, error) {
		errs := make([]error, len(deps))
		var wg sync.WaitGroup
		for i, dep := range deps {
			wg.Go(func() { _, errs[i] = dep.Resolve(c) })
		}
		wg.Wait()
		return 0, errors.Join(errs...)
	})
}

func TestParallelResolutionInOneProviderIsNotACycle(t *testing.T) {
	// Two goroutines of one provider need the same slow leaf: one waits
	// while its sibling builds it, which is no cycle.
	for range 100 {
		c := New()
		leaf := Key[int]("leaf")
		leaf.Provide(c, func(*Container) (int, error) {
			time.Sleep(time.Millisecond)
			return 1, nil
		})
		users, orders := Key[int]("users"), Key[int]("orders")
		users.Provide(c, func(c *Container) (int, error) { return leaf.Resolve(c) })
		orders.Provide(c, func(c *Container) (int, error) { return leaf.Resolve(c) })
		app := Key[int]("app")
		resolveInParallel(c, app, users, orders, leaf)
		if _, err := app.Resolve(c); err != nil {
			t.Fatalf("resolving app: %v", err)
		}
	}
}

func TestCycleAcrossGoroutinesOfOneProvider(t *testing.T) {
	// a and b need each other, and the provider of app resolves them on
	// separate goroutines that both hold their service before resolving the
	// other one: a deadlock unless the cycle is reported.
	c := New()
	var started sync.WaitGroup
	started.Add(2)
	a, b := Key[int]("a"), Key[int]("b")
	for _, pair := range [][2]Key[int]{{a, b}, {b, a}} {
		var first sync.Once
		pair[0].Provide(c, func(c *Container) (int, error) {
			first.Do(func() {
				started.Done()
				started.Wait()
			})
			return pair[1].Resolve(c)
		})
	}
	app := Key[int]("app")
	resolveInParallel(c, app, a, b)
	done := make(chan error, 1)
	go func() {
		_, err := app.Resolve(c)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCycle) {
			t.Fatalf("resolving app: %v, want ErrCycle", err)
		}
		if !strings.Contains(err.Error(), "app -> a -> b -> a") && !strings.Contains(err.Error(), "app -> b -> a -> b") {
			t.Errorf("cycle message %q does not name the cycle", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a cycle across goroutines of one provider deadlocked")
	}
}

func TestReentrantResolutionOnAProviderGoroutine(t *testing.T) {
	// A goroutine of b's provider resolves a, which is being built further up
	// the chain. The goroutine waits for nothing: the frame chain of the
	// Container it uses already shows that a cannot finish first.
	c := New()
	a, b := Key[int]("a"), Key[int]("b")
	a.Provide(c, b.Resolve)
	resolveInParallel(c, b, a)
	done := make(chan error, 1)
	go func() {
		_, err := a.Resolve(c)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCycle) || !strings.Contains(err.Error(), "a -> b -> a") {
			t.Fatalf("resolving a: %v, want ErrCycle naming a -> b -> a", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a re-entrant resolution on a provider goroutine deadlocked")
	}
}

func TestSelfCycleNamesTheService(t *testing.T) {
	c := New()
	a := Key[int]("a")
	a.Provide(c, a.Resolve)
	if _, err := a.Resolve(c); !errors.Is(err, ErrCycle) || err.Error() != "ioc: dependency cycle: a -> a" {
		t.Fatalf("resolving a: %v", err)
	}
}
