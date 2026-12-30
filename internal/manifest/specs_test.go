package manifest

import (
	"reflect"
	"testing"
)

func mustSpecs(t *testing.T, data string) map[string]map[string]string {
	t.Helper()
	proj, err := ParseCompose([]byte(data), "t")
	if err != nil {
		t.Fatalf("ParseCompose: %v", err)
	}
	return proj.Specs
}

// Every key the file sets is digested, not only the ones the diff compares.
func TestSpecsDigestEveryServiceKey(t *testing.T) {
	specs := mustSpecs(t, `
services:
  web:
    image: nginx:1.27
    mem_limit: 256m
    healthcheck:
      test: ["CMD", "true"]
    x-note: ignored
`)
	got := map[string]bool{}
	for k := range specs["web"] {
		got[k] = true
	}
	want := map[string]bool{"image": true, "mem_limit": true, "healthcheck": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys %v, want %v (x- keys are not part of a service)", got, want)
	}
	if n := len(specs["web"]["mem_limit"]); n != 24 {
		t.Fatalf("digest %q, want 24 hex chars (12 bytes)", specs["web"]["mem_limit"])
	}
}

// Formatting, comments and key order do not change any digest.
func TestSpecsIgnoreFormattingAndOrder(t *testing.T) {
	a := mustSpecs(t, `
services:
  web:
    image: nginx
    mem_limit: 256m
    healthcheck: {test: ["CMD", "true"], interval: 5s}
`)
	b := mustSpecs(t, `# a comment
services:

  web:
    healthcheck:
      interval: "5s"   # quoted
      test:
        - CMD
        - "true"
    mem_limit: '256m'
    image: "nginx"
`)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("formatting changed the digests:\n%v\n%v", a, b)
	}
}

// A changed value changes its digest; an unchanged one does not.
func TestSpecsChangeWithValue(t *testing.T) {
	base := mustSpecs(t, "services:\n  web:\n    image: nginx\n    mem_limit: 256m\n")
	more := mustSpecs(t, "services:\n  web:\n    image: nginx\n    mem_limit: 512m\n")
	if base["web"]["mem_limit"] == more["web"]["mem_limit"] {
		t.Fatal("mem_limit change not in the digest")
	}
	if base["web"]["image"] != more["web"]["image"] {
		t.Fatal("unchanged image digest moved")
	}
}

// Environment and label values are never digested: only their names are.
func TestSpecsEnvAndLabelsAreNamesOnly(t *testing.T) {
	a := mustSpecs(t, `
services:
  web:
    image: x
    environment:
      SECRET: one
      PLAIN: a
    labels:
      tier: front
`)
	b := mustSpecs(t, `
services:
  web:
    image: x
    environment:
      PLAIN: b
      SECRET: two
    labels:
      tier: back
`)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("env or label values reached the digests:\n%v\n%v", a, b)
	}
	c := mustSpecs(t, `
services:
  web:
    image: x
    environment:
      SECRET: one
`)
	if a["web"]["environment"] == c["web"]["environment"] {
		t.Fatal("removing an env key did not change the environment digest")
	}
	list := mustSpecs(t, "services:\n  web:\n    image: x\n    environment:\n      - SECRET=one\n      - PLAIN=a\n")
	if list["web"]["environment"] != a["web"]["environment"] {
		t.Fatal("list and mapping forms of the same names differ")
	}
}

// Merge keys and anchors are resolved before digesting, as compose reads them.
func TestSpecsResolveAnchorsAndMerges(t *testing.T) {
	a := mustSpecs(t, `
x-base: &base
  mem_limit: 256m
  restart: always
services:
  web:
    <<: *base
    image: nginx
  api:
    image: nginx
    mem_limit: 256m
    restart: always
`)
	if a["web"]["mem_limit"] == "" || a["web"]["mem_limit"] != a["api"]["mem_limit"] {
		t.Fatalf("merged mem_limit not digested: web=%v api=%v", a["web"], a["api"])
	}
	if a["web"]["restart"] != a["api"]["restart"] {
		t.Fatalf("merged restart differs from the literal one")
	}
}

// Shapes that parse today must keep parsing, with digests for every key.
func TestSpecsOddShapesDoNotFail(t *testing.T) {
	specs := mustSpecs(t, `
services:
  web:
    image: x
    healthcheck:
    logging:
      options:
        1: one
        true: yes
    environment: FOO
  empty:
`)
	if _, ok := specs["web"]["healthcheck"]; !ok {
		t.Fatalf("null value not digested: %v", specs["web"])
	}
	if len(specs["web"]["logging"]) != 24 {
		t.Fatalf("non-string map keys not digested: %v", specs["web"])
	}
	if _, ok := specs["empty"]; !ok {
		t.Fatalf("null service dropped: %v", specs)
	}
}

// A service's top-level network definition is digested when it is non-empty,
// and the digest moves with the definition.
func TestSpecsNetworkDefinitions(t *testing.T) {
	base := `
services:
  web:
    image: x
    networks: [front]
networks:
  front:
    driver: bridge
    driver_opts:
      com.docker.network.bridge.name: br-front
`
	a := mustSpecs(t, base)
	if a["web"]["networks (top level)"] == "" {
		t.Fatalf("network definition not digested: %v", a["web"])
	}
	b := mustSpecs(t, base+"    internal: true\n")
	if a["web"]["networks (top level)"] == b["web"]["networks (top level)"] {
		t.Fatal("network definition change not in the digest")
	}

	// A service with no networks: key is on default, so default's definition
	// counts for it.
	implicit := mustSpecs(t, "services:\n  web:\n    image: x\n  api:\n    image: x\nnetworks:\n  default:\n    driver: bridge\n    internal: true\n")
	if implicit["web"]["networks (top level)"] == "" || implicit["web"]["networks (top level)"] != implicit["api"]["networks (top level)"] {
		t.Fatalf("implicit default network not digested: %v", implicit)
	}

	// A service on a network with no definition gets no such key.
	bare := mustSpecs(t, "services:\n  web:\n    image: x\n    networks: [default]\nnetworks:\n  default:\n")
	if _, ok := bare["web"]["networks (top level)"]; ok {
		t.Fatalf("empty network definition digested: %v", bare["web"])
	}
}

// A name with a value and a bare one differ; the value itself does not count,
// and the list and mapping forms agree.
func TestSpecsBareNameDiffersFromValue(t *testing.T) {
	env := func(key, body string) string {
		return mustSpecs(t, "services:\n  web:\n    image: x\n    "+key+":\n      "+body+"\n")["web"][key]
	}
	for _, key := range []string{"environment", "labels"} {
		value, bare := env(key, "- FOO=bar"), env(key, "- FOO")
		if value == bare {
			t.Errorf("%s: FOO=bar and a bare FOO have one digest", key)
		}
		for _, same := range []string{"- FOO=other", "- FOO=", "FOO: bar", `FOO: ""`} {
			if env(key, same) != value {
				t.Errorf("%s: %q differs from FOO=bar", key, same)
			}
		}
		if env(key, "FOO:") != bare {
			t.Errorf("%s: a null FOO differs from a bare one", key)
		}
	}
}

// The top-level configs and secrets a service uses are digested, in the short
// and the long form; those it does not use are not.
func TestSpecsConfigAndSecretDefinitions(t *testing.T) {
	for _, kind := range []string{"configs", "secrets"} {
		key := kind + " (top level)"
		file := func(use, a, b string) map[string]map[string]string {
			return mustSpecs(t, "services:\n  web:\n    image: x\n    "+kind+": ["+use+"]\n  api:\n    image: x\n"+
				kind+":\n  a: {file: "+a+"}\n  b: {file: "+b+"}\n")
		}
		for _, use := range []string{"a", "{source: a, target: /t}"} {
			base := file(use, "./1", "./2")
			if base["web"][key] == "" {
				t.Fatalf("%s: definition not digested: %v", kind, base["web"])
			}
			if _, ok := base["api"][key]; ok {
				t.Errorf("%s: digested for a service that uses none", kind)
			}
			if file(use, "./3", "./2")["web"][key] == base["web"][key] {
				t.Errorf("%s [%s]: a changed definition keeps the digest", kind, use)
			}
			if file(use, "./1", "./3")["web"][key] != base["web"][key] {
				t.Errorf("%s [%s]: an unused definition moved the digest", kind, use)
			}
		}
	}
}
