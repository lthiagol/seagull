package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInterpolateString(t *testing.T) {
	env := map[string]string{"NAME": "gitea", "EMPTY": "", "PORT": "3000"}
	cases := []struct{ in, want string }{
		{"$NAME", "gitea"},
		{"${NAME}", "gitea"},
		{"${NAME}-${PORT}", "gitea-3000"},
		{"${MISSING}", ""},
		{"${MISSING:-fallback}", "fallback"},
		{"${EMPTY:-fallback}", "fallback"}, // :- fires on empty too
		{"${EMPTY-fallback}", ""},          // - fires only when unset
		{"${NAME:-fallback}", "gitea"},     // set wins over default
		{"$$notavar", "$notavar"},          // $$ escape
		{"a $$ b $NAME", "a $ b gitea"},
		{"nginx:${PORT}:80", "nginx:3000:80"},
		{"price 5$", "price 5$"}, // lone trailing $
		{"$", "$"},               // lone $
	}
	for _, c := range cases {
		got, err := interpolateString(c.in, env)
		if err != nil {
			t.Errorf("interpolate(%q) error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("interpolate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestInterpolateRequiredMissing(t *testing.T) {
	for _, expr := range []string{"${SECRET:?token required}", "${MISSING?needed}"} {
		if _, err := interpolateString(expr, map[string]string{}); err == nil {
			t.Errorf("interpolate(%q): expected error for missing required var", expr)
		}
	}
	if _, err := interpolateString("${SECRET:?token required}", map[string]string{"SECRET": "x"}); err != nil {
		t.Errorf("required var set: unexpected error %v", err)
	}
}

func TestInterpolateOperatorsAndNesting(t *testing.T) {
	env := map[string]string{"SET": "v", "B": "bee"}
	cases := []struct{ in, want string }{
		{"${SET:+alt}", "alt"},    // :+ fires when set and non-empty
		{"${UNSET:+alt}", ""},     // :+ stays empty when unset
		{"${SET+alt}", "alt"},     // + fires when set (even empty)
		{"${UNSET+alt}", ""},      // + stays empty when unset
		{"${UNSET:-${B}}", "bee"}, // nested default is interpolated
		{"${UNSET-${B}}", "bee"},  // nested unset-default is interpolated
		{"${SET:-${B}}", "v"},     // set wins over nested default
		{"${UNSET:-{}}", "{}"},    // the byte after a '{' does not close it
	}
	for _, c := range cases {
		got, err := interpolateString(c.in, env)
		if err != nil {
			t.Errorf("interpolate(%q) error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("interpolate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Every operator with the variable unset, empty and set. The argument holds the
// other operators: only the one right after the name counts.
func TestInterpolateOperatorTable(t *testing.T) {
	const arg, fails = "b:-c?d+e-f:?g:+h", "error"
	for op, want := range map[string][3]string{
		":-": {arg, arg, "v"},
		"-":  {arg, "", "v"},
		":+": {"", "", arg},
		"+":  {"", arg, arg},
		":?": {fails, fails, "v"},
		"?":  {fails, "", "v"},
	} {
		for i, env := range []map[string]string{{}, {"A": ""}, {"A": "v"}} {
			got, err := interpolateString("${A"+op+arg+"}", env)
			if err != nil {
				got = fails
				if msg := "required variable A is not set: " + arg; err.Error() != msg {
					t.Errorf("${A%s...} error = %q, want %q", op, err, msg)
				}
			}
			if got != want[i] {
				t.Errorf("${A%s...} with env %v = %q, want %q", op, env, got, want[i])
			}
		}
	}
}

// Malformed expressions are errors that give the variable's name, when it is clear where
// it ends, and what is wrong: no default, not the text around it, not a value.
func TestInterpolateInvalid(t *testing.T) {
	const noName = `want a name, then "}" or an operator such as ":-"`
	open := func(name string) string { return name + ` has no closing "}" on its line` }
	bad := func(name string) string { return name + " is not a variable name" }
	const ends = `no closing "}" on its line` // the text may be the end of a password
	env := map[string]string{"A": "hunter2"}
	for in, want := range map[string]string{
		"x ${":                ends,
		"x ${} y":             noName,
		"${:-hunter2}":        noName,
		"${-hunter2}":         noName,
		"${A}${1A} y":         bad("1A"),
		"${A b} y":            noName,
		"${A.b}":              bad("A.b"),
		"${db.password}":      bad("db.password"),
		"${db.pw:-hunter2}":   bad("db.pw"),
		"${db.pw-hunter2}":    bad("db.pw"), // the "-" is the operator
		"${db.pw+hunter2":     bad("db.pw"),
		"${A:b}":              noName,
		"${DB_PW=hunter2}":    noName,
		"${DB_PW hunter2":     noName,
		"$A ${A\nmore}":       ends,
		"${A":                 ends,
		"${DB_PW:-hunter2":    open("DB_PW"),
		"${DB_PW-hunter2 x":   open("DB_PW"),
		"${DB_PW:?hunter2":    open("DB_PW"),
		"${A:-hunter2\ny}":    open("A"), // compose wants it on one line
		"${B:-${A b}}":        noName,
		"${A} ${B:-${A}":      ends, // closed by the inner brace: the default is "${A"
		"${B:-{}} ${A}":       ends, // the byte after a '{' never closes it
		"${" + long + "}":     bad(long[:60] + "..."),
		"${" + long + "$A":    noName,
		"${A_" + long + ":-x": open("A_" + long[:58] + "..."),
	} {
		got, err := interpolateString(in, env)
		if err == nil {
			t.Errorf("interpolate(%q) = %q, want an error", in, got)
			continue
		}
		if want = "invalid variable expression: " + want; err.Error() != want {
			t.Errorf("interpolate(%q) error = %q, want %q", in, err, want)
		}
	}
	for in, want := range map[string]string{"$1": "$1", "$-x": "$-x", "a$": "a$", "$é": "$é", "$A1$A.b": "hunter2.b", "$$${A}": "$hunter2"} {
		if got, err := interpolateString(in, env); err != nil || got != want {
			t.Errorf("interpolate(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

var long = strings.Repeat("9", 200)

// Text full of ${ takes time linear in its size. Scanning to the end of the
// text for each one would take minutes here.
func TestInterpolateManyBraces(t *testing.T) {
	const n = 1 << 20
	if _, err := interpolateString(strings.Repeat("${", n), nil); err == nil {
		t.Error("unclosed ${: want an error")
	}
	if _, err := interpolateString(strings.Repeat("${A:-", n), nil); err == nil {
		t.Error("unclosed ${A:-: want an error")
	}
	tail := strings.Repeat("y", 4*n)
	got, err := interpolateString(strings.Repeat("${A:-x}", n)+tail, nil)
	if want := strings.Repeat("x", n) + tail; err != nil || got != want {
		t.Errorf("%d expressions on one line: error %v, or a wrong text", n, err)
	}
}

func TestParseExternalMappingForm(t *testing.T) {
	data := `
services:
  web:
    image: busybox:1.37
    networks: [ingress, aliased]
    volumes: [data:/var/lib/data, extvol:/var/lib/ext]
networks:
  ingress:
    external: true
  aliased:
    external: {name: real_aliased}
volumes:
  data: {}
  extvol:
    external:
      name: real_extvol
`
	proj, err := ParseCompose([]byte(data), "p")
	if err != nil {
		t.Fatalf("ParseCompose: %v", err)
	}
	if n := proj.Networks["aliased"]; !n.External || n.RealName != "real_aliased" {
		t.Errorf("network aliased = %+v, want external with RealName real_aliased", n)
	}
	if v := proj.Volumes["extvol"]; !v.External || v.RealName != "real_extvol" {
		t.Errorf("volume extvol = %+v, want external with RealName real_extvol", v)
	}
	// Preflight must check the resolved host name, not the compose key.
	got := proj.ExternalNetworksUsed()
	want := []string{"ingress", "real_aliased"}
	if len(got) != len(want) {
		t.Fatalf("ExternalNetworksUsed = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("ExternalNetworksUsed[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestParseComposeWithEnv(t *testing.T) {
	data := `
services:
  web:
    image: nginx:${NGINX_TAG}
    environment:
      TOKEN: ${REG_TOKEN}
      LITERAL: $$notInterpolated
      DEFAULTED: ${ABSENT:-fallback}
`
	proj, err := ParseComposeWithEnv([]byte(data), map[string]string{"NGINX_TAG": "1.27-alpine", "REG_TOKEN": "s3cr3t"}, "t")
	if err != nil {
		t.Fatalf("ParseComposeWithEnv: %v", err)
	}
	web := proj.Services["web"]
	if web.Image != "nginx:1.27-alpine" {
		t.Errorf("image = %q, want interpolated", web.Image)
	}
	if web.Env["TOKEN"] != "s3cr3t" {
		t.Errorf("TOKEN = %q, want s3cr3t", web.Env["TOKEN"])
	}
	if web.Env["LITERAL"] != "$notInterpolated" {
		t.Errorf("LITERAL = %q, want escaped $$", web.Env["LITERAL"])
	}
	if web.Env["DEFAULTED"] != "fallback" {
		t.Errorf("DEFAULTED = %q, want fallback", web.Env["DEFAULTED"])
	}
}

func TestShellEnvOverridesDotEnv(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TAG=from-dotenv\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	compose := "services:\n  a:\n    image: img:${TAG}\n"
	if err := os.WriteFile(filepath.Join(dir, "dc.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}

	proj, err := ParseComposeFile(filepath.Join(dir, "dc.yml"), "t")
	if err != nil {
		t.Fatalf("ParseComposeFile: %v", err)
	}
	want := "img:from-dotenv"
	if os.Getenv("TAG") != "" { // process env wins if this test env has TAG
		want = "img:" + os.Getenv("TAG")
	}
	if proj.Services["a"].Image != want {
		t.Errorf("image = %q, want %q", proj.Services["a"].Image, want)
	}
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "# comment\nPLAIN=value\nQUOTED=\"double quoted\"\nSINGLE='single'\nEMPTY=\nMALFORMED ignored\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := LoadDotEnv(path)
	if err != nil {
		t.Fatalf("LoadDotEnv: %v", err)
	}
	if env["PLAIN"] != "value" || env["QUOTED"] != "double quoted" || env["SINGLE"] != "single" || env["EMPTY"] != "" {
		t.Errorf("env = %+v", env)
	}
	if _, ok := env["MALFORMED ignored"]; ok {
		t.Errorf("malformed line should be skipped: %+v", env)
	}
}

func TestLoadDotEnvMissingIsNotError(t *testing.T) {
	env, err := LoadDotEnv(filepath.Join(t.TempDir(), "nope.env"))
	if err != nil || len(env) != 0 {
		t.Errorf("missing .env: env=%v err=%v, want empty/nil", env, err)
	}
}

func TestExternalNetworksUsed(t *testing.T) {
	data := `
services:
  web:
    image: nginx:1.27-alpine
    networks: [ingress]
  db:
    image: busybox:1.37
    networks: [internal]
networks:
  ingress:
    external: true
  internal: {}
  unused:
    external: true
`
	proj, err := ParseCompose([]byte(data), "t")
	if err != nil {
		t.Fatalf("ParseCompose: %v", err)
	}
	got := proj.ExternalNetworksUsed()
	if len(got) != 1 || got[0] != "ingress" {
		t.Errorf("ExternalNetworksUsed() = %v, want [ingress]", got)
	}
	if !proj.Networks["ingress"].External {
		t.Error("ingress should be external")
	}
}

// compose dotenv rules (C2).
func TestParseDotEnvComposeRules(t *testing.T) {
	t.Setenv("SEAGULL_TEST_PROC", "proc")
	data := `
export EXP=bar
TAG=1.27.1  # pinned
HASH=a#b
BASE=http://h
URL=${BASE}/y
BARE=$BASE/z
DQ="${BASE}\tq\"x\\" # c
SQ='${BASE} # lit'
PROC=${SEAGULL_TEST_PROC}-x
SEAGULL_TEST_PROC=file
AFTER=$SEAGULL_TEST_PROC
LATER=${NOPE:-def}
ESC="p\$ss"
`
	got := ParseDotEnv([]byte(data))
	want := map[string]string{
		"EXP":               "bar",
		"TAG":               "1.27.1",
		"HASH":              "a#b",
		"BASE":              "http://h",
		"URL":               "http://h/y",
		"BARE":              "http://h/z",
		"DQ":                "http://h\tq\"x\\",
		"SQ":                "${BASE} # lit",
		"PROC":              "proc-x",
		"SEAGULL_TEST_PROC": "file",
		"AFTER":             "proc", // process env wins over the file
		"LATER":             "def",
		"ESC":               "p$ss", // \$ is a literal $
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("keys = %v", got)
	}
}

// A null mapping value in environment: takes the env value, or is left out
// (compose); in labels it is "".
func TestEnvironmentMappingNull(t *testing.T) {
	t.Setenv("SEAGULL_TEST_SET", "v")
	proj, err := ParseComposeWithEnv([]byte(`
services:
  web:
    image: x
    environment:
      SEAGULL_TEST_SET:
      SEAGULL_TEST_UNSET:
      N: 3
    labels:
      flag:
`), nil, "p")
	if err != nil {
		t.Fatal(err)
	}
	web := proj.Services["web"]
	if _, ok := web.Env["SEAGULL_TEST_UNSET"]; ok || web.Env["SEAGULL_TEST_SET"] != "v" || web.Env["N"] != "3" {
		t.Errorf("env = %v", web.Env)
	}
	if v, ok := web.Labels["flag"]; !ok || v != "" {
		t.Errorf("labels = %v", web.Labels)
	}
}

// Merge keys keep working in environment and labels; nulls inside an
// anchored mapping follow the null rules, explicit keys win (D1).
func TestEnvironmentMergeKeys(t *testing.T) {
	t.Setenv("SEAGULL_TEST_SET", "v")
	proj, err := ParseComposeWithEnv([]byte(`
x-env: &env
  A: "1"
  SEAGULL_TEST_SET:
  SEAGULL_TEST_UNSET:
  OVER:
x-labels: &labels
  team: core
  flag:
services:
  web:
    image: x
    environment:
      <<: *env
      C: "3"
      OVER: explicit
    labels:
      <<: *labels
      extra: "y"
`), nil, "p")
	if err != nil {
		t.Fatal(err)
	}
	web := proj.Services["web"]
	_, unset := web.Env["SEAGULL_TEST_UNSET"]
	if web.Env["A"] != "1" || web.Env["C"] != "3" || web.Env["OVER"] != "explicit" || web.Env["SEAGULL_TEST_SET"] != "v" || unset {
		t.Errorf("env = %v", web.Env)
	}
	if v, ok := web.Labels["flag"]; !ok || v != "" || web.Labels["team"] != "core" || web.Labels["extra"] != "y" {
		t.Errorf("labels = %v", web.Labels)
	}
}

// Merge-key precedence comes from the YAML decoder: in `<<: [*a, *b]` the
// earlier source wins, nested merges resolve, nulls stay null.
func TestEnvironmentMergePrecedence(t *testing.T) {
	t.Setenv("SEAGULL_TEST_SET", "v")
	for order, want := range map[string]string{"[*a, *b]": "a", "[*b, *a]": "b"} {
		proj, err := ParseComposeWithEnv([]byte(`
x-a: &a
  K: a
  SEAGULL_TEST_SET:
  N: 5
x-b: &b
  K: b
  SEAGULL_TEST_SET: fromb
  B: true
x-n: &n
  <<: *a
  NEST: deep
services:
  web:
    image: x
    environment:
      <<: `+order+`
    labels:
      <<: *n
`), nil, "p")
		if err != nil {
			t.Fatal(err)
		}
		web := proj.Services["web"]
		if web.Env["K"] != want || web.Env["N"] != "5" || web.Env["B"] != "true" {
			t.Errorf("%s: env = %v, want K=%s", order, web.Env, want)
		}
		wantSet := "v" // null in a: from the environment
		if want == "b" {
			wantSet = "fromb"
		}
		if web.Env["SEAGULL_TEST_SET"] != wantSet {
			t.Errorf("%s: SEAGULL_TEST_SET = %q, want %q", order, web.Env["SEAGULL_TEST_SET"], wantSet)
		}
		if web.Labels["NEST"] != "deep" || web.Labels["K"] != "a" {
			t.Errorf("%s: labels = %v", order, web.Labels)
		}
		if v, ok := web.Labels["SEAGULL_TEST_SET"]; !ok || v != "" {
			t.Errorf("%s: null label = %q, %v", order, v, ok)
		}
	}
}
