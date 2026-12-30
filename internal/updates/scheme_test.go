package updates

import "testing"

// TestNewer is the tag scheme table: prefix, suffix, parts, major,
// pre-releases and odd tags.
func TestNewer(t *testing.T) {
	cases := []struct {
		name    string
		current string
		tags    []string
		latest  string
		major   string
	}{
		{"patch in the same major", "1.27.1", []string{"1.27.2", "1.27.3", "1.28.0", "2.0.0"}, "1.28.0", "2.0.0"},
		{"the newest of the higher majors", "1.27.1", []string{"3.0.0", "3.1.0", "2.0.0"}, "", "3.1.0"},
		{"suffix must match", "1.27.1-alpine", []string{"1.27.2", "1.27.2-alpine", "1.28.0-bookworm", "1.28.0-alpine"}, "1.28.0-alpine", ""},
		{"v prefix must match", "v1.2.3", []string{"1.2.4", "v1.2.4", "v1.2.5"}, "v1.2.5", ""},
		{"numeric not lexical", "1.27.1", []string{"1.27.10", "1.27.9"}, "1.27.10", ""},
		{"pre-releases never count", "1.27.1", []string{"1.28.0-rc1", "1.28.0-beta.1", "1.28.0-alpha", "1.27.2-preview"}, "", ""},
		{"nothing newer", "1.27.1", []string{"1.27.1", "1.27.0"}, "", ""},
		{"parts must match", "1.2.3.4", []string{"1.2.3", "1.2.3.5", "1.2.4.0"}, "1.2.4.0", ""},
		{"odd tags ignored", "1.27.1", []string{"latest", "stable", "1.27.2_x", "1.27.2.beta"}, "", ""},
		{"floating current has no scheme", "latest", []string{"1.27.2"}, "", ""},
		{"suffix pieces differ", "1.27.1-alpine3.20", []string{"1.27.2-alpine3.21"}, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			latest, major := Newer(c.current, c.tags)
			if latest != c.latest || major != c.major {
				t.Errorf("Newer(%q) = %q, %q; want %q, %q", c.current, latest, major, c.latest, c.major)
			}
		})
	}
}
