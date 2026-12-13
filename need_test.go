package ioc

import (
	"errors"
	"strings"
	"testing"
)

type needDB struct{ dsn string }

type needRepo struct{ db *needDB }

func TestNeedResolves(t *testing.T) {
	c := New()
	c.Supply(&needDB{dsn: "pg"})
	c.Provide(func(c *Container) (*needRepo, error) { return &needRepo{db: c.Need[*needDB]()}, nil })
	repo, err := c.Resolve[*needRepo]()
	if err != nil || repo.db.dsn != "pg" {
		t.Fatalf("got %+v, %v", repo, err)
	}
}

func TestNeedFailsTheProvider(t *testing.T) {
	c := New()
	var reached, deferred bool
	c.Provide(func(c *Container) (*needRepo, error) {
		defer func() { deferred = true }()
		db := c.Need[*needDB]()
		reached = true
		return &needRepo{db: db}, nil
	})
	_, err := c.Resolve[*needRepo]()
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), `build "*ioc.needRepo"`) {
		t.Fatalf("err = %v", err)
	}
	if reached || !deferred {
		t.Fatalf("reached = %v, deferred = %v", reached, deferred)
	}
	// Nothing was cached: supplying the dependency lets the next Resolve work.
	c.Supply(&needDB{})
	if _, err := c.Resolve[*needRepo](); err != nil {
		t.Fatal(err)
	}
}

// A failure deep in the graph reaches the root through every provider.
func TestNeedFailsThroughSeveralProviders(t *testing.T) {
	boom := errors.New("boom")
	c := New()
	c.Provide(func(*Container) (*needDB, error) { return nil, boom })
	c.Provide(func(c *Container) (*needRepo, error) { return &needRepo{db: c.Need[*needDB]()}, nil })
	c.Provide(func(c *Container) (string, error) { return c.Need[*needRepo]().db.dsn, nil })
	_, err := c.Resolve[string]()
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), `ioc: build "string": ioc: build "*ioc.needRepo": ioc: build "*ioc.needDB": boom`) {
		t.Fatalf("err = %v", err)
	}
}

// Need on another provider's Container ends that provider, not the one
// that happens to be running.
func TestNeedOnOuterContainer(t *testing.T) {
	c := New()
	var outer *Container
	c.Provide(func(*Container) (*needDB, error) {
		outer.Need[int]() // not registered
		return &needDB{}, nil
	})
	c.Provide(func(c *Container) (*needRepo, error) {
		outer = c
		db, err := c.Resolve[*needDB]()
		if err != nil {
			t.Error("the inner provider took the outer one's failure")
		}
		return &needRepo{db: db}, nil
	})
	if _, err := c.Resolve[*needRepo](); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), `build "*ioc.needRepo": ioc: service not found: "int"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestNeedOutsideAProviderPanics(t *testing.T) {
	c := New()
	defer func() {
		if err, ok := recover().(error); !ok || !errors.Is(err, ErrNotFound) {
			t.Fatalf("recovered %v", err)
		}
	}()
	c.Need[*needDB]()
}

// A panic that is not Need's passes through untouched.
func TestProviderPanicPassesThrough(t *testing.T) {
	c := New()
	c.Provide(func(*Container) (*needDB, error) { panic("bug") })
	defer func() {
		if r := recover(); r != "bug" {
			t.Fatalf("recovered %v", r)
		}
	}()
	c.Resolve[*needDB]()
}

func TestNeedFailureMessage(t *testing.T) {
	f := needFailure{err: ErrCycle}
	if f.Error() != ErrCycle.Error() || !errors.Is(f, ErrCycle) {
		t.Fatal(f)
	}
}

func TestKeyNeed(t *testing.T) {
	replica := Key[*needDB]("db.replica")
	c := New()
	replica.Supply(c, &needDB{dsn: "replica"})
	c.Provide(func(c *Container) (*needRepo, error) { return &needRepo{db: replica.Need(c)}, nil })
	if repo, err := c.Resolve[*needRepo](); err != nil || repo.db.dsn != "replica" {
		t.Fatalf("got %+v, %v", repo, err)
	}
}
