package updates

import (
	"errors"
	"testing"
)

func TestParseHub(t *testing.T) {
	cases := []struct {
		ref  string
		repo string
		tag  string
		err  error
	}{
		{"nginx:1.27.1", "library/nginx", "1.27.1", nil},
		{"nginx", "library/nginx", "latest", nil},
		{"docker.io/library/nginx:1.27", "library/nginx", "1.27", nil},
		{"index.docker.io/stacks/gitea:1.22", "stacks/gitea", "1.22", nil},
		{"stacks/gitea", "stacks/gitea", "latest", nil},
		{"ghcr.io/x/y:1.0.0", "", "", ErrUnsupported},
		{"localhost:5000/x:1", "", "", ErrUnsupported},
		{"registry.example.com/app", "", "", ErrUnsupported},
		{"nginx@sha256:abc", "", "", ErrDigestPinned},
	}
	for _, c := range cases {
		got, err := ParseHub(c.ref)
		if !errors.Is(err, c.err) {
			t.Errorf("ParseHub(%q) err = %v, want %v", c.ref, err, c.err)
			continue
		}
		if err == nil && (got.Repo != c.repo || got.Tag != c.tag) {
			t.Errorf("ParseHub(%q) = %+v, want %s:%s", c.ref, got, c.repo, c.tag)
		}
	}
}

func TestPinned(t *testing.T) {
	for tag, want := range map[string]bool{
		"1.27.1": true, "1.27.1-alpine": true, "v1.2.3": true, "1.2.3.4": true,
		"1.27": false, "v2.3": false, "2": false, "latest": false, "stable": false, "alpine": false,
	} {
		if got := pinned(tag); got != want {
			t.Errorf("pinned(%q) = %v, want %v", tag, got, want)
		}
	}
}
