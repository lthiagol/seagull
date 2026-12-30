package tui

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// masked is a diff as a mask shows it.
func masked(mask interface{ line(string) string }, diff string) string {
	lines := strings.Split(diff, "\n")
	for i, ln := range lines {
		lines[i] = mask.line(ln)
	}
	return strings.Join(lines, "\n")
}

// marked is text as the lines of a diff with one marker.
func marked(mark, text string) string { return mark + strings.ReplaceAll(text, "\n", "\n"+mark) }

// TestComposeMask: what shows of a compose file's diff. in is the text of one side.
func TestComposeMask(t *testing.T) {
	const web = "services:\n  web:\n"
	for _, c := range []struct{ name, in, want string }{
		{"harmless", web + "    image: nginx:1.28\n    user: \"1000:1000\"\n    ports:\n      - \"8080:80\"\n      - 81:81/tcp\n    init: true",
			web + "    image: nginx:1.28\n    user: \"1000:1000\"\n    ports:\n      - \"8080:80\"\n      - 81:81/tcp\n    init: true"},
		{"list at the key's column", web + "    volumes:\n    - ./a:/a:ro\n    restart: always", web + "    volumes:\n    - ./a:/a:ro\n    restart: always"},
		{"no key above", "    image: nginx:1.28\n    restart: always\n      - \"80:80\"\n    build: .", "    image: nginx:1.28\n    restart: always\n      ***\n    build: ***"},
		{"item of a key above the hunk", "      - \"80:80\"\n        x: y\n    image: a", "      - ***\n        ***\n    image: a"},
		{"digest", "    image: a/b:1@sha256:00ff", "    image: a/b:1@sha256:00ff"},
		{"variable", "    image: a/b:${TAG:-1.2}", "    image: a/b:${TAG:-1.2}"},
		{"secret variable", "    image: a/b:${TOKEN:-abc}", "    image: ***"},
		{"option", "    volumes:\n      - a:/b:password=abc", "    volumes:\n      - ***"},
		{"user info", "    image: https://bob:a/bc@host/x", "    image: https://***@host/x"},
		{"user info without a scheme", "    image: bob:abc@host/x", "    image: ***"},
		{"comment", "    # was abc\n    image: a # abc\n    user: \"b\" # abc", "    # ***\n    image: a # ***\n    user: \"b\" # ***"},
		{"environment", web + "    environment:\n      DB_PASSWORD: abc\n      user: abc\n      EMPTY:\n    image: a",
			web + "    environment:\n      DB_PASSWORD: ***\n      user: ***\n      EMPTY:\n    image: a"},
		{"environment items", "    environment:\n      - A=abc\n      - \"B=a b\"\n      - abc\n      - 'C=abc'", "    environment:\n      - A=***\n      - \"B=***\"\n      - ***\n      - 'C=***'"},
		{"environment above the hunk", "      DB_HOST: abc\n      user: abc\n    user: bob", "      DB_HOST: ***\n      user: ***\n    user: bob"},
		{"labels", "    labels:\n      a.b/c: abc\n    build:\n      context: abc\n      args:\n        - X=abc", "    labels:\n      a.b/c: ***\n    build:\n      context: ***\n      args:\n        - X=***"},
		{"names under x-", "x-a:\n  image: abc\n  b:\n    user: abc\nname: demo", "x-a:\n  image: ***\n  b:\n    user: ***\nname: demo"},
		{"x- above the hunk", "    x-a:\n      image: abc", "    x-a:\n      image: ***"},
		{"secrets", "secrets:\n  name:\n    name: abc\nnetworks:\n  front:\n    driver: bridge\n    driver_opts:\n      name: abc",
			"secrets:\n  name:\n    name: ***\nnetworks:\n  front:\n    driver: bridge\n    driver_opts:\n      name: ***"},
		{"logging", web + "    logging:\n      driver: json-file\n      options:\n        name: abc", web + "    logging:\n      driver: json-file\n      options:\n        name: ***"},
		{"command", "    command: serve\n    entrypoint: ./run.sh serve", "    command: serve\n    entrypoint: ./run.sh serve"},
		{"command with a flag", "    command: serve --token abc # abc\n    entrypoint: \"a b c\"", "    command: serve *** # ***\n    entrypoint: \"a ***\""},
		{"command that starts with a value", "    command: PASS=abc serve\n    entrypoint: -pabc", "    command: ***\n    entrypoint: ***"},
		{"command items", "    command:\n      - redis-server\n      - --requirepass\n      - abc\n    entrypoint:\n    - a b", "    command:\n      - redis-server\n      - ***\n      - ***\n    entrypoint:\n    - ***"},
		{"healthcheck", web + "    healthcheck:\n      test: curl -u bob:abc x\n      interval: 5s\n      disable: abc", web + "    healthcheck:\n      test: curl ***\n      interval: 5s\n      disable: ***"},
		{"depends_on", web + "    depends_on:\n      db:\n        condition: service_healthy\n        image: abc\n  db:\n    depends_on:\n      - web",
			web + "    depends_on:\n      db:\n        condition: service_healthy\n        image: ***\n  db:\n    depends_on:\n      - web"},
		{"deploy", web + "    deploy:\n      replicas: 2\n      mode: abc\n      resources:\n        limits:\n          cpus: '0.5'\n          memory: abc\n    ulimits:\n      nofile: 1024\n      x: abc",
			web + "    deploy:\n      replicas: 2\n      mode: ***\n      resources:\n        limits:\n          cpus: '0.5'\n          memory: ***\n    ulimits:\n      nofile: 1024\n      x: ***"},
		{"block", "    hostname: |\n      abc\n\n      image: abc\n    image: a", "    hostname: ***\n      ***\n\n      ***\n    image: a"},
		{"value on the next line", "    image:\n      abc\n    restart: always", "    image:\n      ***\n    restart: always"},
		{"anchors", "x-a: &a\n  image: abc\nservices:\n  web:\n    <<: *a\n    image: *b\n    user: &c abc", "x-a: ***\n  ***\nservices:\n  web:\n    <<: ***\n    image: ***\n    user: ***"},
		{"flow on one line", "    ports: [\"80:80\"]\n    image: a", "    ports: [\"80:80\"]\n    image: a"},
		{"long volumes and ports", web + "    volumes:\n      - type: bind\n        source: ./a\n        target: /a\n        read_only: true\n        bind:\n          source: hunter2\n    ports:\n      - target: 80\n        published: \"8080\"\n        x: hunter2\n    mem_limit: 512m\n    environment:\n      - source: hunter2",
			web + "    volumes:\n      - type: bind\n        source: ./a\n        target: /a\n        read_only: true\n        bind:\n          source: ***\n    ports:\n      - target: 80\n        published: \"8080\"\n        x: ***\n    mem_limit: 512m\n    environment:\n      - source: ***"},
		{"flow lists", web + "    ports: [ '80:80', 81:81/tcp ]\n    depends_on: [db, cache]\n    volumes: [\"a:/a\", \"password=x\"]\n    dns: [a b]\n    tmpfs: [[a]]\n    cap_add: [a] # hunter2\n    command: [\"serve\"]\n    environment: [A=b]\n    expose: [80, {a: b}]\n    hostname: [bob:x@y]",
			web + "    ports: [ '80:80', 81:81/tcp ]\n    depends_on: [db, cache]\n    volumes: ***\n    dns: ***\n    tmpfs: ***\n    cap_add: ***\n    command: ***\n    environment: ***\n    expose: ***\n    hostname: ***"},
		{"flow list under a key of its own place", "services:\n  web:\n    environment:\n      ports: [hunter2]", "services:\n  web:\n    environment:\n      ports: ***"},
		{"open flow", "    ports: [\"80:80\",\n  image: abc]\n    image: a", "    ports: ***\n  ***\n    ***"},
		{"open quote", "    image: \"a\nimage: abc\"\n    image: a", "    image: ***\n***\n    ***"},
		{"open quote under an anchor", "x: &a\n  y: \"a\nimage: abc\"", "x: ***\n  ***\n***"},
		{"CR", "    image: a\r\n    image: b", "    ***\n    ***"},
		{"tab", "    image: a\n\timage: b\n    image: c", "    image: a\n***\n    ***"},
		{"a document", "---\nname: a", "---\nname: a"},
	} {
		for _, mark := range []string{"+", "-", " "} {
			if got := masked(&composeMask{}, marked(mark, c.in)); got != marked(mark, c.want) {
				t.Errorf("%s, %q:\n%s\nwant:\n%s", c.name, mark, got, marked(mark, c.want))
			}
		}
	}
	for _, c := range []struct{ name, in, want string }{
		{"each side has its key", "-    environment:\n+    ports:\n       - \"80:80\"\n+      - 81:81\n-      - 81:81", "-    environment:\n+    ports:\n       ***\n+      - 81:81\n-      - ***"},
		{"next hunk", "+    image: \"a\n@@ -9 +9 @@\n+    image: b\n... 3 more lines", "+    image: ***\n@@ -9 +9 @@\n+    image: b\n... 3 more lines"},
	} {
		if got := masked(&composeMask{}, c.in); got != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
	for p, want := range map[string]bool{"compose.yaml": true, "a/docker-compose.Prod.YML": true, "own/stack.yml": true, "own/stack.yml.bak": true, "docker-compose.yml.bak": true, "compose.yaml.old": true, "stack.yml": false, "compose.md": false, "compose/x.yaml": false} {
		if composeFile(p, "own/stack.yml") != want {
			t.Errorf("composeFile(%q) = %v", p, !want)
		}
	}
}

// secretMark stands in every place of a generated file where a value is not known to be harmless.
const secretMark = "hunter2"

// underMark stands for the value of a harmless name under another key ("environment:" with
// "user: x"). A hunk that starts below that key cannot tell it from the harmless one.
const underMark = "hunter3"

// composeGen writes a compose file, each choice from the next byte of data.
type composeGen struct {
	data  []byte
	lines []string
}

func (g *composeGen) pick(n int) int {
	if len(g.data) == 0 {
		return 0
	}
	b := int(g.data[0])
	g.data = g.data[1:]
	return b % n
}

func (g *composeGen) add(col int, text string) {
	for i, ln := range strings.Split(text, "\n") {
		if i > 0 && ln != "" && ln[0] == '^' { // a line that ignores the indent
			g.lines = append(g.lines, ln[1:])
			continue
		}
		g.lines = append(g.lines, strings.Repeat(" ", col)+ln)
	}
}

// secret writes key with a value that is a secret, in one of the forms of YAML.
func (g *composeGen) secret(col int, key string) {
	forms := []string{
		"%s: hunter2", "%s: \"hunter2\"", "%s: 'it''s hunter2'", "%s: x # hunter2", "%s: !!str hunter2", "%s: &pw hunter2",
		"%s: |\n  hunter2\n\n  foo: hunter2\n    - hunter2\n  A=hunter2", "%s: >-\n  don't\n  hunter2", "%s: |2-\n    hunter2\n  \"hunter2",
		"%s:\n  hunter2", "%s:\n  \"a\n  hunter2\"", "%s: a\n  hunter2\n  hunter2", "%s: \"a\n  foo: hunter2\n  hunter2\"", "%s: \"a\n^hunter2\"",
		"%s: 'a\n^foo: hunter2'", "%s: {a: 1, password:\n  hunter2}", "%s: {a: hunter2}", "%s: [a, 'hunter2']", "%s: [\n  \"]\", image,\n  hunter2\n]",
		"%s:\n  - hunter2\n  - a: hunter2\n    image: hunter3", "%s:\n- hunter2\n- \"a\n  hunter2\"", "%s:\n  -\n    hunter2\n  - - hunter2", "%s:\n  - |\n    hunter2\n  - &x hunter2",
		"%s:\n  image: hunter3\n  user:\n    name: hunter3", "%s: https://bob:hunter2@host/x", "%s: \"\\\"\n  hunter2\"", "# hunter2\n%s: x",
		"%s:\n  # hunter2\n  A_B: hunter2", "%s: &a\n  b: \"x\n^hunter2\"", "%s:\thunter2", "%s: hunter2\r", "\"%s\": hunter2", "%s: ${X:-hunter2}",
	}
	g.add(col, strings.ReplaceAll(forms[g.pick(len(forms))], "%s", key))
}

func (g *composeGen) one(of ...string) string { return of[g.pick(len(of))] }

// service writes keys of a service at col.
func (g *composeGen) service(col, step int) {
	deep := strings.Repeat(" ", step)
	for range 1 + g.pick(6) {
		switch g.pick(9) {
		case 0:
			g.add(col, g.one("image: nginx:1", "user: \"1000\"", "ports:\n"+deep+"- \"80:80\"", "volumes:\n- ./a:/a", "init: true # hunter2", "ports: [\"80:80\"]", "networks:\n"+deep+"a:\n"+deep+deep+"x: hunter2"))
		case 1:
			g.add(col, g.one("environment:", "labels:"))
			for range 1 + g.pick(4) {
				g.secret(col+step, g.one("DB_PASSWORD", "INNOCENT", "a.b", "TLS_KEY"))
			}
		case 2:
			g.add(col, "environment:")
			for range 1 + g.pick(4) {
				g.add(col+step, g.one("- A=hunter2", "- \"A=hunter2\"", "- 'A=a\n  hunter2'", "- A=a\n  hunter2", "- \"A=a\n^hunter2\"", "- hunter2", "- ! hunter2", "- A=b # hunter2", "- >\n  A=hunter2"))
			}
		case 3:
			g.add(col, g.one("command: ", "entrypoint: ", "healthcheck:\n"+deep+"test: ")+
				g.one("redis-server --requirepass hunter2", "mysqladmin -phunter2 ping", "\"curl -u bob:hunter2 x\"", "[\"a\", \"--password\", \"hunter2\"]", "A=hunter2 x", "a b hunter2", "a=hunter2", "|\n"+deep+deep+"a hunter2", "a\n"+deep+deep+"hunter2"))
		case 4:
			g.add(col, g.one("command:", "entrypoint:"))
			g.add(col+g.pick(2)*step, g.one("- a", "- \"a\"", "- hunter2 x")+"\n- --password\n"+g.one("- hunter2", "- \"hunter2\"", "- |\n  hunter2", "- a\n  hunter2"))
		case 5:
			g.secret(col, g.one("env_file", "secrets", "configs", "build", "x-a", "sysctls", "unknown_key", "annotations"))
		case 6:
			g.add(col, "build:\n"+deep+"context: hunter2\n"+deep+"args:")
			g.secret(col+2*step, "ARG")
		case 7:
			g.add(col, "deploy:\n"+deep+"replicas: 2\n"+deep+"mode: hunter2\n"+deep+"labels:")
			g.secret(col+2*step, "a.b")
		case 8:
			g.add(col, "logging:\n"+deep+"driver: json-file\n"+deep+"options:")
			g.secret(col+2*step, "gelf-address")
		}
	}
}

func (g *composeGen) file() []string {
	step := 2 + 2*g.pick(2)
	if g.pick(2) == 1 {
		g.secret(0, g.one("x-common", "version", "secrets", "configs"))
	}
	g.add(0, "services:")
	for i := range 1 + g.pick(3) {
		g.add(step, fmt.Sprintf("s%d:", i))
		g.service(2*step, step)
	}
	if g.pick(2) == 1 {
		g.add(0, "networks:")
		g.add(step, "front:\n"+strings.Repeat(" ", step)+"driver: bridge")
		g.secret(2*step, "driver_opts")
	}
	return g.lines
}

// checkComposeCuts: no line shows the mark, wherever a hunk starts, for a file written from
// data that is all added, all context, or that differs from one written from other.
func checkComposeCuts(t *testing.T, data, other []byte) {
	t.Helper()
	was, is := (&composeGen{data: other}).file(), (&composeGen{data: data}).file()
	var diff []string
	n, m := 0, 0
	for n < min(len(was), len(is)) && was[n] == is[n] {
		n++
	}
	for m < min(len(was), len(is))-n && was[len(was)-1-m] == is[len(is)-1-m] {
		m++
	}
	put := func(mark string, lines []string) {
		for _, ln := range lines {
			diff = append(diff, mark+ln)
		}
	}
	put(" ", is[:n])
	put("-", was[n:len(was)-m])
	put("+", is[n:len(is)-m])
	put(" ", is[len(is)-m:])
	for _, lines := range [][]string{strings.Split(marked("+", strings.Join(is, "\n")), "\n"), strings.Split(marked(" ", strings.Join(is, "\n")), "\n"), diff} {
		for cut := range lines {
			var mask composeMask
			for i, ln := range lines[cut:] {
				if got := mask.line(ln); strings.Contains(got, secretMark) || cut == 0 && strings.Contains(got, underMark) {
					t.Fatalf("cut at line %d, line %d shows %q:\n%s", cut, cut+i, got, strings.Join(lines[cut:], "\n"))
				}
			}
		}
	}
}

func TestComposeMaskHidesAll(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for range 1000 {
		data, other := make([]byte, 120), make([]byte, 120)
		rnd.Read(data)
		copy(other, data)
		rnd.Read(other[rnd.Intn(len(other)):])
		checkComposeCuts(t, data, other)
	}
}

func FuzzComposeMaskCuts(f *testing.F) {
	f.Add([]byte{1, 1, 0, 3, 2}, []byte{1, 1, 0, 4})
	f.Fuzz(func(t *testing.T, data, other []byte) {
		if len(data)+len(other) > 400 {
			t.Skip()
		}
		checkComposeCuts(t, data, other)
	})
}

// FuzzComposeMaskYAML: of any text, the mask hides what the YAML parser finds to be a value
// under none of the keys whose values may show.
func FuzzComposeMaskYAML(f *testing.F) {
	rnd := rand.New(rand.NewSource(2))
	for range 60 {
		data := make([]byte, 60)
		rnd.Read(data)
		f.Add(strings.Join((&composeGen{data: data}).file(), "\n"))
	}
	f.Add("a : \"x\nimage: hunter2\"")
	f.Add("? a\n: \"x\nimage: hunter2\"")
	f.Add("a:\n  - # x\n    \"b\nimage: hunter2\"")
	f.Add("a: [b'[', '\nimage: hunter2']")
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 4096 || !strings.Contains(text, secretMark) {
			t.Skip()
		}
		var root, more yaml.Node
		dec := yaml.NewDecoder(bytes.NewReader([]byte(text)))
		if dec.Decode(&root) != nil || dec.Decode(&more) == nil {
			t.Skip()
		}
		if markedValues(&root) != strings.Count(text, secretMark) {
			t.Skip() // one is in a comment, in a name, or where it may show
		}
		if got := masked(&composeMask{}, marked("+", text)); strings.Contains(got, secretMark) {
			t.Fatalf("shows the mark:\n%s\nof:\n%q", got, text)
		}
	})
}

// markedValues counts the marks in the values of n that may not show.
func markedValues(n *yaml.Node) (count int) {
	switch n.Kind {
	case yaml.ScalarNode:
		if name, _, ok := strings.Cut(n.Value, "="); ok && strings.Contains(name, secretMark) {
			return 0 // the name of an item of environment
		}
		return strings.Count(n.Value, secretMark)
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if ctx, known := composeKeys[ctxUnknown][key]; known && slices.Contains([]composeCtx{ctxPlain, ctxItems, ctxNumber, ctxCommand, ctxDepends, ctxLimits}, ctx) {
				continue
			}
			count += markedValues(n.Content[i+1])
		}
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			count += markedValues(c)
		}
	}
	return count
}
