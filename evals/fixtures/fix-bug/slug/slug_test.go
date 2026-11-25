package slug

import "testing"

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"  Hello   World  ": "hello-world",
		"Go & SQL":          "go-sql",
		"Already-slugged":   "already-slugged",
		"":                  "",
	}
	for input, want := range cases {
		if got := Slug(input); got != want {
			t.Errorf("Slug(%q) = %q, want %q", input, got, want)
		}
	}
}
