package diff

import (
	"reflect"
	"testing"
)

func TestPathAndSplitPath(t *testing.T) {
	cases := []struct {
		parts []string
		path  string
	}{
		{[]string{"public", "users"}, "public.users"},
		{[]string{"public", "users", "email"}, "public.users.email"},
		{[]string{"public", "a.b"}, `public."a.b"`},
		{[]string{"x.y", "t", "c"}, `"x.y".t.c`},
		{[]string{"public", "a.b", "c.d"}, `public."a.b"."c.d"`},
		{[]string{"public", `say "hi"`}, `public."say ""hi"""`},
		{[]string{"public", `a."b`}, `public."a.""b"`},
		{[]string{"public", ""}, "public."},
		{[]string{"public", "Mixed Case"}, "public.Mixed Case"},
	}
	for _, c := range cases {
		if got := Path(c.parts...); got != c.path {
			t.Errorf("Path(%q) = %s, want %s", c.parts, got, c.path)
		}
		if got := SplitPath(c.path); !reflect.DeepEqual(got, c.parts) {
			t.Errorf("SplitPath(%s) = %q, want %q", c.path, got, c.parts)
		}
	}
}

// Paths that Path did not write are split on every dot, as before, and a quote
// that does not open a part is an ordinary character.
func TestSplitPath_PathsNotWrittenByPath(t *testing.T) {
	cases := map[string][]string{
		"privileges.FUNCTION.nc_core(nm public.name).app": {"privileges", "FUNCTION", "nc_core(nm public", "name)", "app"},
		`public.it"s`:   {"public", `it"s`},
		`public."open`:  {"public", `"open`},
		`public."a"b.c`: {"public", `"a"b`, "c"},
		"":              {""},
	}
	for path, want := range cases {
		if got := SplitPath(path); !reflect.DeepEqual(got, want) {
			t.Errorf("SplitPath(%s) = %q, want %q", path, got, want)
		}
	}
}
