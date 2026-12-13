package ioc

import (
	"errors"
	htmltemplate "html/template"
	"reflect"
	"slices"
	"strings"
	"testing"
	texttemplate "text/template"
	"time"
)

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
