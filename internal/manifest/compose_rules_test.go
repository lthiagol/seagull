package manifest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// parseService parses a service named a with the given extra lines.
func parseService(t *testing.T, body string) (model.Service, error) {
	t.Helper()
	p, err := ParseCompose([]byte("services:\n  a:\n    image: x\n    "+body+"\n"), "p")
	if err != nil {
		return model.Service{}, err
	}
	return p.Services["a"], nil
}

func TestPortLimits(t *testing.T) {
	for _, bad := range []string{
		"0", "80:0", "80:65536", "65536:80", "9001-9000", "9001-9000:80", "80:9001-9000",
		"0-1:80", "65535-65536", "65535-65536:80", "8000-8002:80-81", "8000-8001:80-82", "-1:80",
	} {
		if svc, err := parseService(t, `ports: ["`+bad+`"]`); err == nil {
			t.Errorf("%q: parsed to %+v, want an error", bad, svc.Ports)
		}
	}
	for in, want := range map[string][]model.Port{
		"1:65535":             {{Host: 1, Ctl: 65535, Proto: "tcp"}},
		"65535:1":             {{Host: 65535, Ctl: 1, Proto: "tcp"}},
		"8000-8001:80":        {{Host: 8000, HostHi: 8001, Ctl: 80, Proto: "tcp"}},
		"65534-65535":         {{Ctl: 65534, Proto: "tcp"}, {Ctl: 65535, Proto: "tcp"}},
		"8000-8010:80/":       {{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}},
		"8000-8001:80-81/UDP": {{Host: 8000, Ctl: 80, Proto: "udp"}, {Host: 8001, Ctl: 81, Proto: "udp"}},
	} {
		svc, err := parseService(t, `ports: ["`+in+`"]`)
		if err != nil || !reflect.DeepEqual(svc.Ports, want) {
			t.Errorf("%q = %+v, %v; want %+v", in, svc.Ports, err, want)
		}
	}
	if _, err := parseService(t, `ports: "80:80"`); err == nil {
		t.Error("ports as one string: want an error")
	}
}

// Ports that agree on host and container port still have one order, whatever
// the order in the file, and exact duplicates appear once.
func TestPortOrderAndDuplicates(t *testing.T) {
	want := []model.Port{
		{Host: 53, Ctl: 53, Proto: "tcp"},
		{Host: 53, Ctl: 53, Proto: "udp", HostIP: "10.0.0.5"},
		{Host: 53, Ctl: 53, Proto: "udp", HostIP: "127.0.0.1"},
		{Host: 53, HostHi: 54, Ctl: 53, Proto: "udp"},
		{Host: 53, HostHi: 55, Ctl: 53, Proto: "udp"},
	}
	for _, body := range []string{
		`ports: ["53:53", "10.0.0.5:53:53/udp", "127.0.0.1:53:53/udp", "53-54:53/udp", "53-55:53/udp", "53:53/TCP"]`,
		`ports: ["53:53", "53-55:53/udp", "53-54:53/udp", "127.0.0.1:53:53/udp", "10.0.0.5:53:53/udp", {target: 53, published: 53}]`,
	} {
		svc, err := parseService(t, body)
		if err != nil || !reflect.DeepEqual(svc.Ports, want) {
			t.Errorf("%s\n = %+v, %v\nwant %+v", body, svc.Ports, err, want)
		}
	}
}

// The spellings of external: and name: on top-level networks and volumes.
func TestExternalAndNameForms(t *testing.T) {
	for def, want := range map[string]model.NetworkSpec{
		"{}":                           {},
		"{external: true}":             {External: true},
		`{external: "True"}`:           {External: true},
		"{external: false}":            {},
		"{external: real}":             {External: true, RealName: "real"},
		"{external: name=real}":        {External: true, RealName: "real"},
		"{external: {name: real}}":     {External: true, RealName: "real"},
		"{external: {}}":               {External: true},
		"{name: real}":                 {RealName: "real"},
		"{external: true, name: real}": {External: true, RealName: "real"},
	} {
		p, err := ParseCompose([]byte("services: {a: {image: x}}\nnetworks:\n  n: "+def+"\nvolumes:\n  v: "+def+"\n"), "p")
		if err != nil {
			t.Errorf("%s: %v", def, err)
			continue
		}
		if got := p.Networks["n"]; got != want {
			t.Errorf("network %s = %+v, want %+v", def, got, want)
		}
		if got := p.Volumes["v"]; got.External != want.External || got.RealName != want.RealName {
			t.Errorf("volume %s = %+v, want %+v", def, got, want)
		}
	}
}

// `<<` with a list of aliases, in the mapping forms seagull keeps the keys of.
func TestMergeKeysInDependsOnAndNetworks(t *testing.T) {
	p, err := ParseCompose([]byte(`
x-a: &a {one: {}}
x-b: &b {two: , three: {}}
services:
  a:
    image: x
    depends_on: {<<: [*a, *b], own: {condition: service_started}}
    networks: {<<: [*a, *b], own: }
`), "p")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"one", "own", "three", "two"}
	if svc := p.Services["a"]; !reflect.DeepEqual(svc.DependsOn, want) || !reflect.DeepEqual(svc.Networks, want) {
		t.Errorf("depends_on = %q, networks = %q; want both %q", svc.DependsOn, svc.Networks, want)
	}
}

// The error of a bad command line must not show the line: a variable in it may
// hold a secret.
func TestCommandErrorHidesText(t *testing.T) {
	for _, key := range []string{"command", "entrypoint"} {
		_, err := ParseComposeWithEnv([]byte("services:\n  a:\n    "+key+": run ${PW} 'open\n"),
			map[string]string{"PW": "hunter2secret"}, "p")
		if err == nil || !strings.Contains(err.Error(), "line 3: invalid command line string") {
			t.Fatalf("%s: err = %v, want an invalid command line error for line 3", key, err)
		}
		if strings.Contains(err.Error(), "hunter2secret") || strings.Contains(err.Error(), "open") {
			t.Errorf("%s: error shows the command: %v", key, err)
		}
	}
}

// Backslash escapes count outside single quotes only.
func TestCommandEscapes(t *testing.T) {
	for in, want := range map[string][]string{
		`printf a\nb\tc`:              {"printf", "a\nb\tc"},
		`printf "it's\n" 'a"\n' "\t"`: {"printf", "it's\n", `a"\n`, "\t"},
		`echo a\\nb \'x\n\' é\é`:      {"echo", `a\nb`, "'x\n'", "éé"},
	} {
		svc, err := parseService(t, "command: |-\n      "+in)
		if err != nil || !reflect.DeepEqual(svc.Command, want) {
			t.Errorf("%s = %q, %v; want %q", in, svc.Command, err, want)
		}
	}
}

func TestEnvironmentValueMustBeSingle(t *testing.T) {
	for _, body := range []string{"environment: {A: [1]}", "environment: {A: {b: c}}", "labels: {A: [1]}"} {
		if svc, err := parseService(t, body); err == nil {
			t.Errorf("%s: parsed to %+v, want an error", body, svc)
		}
	}
}

// Bad expressions are errors wherever a value is, and never in a key.
func TestInvalidExpressionAnywhere(t *testing.T) {
	const svc = "services: {a: {image: x}}\n"
	for _, in := range []string{"x-any: '${'\n", "x-any: {deep: ['${A b}']}\n", "volumes: {v: {name: '${A'}}\n"} {
		if _, err := ParseCompose([]byte(svc+in), "p"); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
	if _, err := ParseCompose([]byte(svc+"x-any: {'${': 1, '${A b}': 2}\n"), "p"); err != nil {
		t.Errorf("expression in a key: %v", err)
	}
}

// These digests come from the parser before it took compose's rules for
// commands, values and expressions. A digest that moves shows every app as
// changed after an upgrade.
func TestSpecDigestsSurviveUpgrade(t *testing.T) {
	clearEnv(t)
	p, err := ParseCompose([]byte(digestCompose), "p")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Specs["a"]; !reflect.DeepEqual(got, digestWant) {
		t.Errorf("digests = %#v\nwant %#v", got, digestWant)
	}
}

const digestCompose = `
x-dep: &dep {db: {condition: service_started}}
services:
  db: {image: x}
  a:
    image: "${REG:-docker.io}/x:1"
    command: sh -c "echo $$HOME" ; true
    entrypoint: >
      /bin/sh
      -c
    environment: {A: 022, B: 1.10, C: , D: "${NOPE-d}"}
    labels: [foo, bar=x]
    ports: ["80:80", "80:80", 443, {target: 53, protocol: UDP}]
    depends_on: {<<: *dep}
    restart: always
    mem_limit: 1_000
`

var digestWant = map[string]string{
	"command":     "c13355c033f3311edc241fc7",
	"depends_on":  "85844b4fd7ecb0806acae1e8",
	"entrypoint":  "4809faf0ea005e9230ad4180",
	"environment": "fc002c0b108e031ccb5e4baf",
	"image":       "f77ee526fea4a939abec8f8c",
	"labels":      "bd6e7f7026aeabe602c4ca37",
	"mem_limit":   "ea33dc847d962e75874bfed1",
	"ports":       "5ed244a7a0488e05cf8c5ea3",
	"restart":     "17ce2e5ae2b098e1fdcb3812",
}
