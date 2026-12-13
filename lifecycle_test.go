package ioc

import (
	"errors"
	htmltemplate "html/template"
	"reflect"
	"slices"
	"strings"
	"testing"
	texttemplate "text/template"
)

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
