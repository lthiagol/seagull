package manifest

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The services compose would run for the active profiles, and its rule for a
// dependency on one it would not.
func TestProfiles(t *testing.T) {
	const compose = `services:
  web: {image: a}
  debug: {image: b, profiles: [debug, dev]}
  job: {image: c, profiles: [job]}
`
	const required = `services:
  web: {image: a, depends_on: [db]}
  db: {image: b, profiles: [data]}
`
	const optional = `services:
  web: {image: a, depends_on: {db: {condition: service_started, required: "${REQ:-false}"}, log: {condition: service_started}}}
  log: {image: a}
  db: {image: b, profiles: [data]}
`
	const inactiveDep = `service "web" depends on "db", whose profiles are inactive (COMPOSE_PROFILES sets the active ones)`
	for _, c := range []struct {
		name, compose, dotenv, process string
		services, deps, err            string
	}{
		{name: "none active", compose: compose, services: "web"},
		{name: "from .env", compose: compose, dotenv: "dev", services: "debug web"},
		{name: "a list", compose: compose, dotenv: "job, debug", services: "debug job web"},
		{name: "all", compose: compose, dotenv: "*", services: "debug job web"},
		{name: "the process environment wins", compose: compose, dotenv: "dev", process: "job", services: "job web"},
		{name: "an inactive dependency", compose: required, err: inactiveDep},
		{name: "an active dependency", compose: required, dotenv: "data", services: "db web", deps: "db"},
		{name: "an optional one", compose: optional, services: "log web", deps: "log"},
		{name: "an optional one that is active", compose: optional, dotenv: "data", services: "db log web", deps: "db log"},
		{name: "nothing left but include", compose: "include: [o.yaml]\nservices:\n  job: {image: c, profiles: [job]}\n",
			err: "parse compose: nothing to deploy: the profiles of every service in the file are inactive (COMPOSE_PROFILES sets the active ones), and seagull does not read the files of include:"},
		{name: "nothing left", compose: "services:\n  job: {image: c, profiles: [job]}\n",
			err: "parse compose: the profiles of every service are inactive (COMPOSE_PROFILES sets the active ones)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clearEnv(t)
			if c.process != "" {
				t.Setenv("COMPOSE_PROFILES", c.process)
			}
			proj, err := ParseComposeWithEnv([]byte(c.compose), map[string]string{"COMPOSE_PROFILES": c.dotenv}, "p")
			if c.err != "" {
				if err == nil || err.Error() != c.err {
					t.Fatalf("error %v, want %q", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(slices.Sorted(maps.Keys(proj.Services)), " "); got != c.services {
				t.Errorf("services %q, want %q", got, c.services)
			}
			if got := strings.Join(proj.Services["web"].DependsOn, " "); got != c.deps {
				t.Errorf("web depends on %q, want %q", got, c.deps)
			}
		})
	}
}

// The words for false that compose knows, written plainly or from a variable.
func TestDependsOnRequired(t *testing.T) {
	clearEnv(t)
	for word, optional := range map[string]bool{
		"false": true, "False": true, "FALSE": true, "no": true, "No": true, "n": true, "N": true, "off": true, "OFF": true,
		`"False"`: true, `"no"`: true,
		"true": false, "yes": false, "on": false, "y": false, "null": false,
	} {
		for _, value := range []string{word, "$REQ", `"${REQ:-x}"`} {
			env := map[string]string{"REQ": strings.Trim(word, `"`)}
			_, err := ParseComposeWithEnv([]byte(`services:
  web: {image: a, depends_on: {db: {condition: service_started, required: `+value+`}}}
  db: {image: b, profiles: [data]}
`), env, "p")
			if (err == nil) != optional {
				t.Errorf("required: %s with REQ=%s: %v, want optional %v", value, env["REQ"], err, optional)
			}
		}
	}
}

func TestNames(t *testing.T) {
	clearEnv(t)
	const web = "services:\n  web: {image: a}\n"
	bad := func(kind, start string) string {
		return "parse compose: the name of a " + kind + " may have only letters, digits, dots, dashes and underscores (one starts with \"" + start + "\")"
	}
	for in, want := range map[string]string{
		"services:\n  Web-1.a_b: {image: a}\n":                     "",
		"services:\n  my web: {image: a}\n":                        bad("service", "my"),
		"services:\n  a/b: {image: a, profiles: [x]}\n" + web[10:]: bad("service", "a"),
		"services:\n  \"\": {image: a}\n":                          bad("service", ""),
		"services:\n  \"web\\n\": {image: a}\n":                    bad("service", "web"),
		web + "networks:\n  é: {}\n":                               bad("network", ""),
		web + "volumes:\n  a b: {}\n":                              bad("volume", "a"),
		web + "configs:\n  a b: {content: x}\n":                    bad("config", "a"),
		web + "secrets:\n  a b: {environment: X}\n":                bad("secret", "a"),
	} {
		_, err := ParseCompose([]byte(in), "p")
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
}
