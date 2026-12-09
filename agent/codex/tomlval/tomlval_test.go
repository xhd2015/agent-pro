package tomlval

import "testing"

func TestString(t *testing.T) {
	cases := map[string]string{
		"":              `""`,
		"/tmp/hub":      `"/tmp/hub"`,
		`/tmp/a.b/c`:    `"/tmp/a.b/c"`,
		`/tmp/odd"path`: `"/tmp/odd\"path"`,
		`/tmp/back\dir`: `"/tmp/back\\dir"`,
		"line\nbreak":   `"line\nbreak"`,
		"\x01":          `"\u0001"`,
	}
	for in, want := range cases {
		if got := String(in); got != want {
			t.Errorf("String(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestTable(t *testing.T) {
	got := Table([]Entry{
		{Key: "/tmp/a.b", Value: `{trust_level="trusted"}`},
		{Key: `/tmp/c"d`, Value: `{trust_level="untrusted"}`},
	})
	want := `{"/tmp/a.b"={trust_level="trusted"},"/tmp/c\"d"={trust_level="untrusted"}}`
	if got != want {
		t.Fatalf("Table() = %s, want %s", got, want)
	}
	if got := Table(nil); got != "{}" {
		t.Fatalf("empty Table() = %s, want {}", got)
	}
}
