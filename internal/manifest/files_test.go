package manifest

import (
	"slices"
	"testing"
)

func TestServiceFiles(t *testing.T) {
	p, err := ParseComposeWithEnv([]byte(`
x-env: &env {path: "${DIR}/b.env", required: false}
services:
  a:
    image: x
    env_file: [a.env, *env, {path: a.env, format: raw}]
    label_file: ./labels
    configs: [c, {source: long, target: /l}, inline, undefined]
    secrets: [{source: s}, fromenv, ext]
  one:
    image: x
    env_file: only.env
  none:
    image: x
    env_file:
configs:
  c: {file: c.conf}
  long: {file: /srv/long.conf}
  inline: {content: hi}
  unused: {file: unused.conf}
secrets:
  s: {file: "~/s.txt"}
  fromenv: {environment: HOME}
  ext: {external: true}
`), map[string]string{"DIR": "sub"}, "p")
	if err != nil {
		t.Fatal(err)
	}
	for svc, want := range map[string][]string{
		"a":    {"./labels", "/srv/long.conf", "a.env", "c.conf", "sub/b.env", "~/s.txt"},
		"one":  {"only.env"},
		"none": nil,
	} {
		if got := p.Services[svc].Files; !slices.Equal(got, want) {
			t.Errorf("%s: files %q, want %q", svc, got, want)
		}
	}
}

func TestServiceFileMounts(t *testing.T) {
	p, err := ParseComposeWithEnv([]byte(`
services:
  a:
    image: x
    configs: [c, inline, {source: c, target: /etc/c/}, {source: c, target: sub/c}]
    secrets: [s, {source: s, target: t}, {source: s, target: /etc/s}]
  b: {image: x}
configs:
  c: {file: ./c.conf}
  inline: {content: hi}
secrets:
  s: {file: s.txt}
`), nil, "p")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"./c.conf:/c", "./c.conf:/etc/c", "./c.conf:/sub/c",
		"s.txt:/run/secrets/s", "s.txt:/run/secrets/t", "s.txt:/etc/s"}
	if got := p.Services["a"].FileMounts; !slices.Equal(got, want) {
		t.Errorf("FileMounts = %v, want %v", got, want)
	}
	if got := p.Services["b"].FileMounts; got != nil {
		t.Errorf("FileMounts = %v, want none", got)
	}
}
