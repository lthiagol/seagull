package sync

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

const viewCompose = `# app stack
services:
  web:
    image: nginx:${TAG}
    environment:
      DB_HOST: db
      DB_PASSWORD: literal-hunter2
      DSN: postgres://admin:urlpass9@db/app
      API: "${API_KEY}"
    command: ["sh", "-c", "run --token tok-xyz9 --mode=fast"]
  db:
    image: postgres:16 # password=commentpw7
    environment:
      - POSTGRES_PASSWORD=${DB_PASS}
      - GREETING='hello'
`

func TestRenderComposeMasksSecrets(t *testing.T) {
	t.Setenv("TAG", "1.27")
	t.Setenv("API_KEY", "envkey-abc7")
	fileEnv := map[string]string{"DB_PASS": "filesecret-42"}
	out, _, err := RenderCompose([]byte(viewCompose), fileEnv, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"literal-hunter2", "urlpass9", "envkey-abc7", "filesecret-42", "tok-xyz9", "commentpw7"} {
		if strings.Contains(out, secret) {
			t.Errorf("secret %q leaked:\n%s", secret, out)
		}
	}
	for _, want := range []string{"nginx:1.27", "DB_HOST: db", "POSTGRES_PASSWORD=***", "postgres://***", "# app stack", "GREETING='hello'"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered lacks %q:\n%s", want, out)
		}
	}
}

func TestMaskedEnvPrecedence(t *testing.T) {
	env := MaskedEnv(map[string]string{"TAG": "from-file", "EMPTY": "", "X": "x"},
		[]string{"TAG=from-proc", "MY_SECRET=s", "PLAIN=p"})
	want := map[string]string{"TAG": "from-proc", "EMPTY": "", "X": "***", "MY_SECRET": "***", "PLAIN": "p"}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
}

func TestRenderComposeMarks(t *testing.T) {
	t.Setenv("TAG", "1")
	items := []model.DiffItem{
		{Service: "web", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "image"}, {Field: "env", Keys: []string{"DB_PASSWORD"}}, {Field: "ports"}}},
		{Service: "db", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "command"}}},
		{Service: "gone", Type: model.DiffRemove, Changes: []model.FieldChange{{Field: "image"}}},
		{Service: "db", Type: model.DiffStart},
	}
	out, marks, err := RenderCompose([]byte(viewCompose), map[string]string{"DB_PASS": "filesecret-42"}, items)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	lineOf := func(prefix string) int {
		for i, l := range lines {
			if strings.HasPrefix(l, prefix) {
				return i + 1
			}
		}
		t.Fatalf("no line %q in\n%s", prefix, out)
		return 0
	}
	want := []model.ComposeMark{
		{Line: lineOf("  web:"), Service: "web"},
		{Line: lineOf("    image: nginx"), Service: "web", Field: "image"},
		{Line: lineOf("    environment:"), Service: "web", Field: "env"},
		{Line: lineOf("  db:"), Service: "db"},
	}
	if len(marks) != len(want) {
		t.Fatalf("marks = %+v, want %+v", marks, want)
	}
	for i := range want {
		if marks[i] != want[i] {
			t.Errorf("mark %d = %+v, want %+v", i, marks[i], want[i])
		}
	}
	for _, m := range marks {
		if strings.Contains(m.Service+m.Field, "filesecret") {
			t.Error("secret in marks")
		}
	}
}

func TestRenderComposeRequiredVar(t *testing.T) {
	if _, _, err := RenderCompose([]byte("services:\n  a:\n    image: x:${NOPE_UNSET_Q:?need it}\n"), nil, nil); err == nil {
		t.Error("missing required variable rendered without error")
	}
}

// TestRenderComposeArgvRuleOnlyOnArgv: an env list item ending in a secret
// NAME= does not mask the next item; a command list still masks the value
// after a secret flag.
func TestRenderComposeArgvRuleOnlyOnArgv(t *testing.T) {
	src := "services:\n  a:\n    image: x\n    environment:\n      - API_KEY=${API_KEY_UNSET_Q}\n      - LOG_LEVEL=debug\n    command: [\"--password\", \"hunter2x\"]\n    healthcheck:\n      test: [\"CMD\", \"--token\", \"tok9q\"]\n"
	out, _, err := RenderCompose([]byte(src), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "LOG_LEVEL=debug") {
		t.Errorf("env item over-masked:\n%s", out)
	}
	if strings.Contains(out, "hunter2x") || strings.Contains(out, "tok9q") {
		t.Errorf("argv secret leaked:\n%s", out)
	}
}

// TestRenderComposeArgvThroughAliases: an argv key reached through an
// alias, an alias chain or a merge key still masks the value after a secret
// flag; the value comes from a non-secret-named process var.
func TestRenderComposeArgvThroughAliases(t *testing.T) {
	t.Setenv("PLAINVAL", "leakme-77q")
	cases := map[string]string{
		"alias":                  "x-cmd: &cmd [\"--password\", \"${PLAINVAL}\"]\nservices:\n  a:\n    image: x\n    command: *cmd\n",
		"alias-chain":            "x-cmd: &cmd [\"--password\", \"${PLAINVAL}\"]\nx-two: &two\n  c: *cmd\nservices:\n  a:\n    image: x\n    command: *cmd\n    entrypoint: *cmd\n",
		"merge":                  "x-base: &base\n  image: x\n  command: [\"--password\", \"${PLAINVAL}\"]\nservices:\n  a:\n    <<: *base\n",
		"merge-list-healthcheck": "x-hc: &hc\n  healthcheck:\n    test: [\"CMD\", \"--token\", \"${PLAINVAL}\"]\nx-img: &img\n  image: x\nservices:\n  a:\n    <<: [*img, *hc]\n",
		"healthcheck-alias":      "x-t: &t [\"CMD\", \"--token\", \"${PLAINVAL}\"]\nservices:\n  a:\n    image: x\n    healthcheck:\n      test: *t\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			out, _, err := RenderCompose([]byte(src), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "leakme-77q") {
				t.Errorf("leaked:\n%s", out)
			}
		})
	}
}

// TestRenderComposeExpandsAliases: aliases and merge keys are expanded
// before masking, so no alias shape shows a value its use site hides.
func TestRenderComposeExpandsAliases(t *testing.T) {
	t.Setenv("PLAINVAL", "leakme-77q")
	t.Setenv("PLAINUSR", "bob:leakpw-55")
	cases := map[string]string{
		"argv-item-alias":   "x-pw: &pw ${PLAINVAL}\nservices:\n  a:\n    image: x\n    command: [\"--password\", *pw]\n",
		"argv-user-alias":   "x-u: &u ${PLAINUSR}\nservices:\n  a:\n    image: x\n    command: [\"curl\", \"-u\", *u]\n",
		"secret-key-alias":  "x-pw: &pw ${PLAINVAL}\nservices:\n  a:\n    image: x\n    environment:\n      DB_PASSWORD: *pw\n",
		"nested-anchors":    "x-a: &a\n  inner: &in ${PLAINVAL}\nx-b: &b\n  ref: *a\nservices:\n  a:\n    image: x\n    environment:\n      API_TOKEN: *in\n",
		"merge-then-alias":  "x-pw: &pw ${PLAINVAL}\nx-base: &base\n  command: [\"--password\", *pw]\nservices:\n  a:\n    <<: *base\n    image: x\n",
		"merge-list-hc":     "x-hc: &hc\n  healthcheck:\n    test: [\"CMD\", \"--token\", \"${PLAINVAL}\"]\nx-img: &img\n  image: x\nservices:\n  a:\n    <<: [*img, *hc]\n",
		"command-alias-seq": "x-cmd: &cmd [\"--password\", \"${PLAINVAL}\"]\nservices:\n  a:\n    image: x\n    command: *cmd\n",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			out, _, err := RenderCompose([]byte(src), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "leakme-77q") || strings.Contains(out, "leakpw-55") || strings.Contains(out, "&") || strings.Contains(out, "*pw") {
				t.Errorf("leaked or not expanded:\n%s", out)
			}
		})
	}
}

// TestRenderComposeMergeOrder: explicit keys win over merged ones, and an
// earlier merge source wins over a later one.
func TestRenderComposeMergeOrder(t *testing.T) {
	src := "x-a: &a\n  image: from-a\n  restart: always\nx-b: &b\n  image: from-b\n  restart: no-b\n  hostname: hb\nservices:\n  s:\n    <<: [*a, *b]\n    restart: explicit\n"
	out, _, err := RenderCompose([]byte(src), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := out[strings.Index(out, "services:"):]
	for _, want := range []string{"image: from-a", "restart: explicit", "hostname: hb"} {
		if !strings.Contains(svc, want) {
			t.Errorf("service lacks %q:\n%s", want, svc)
		}
	}
	if strings.Contains(svc, "from-b") || strings.Contains(svc, "always") || strings.Contains(svc, "<<") {
		t.Errorf("merge order wrong:\n%s", svc)
	}
}

// TestRenderComposeAliasBomb: exponential aliases and cycles fail fast with
// an error, never a partial render.
func TestRenderComposeAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 10; i++ {
		fmt.Fprintf(&b, "a%d: &a%d [", i, i)
		for j := 0; j < 10; j++ {
			if j > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "*a%d", i-1)
		}
		b.WriteString("]\n")
	}
	b.WriteString("services:\n  s:\n    image: x\n")
	start := time.Now()
	out, _, err := RenderCompose([]byte(b.String()), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "too large") || out != "" {
		t.Errorf("bomb rendered: err %v, %d bytes", err, len(out))
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("bomb took %v", time.Since(start))
	}
	for _, cyc := range []string{"a: &a [*a]\nservices:\n  s:\n    image: x\n", "a: &a {command: *a}\nservices:\n  s:\n    image: x\n"} {
		if _, _, err := RenderCompose([]byte(cyc), nil, nil); err == nil {
			t.Errorf("cycle rendered: %q", cyc)
		}
	}
}

// TestRenderComposeMarksAfterExpansion: marks point at the expanded
// document's lines (a merged-in field marks its own line).
func TestRenderComposeMarksAfterExpansion(t *testing.T) {
	src := "x-base: &base\n  image: nginx:1\n  restart: always\nservices:\n  web:\n    <<: *base\n    ports: [\"80:80\"]\n"
	items := []model.DiffItem{{Service: "web", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "image"}, {Field: "ports"}}}}
	out, marks, err := RenderCompose([]byte(src), nil, items)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	for _, m := range marks {
		l := strings.TrimSpace(lines[m.Line-1])
		want := map[string]string{"": "web:", "image": "image: nginx:1", "ports": "ports:"}[m.Field]
		if !strings.HasPrefix(l, want) {
			t.Errorf("mark %+v on %q, want %q\n%s", m, l, want, out)
		}
	}
	if len(marks) != 3 {
		t.Errorf("marks = %+v\n%s", marks, out)
	}
}

// TestRenderComposeU24Shapes: the Compose tab masks packed tool flags, cookie
// headers and quoted -u spans, in string and list commands alike.
func TestRenderComposeU24Shapes(t *testing.T) {
	src := `services:
  db:
    image: mysql
    command: mysqldump -uroot -pmy-SECRET1 app
    healthcheck:
      test: ["CMD", "curl", "-H", "Cookie: sid=SECRET2", "-u", "'us", "er:SECRET3'"]
  cache:
    image: redis
    command: ["redis-cli", "-a", "SECRET4", "-p", "6379"]
  web:
    image: curl
    command: ["curl", "-H", "Authorization:", "Bearer", "SECRET5", "sh", "-c", "true;mysql -pSECRET6"]
`
	out, _, err := RenderCompose([]byte(src), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "SECRET") {
		t.Errorf("secret leaked:\n%s", out)
	}
	for _, want := range []string{"mysqldump -uroot -p***", "redis-cli", "6379"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered lacks %q:\n%s", want, out)
		}
	}
}

// TestRenderComposeMarksCreate: a service to be created marks its key line and no field;
// a start and a remove mark nothing.
func TestRenderComposeMarksCreate(t *testing.T) {
	_, marks, err := RenderCompose([]byte("services:\n  db:\n    image: a\n  web:\n    image: b\n  job:\n    image: c\n"), nil, []model.DiffItem{
		{Service: "web", Type: model.DiffCreate, Image: "b"}, {Service: "db", Type: model.DiffStart},
		{Service: "job", Type: model.DiffRemove}, {Service: "gone", Type: model.DiffCreate}})
	if want := []model.ComposeMark{{Line: 4, Service: "web"}}; err != nil || !slices.Equal(marks, want) {
		t.Errorf("marks = %+v (%v), want %+v", marks, err, want)
	}
}
