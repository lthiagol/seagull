package manifest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// doubling is a .env whose value An is 16 << n bytes long.
func doubling(n int) string {
	var b strings.Builder
	b.WriteString("A0=0123456789abcdef\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "A%d=$A%d$A%d\n", i, i-1, i-1)
	}
	return b.String()
}

func TestDotEnvExpansionLimit(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), ".env")
	load := func(text string) (map[string]string, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadDotEnv(path)
	}
	// The values up to A19 are 16 MiB together, less 16 bytes.
	if env, err := load(doubling(19)); err != nil || len(env["A19"]) != 8<<20 {
		t.Fatalf("under the limit: %d bytes, %v", len(env["A19"]), err)
	}
	want := "read " + path + ": the file is too large: over 16 MiB with its variables and aliases written out"
	if _, err := load(doubling(40)); err == nil || err.Error() != want {
		t.Fatalf("over the limit: %v, want %q", err, want)
	}
	// Each form that writes a value counts.
	for _, form := range []string{"${A19}", "${X:-$A19}", "${X-${A19}}", "${A0:+$A19}"} {
		if _, err := load(doubling(19) + "B=" + form + "\nC=" + form + "\nD=" + form + "\n"); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", form, err, want)
		}
	}
	// Without an error to give, the value stays as written.
	if got := ParseDotEnv([]byte(doubling(40)))["A20"]; got != "$A19$A19" {
		t.Fatalf("A20 is %d bytes, want it as written", len(got))
	}
}

func TestComposeExpansionLimit(t *testing.T) {
	clearEnv(t)
	env := map[string]string{"BIG": strings.Repeat("x", 1<<20)}
	compose := func(n int) []byte {
		return []byte("services:\n  web:\n    image: a\n    command:\n" + strings.Repeat("      - $BIG\n", n))
	}
	// "a" is a byte too, so 16 of them are one over.
	if _, err := ParseComposeWithEnv(compose(15), env, "p"); err != nil {
		t.Fatal(err)
	}
	const want = "compose: line 20: the file is too large: over 16 MiB with its variables and aliases written out"
	if _, err := ParseComposeWithEnv(compose(16), env, "p"); err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
	if _, err := InterpolateDocument(compose(16), env); err == nil || err.Error() != want {
		t.Errorf("document: error %v, want %q", err, want)
	}
}

// Each byte that is written counts once: a value in ${...}, the result of an
// expression in it, plain text and an escaped $.
func TestExpansionCounts(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"text", 4}, {"$$$$", 2}, {"$", 1}, {"$V", 3}, {"${V}", 3}, {"a${V}b", 5},
		{"${X:-$V}", 6}, {"${V:+ab}", 4}, {"${V:-ab}", 3},
	} {
		x := newExpansion(map[string]string{"V": "123"})
		if _, err := x.expand(c.in, 0); err != nil {
			t.Fatal(err)
		}
		if got := maxExpandedBytes - x.left; got != c.want {
			t.Errorf("%s counts %d bytes, want %d", c.in, got, c.want)
		}
	}
}

// An alias stands for its whole value again, wherever it is and whatever is in it.
func TestAliasLimit(t *testing.T) {
	clearEnv(t)
	env := map[string]string{"BIG": strings.Repeat("x", 4<<20)}
	const tail = "services:\n  web:\n    image: a\n"
	parse := map[string]func(string) error{
		"compose":  func(s string) error { _, err := ParseComposeWithEnv([]byte(s), env, "p"); return err },
		"document": func(s string) error { _, err := InterpolateDocument([]byte(s), env); return err },
	}
	const large = "the file is too large: over 16 MiB with its variables and aliases written out"
	comment := strings.Repeat("c", 500<<10)
	for _, c := range []struct{ name, in, err string }{
		{"under it", "x-a: &a $BIG\n" + tail + "    command: [*a, *a]\n", ""},
		{"many aliases", "x-a: &a $BIG\n" + tail + "    command: [" + strings.Repeat("*a, ", 200) + "]\n", "compose: line 5: " + large},
		{"aliases in aliases", "x-a: &a $BIG\nx-b: &b [*a]\nx-c: &c {k: *b}\n" + tail + "    x-d: [*c]\n", "compose: line 7: " + large},
		{"merge keys", "x-a: &a {labels: {k: $BIG}}\nservices:\n  a: {<<: *a}\n  b: {<<: *a}\n  c: {<<: [*a]}\n", "compose: line 5: " + large},
		{"small values", "x-a: &a [" + strings.Repeat("a,", 1000) + "]\nx-b: &b [" + strings.Repeat("*a,", 1000) + "]\n" + tail, "compose: line 2: " + large},
		{"an alias as a key", "x-a: &a $BIG\nx-b: [{*a : 1}, {*a : 1}, {*a : 1}]\n" + tail, "compose: line 2: " + large},
		{"a head comment", "x-a: &a\n  # " + comment + "\n  k: 1\nx-b: [" + strings.Repeat("*a,", 50) + "]\n" + tail, "compose: line 4: " + large},
		{"a line comment", "x-a: &a\n  k: 1 # " + comment + "\nx-b: [" + strings.Repeat("*a,", 50) + "]\n" + tail, "compose: line 3: " + large},
		{"a foot comment", "x-a: &a\n  k: 1\n  # " + comment + "\n\n  l: 1\nx-b: [" + strings.Repeat("*a,", 50) + "]\n" + tail, "compose: line 6: " + large},
		{"a cycle", "x-a: &a [*a]\n" + tail, "compose: line 1: an anchor contains an alias of itself"},
		{"a longer cycle", "x-a: &a {k: &b [*a]}\nx-b: *b\n" + tail, "compose: line 1: an anchor contains an alias of itself"},
	} {
		for how, f := range parse {
			err := f(c.in)
			if got := fmt.Sprint(err); err == nil && c.err != "" || err != nil && got != c.err {
				t.Errorf("%s, %s: %v, want %q", c.name, how, err, c.err)
			}
		}
	}
	// Anchors as people use them: a hundred services that share their settings.
	common := "x-common: &common\n  restart: always\n  environment: &env {TZ: UTC, LANG: C}\n  labels: [a=1, b=2, c=3]\nservices:\n"
	for i := range 100 {
		common += fmt.Sprintf("  s%d:\n    <<: *common\n    image: a\n    environment: {<<: *env, N: \"%d\"}\n", i, i)
	}
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(common), &root); err != nil {
		t.Fatal(err)
	}
	x := newExpansion(nil)
	if err := x.checkWritten(&root); err != nil || maxExpandedBytes-x.left > maxExpandedBytes/100 {
		t.Errorf("a normal file: %v, %d bytes counted, want under 1%% of the limit", err, maxExpandedBytes-x.left)
	}
}

// A few hundred bytes that stand for 800 MiB are refused before they are written.
func TestAliasLimitMemory(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	for name, text := range map[string]string{
		".env":         doubling(18),
		"compose.yaml": "x-a: &a \"$A18\"\nservices:\n  web:\n    image: a\n    command: [" + strings.Repeat("*a,", 200) + "]\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ParseComposeFile(filepath.Join(dir, "compose.yaml"), "p")
	runtime.ReadMemStats(&after)
	if !errors.Is(err, errExpandedSize) {
		t.Errorf("error %v, want %q", err, errExpandedSize)
	}
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 128 {
		t.Errorf("allocated %d MiB in all, want at most 128", got)
	}
}

// The size of a chain of anchors that doubles 70 times is past any number, and
// reading each link again would take for ever.
func TestWrittenSizeOfDoublingAnchors(t *testing.T) {
	last := &yaml.Node{Kind: yaml.ScalarNode, Value: "x"}
	for range 70 {
		alias := &yaml.Node{Kind: yaml.AliasNode, Alias: last}
		last = &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{alias, alias}}
	}
	done := make(chan int, 1)
	go func() {
		size, _ := writtenSize(last, map[*yaml.Node]int{})
		done <- size
	}()
	select {
	case size := <-done:
		if size != maxExpandedBytes+1 {
			t.Errorf("size %d, want %d", size, maxExpandedBytes+1)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("each link is read again for each alias of it")
	}
}

func TestMappingKeysLimit(t *testing.T) {
	clearEnv(t)
	file := func(n int) []byte {
		var b strings.Builder
		b.WriteString("services:\n  web: {image: a}\nx-a:\n")
		for i := range n {
			fmt.Fprintf(&b, "  k%d: 1\n", i)
		}
		return []byte(b.String())
	}
	if _, err := ParseCompose(file(1000), "p"); err != nil {
		t.Errorf("1000 keys: %v", err)
	}
	const want = "compose: line 4: a mapping with more than 1000 keys"
	if _, err := ParseCompose(file(1001), "p"); err == nil || err.Error() != want {
		t.Errorf("1001 keys: %v, want %q", err, want)
	}
}

// The ports of all services count together, also those of a service that an alias
// repeats, and are counted before they are built.
func TestFilePortsLimit(t *testing.T) {
	clearEnv(t)
	file := func(aliases int, more string) []byte {
		return []byte("services:\n  a0: &a {image: a, ports: [\"1-9990:1-9990/udp\", {target: 9991-10000}]}\n" +
			"  off: {image: a, ports: [\"1-9999\"], profiles: [off]}\n" + aliasServices(aliases) + more)
	}
	if proj, err := ParseCompose(file(4, ""), "p"); err != nil || len(proj.Services["b3"].Ports) != 10_000 {
		t.Errorf("50000 ports: %v", err)
	}
	const want = "parse compose: more than 50000 published ports in all services"
	if _, err := ParseCompose(file(4, "  z: {image: a, ports: [\"80\"]}\n"), "p"); err == nil || err.Error() != want {
		t.Errorf("50001 ports: %v, want %q", err, want)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ParseCompose(file(900, ""), "p")
	runtime.ReadMemStats(&after)
	if !errors.Is(err, errFilePorts) {
		t.Errorf("900 aliases: %v, want %q", err, errFilePorts)
	}
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 32 {
		t.Errorf("allocated %d MiB in all, want at most 32", got)
	}
}

// aliasServices are n services that are the alias *a.
func aliasServices(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "  b%d: *a\n", i)
	}
	return b.String()
}

func TestExpressionDepthLimit(t *testing.T) {
	nested := func(n int) string { return strings.Repeat("${A:-", n) + "x" + strings.Repeat("}", n) }
	if got, err := interpolateString(nested(100), nil); err != nil || got != "x" {
		t.Errorf("100 deep: %q, %v", got, err)
	}
	alt := func(n int) string { return strings.Repeat("${B:+", n) + "x" + strings.Repeat("}", n) }
	if got, err := interpolateString(alt(100), map[string]string{"B": "1"}); err != nil || got != "x" {
		t.Errorf("100 deep with +: %q, %v", got, err)
	}
	if _, err := interpolateString(alt(101), map[string]string{"B": "1"}); err == nil {
		t.Error("101 deep with + is accepted")
	}
	const want = "more than 100 variable expressions inside each other"
	if _, err := interpolateString(nested(101), nil); err == nil || err.Error() != want {
		t.Errorf("101 deep: %v, want %q", err, want)
	}
}

func TestFileSizeLimit(t *testing.T) {
	clearEnv(t)
	const compose = "services:\n  web: {image: a}\n"
	padded := func(text string, size int) []byte {
		return []byte(text + "#" + strings.Repeat("x", size-len(text)-1))
	}
	for _, name := range []string{"compose.yaml", ".env"} {
		dir := t.TempDir()
		write := func(name string, data []byte) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write("compose.yaml", []byte(compose))
		text := map[string]string{"compose.yaml": compose, ".env": "A=1\n"}[name]
		write(name, padded(text, 1<<20))
		if _, err := ParseComposeFile(filepath.Join(dir, "compose.yaml"), "p"); err != nil {
			t.Errorf("%s of 1 MiB: %v", name, err)
		}
		write(name, padded(text, 1<<20+1))
		want := "read " + filepath.Join(dir, name) + ": the file is larger than 1 MiB"
		if _, err := ParseComposeFile(filepath.Join(dir, "compose.yaml"), "p"); err == nil || err.Error() != want {
			t.Errorf("larger %s: %v, want %q", name, err, want)
		}
	}
	// Bytes that come from git, not from a file.
	const want = "parse compose: the file is larger than 1 MiB"
	if _, err := ParseCompose(padded(compose, 1<<20+1), "p"); err == nil || err.Error() != want {
		t.Errorf("larger bytes: %v, want %q", err, want)
	}
	if _, err := InterpolateDocument(padded(compose, 1<<20+1), nil); err == nil || err.Error() != want {
		t.Errorf("larger document: %v, want %q", err, want)
	}
	if _, err := ReadDotEnv(padded("A=1\n", 1<<20+1)); err != errFileSize {
		t.Errorf("larger .env bytes: %v, want %q", err, errFileSize)
	}
}

// A file with a large config that very many services use is refused before all that is
// digested, and one unknown alias in a large file is not looked for over and over.
func TestSlowFilesAreCut(t *testing.T) {
	clearEnv(t)
	t.Setenv("BIG", strings.Repeat("x", 1<<19))
	file := func(n int) []byte {
		return []byte("configs:\n  c: {content: \"" + strings.Repeat("${BIG}", 8) + "\"}\nservices:\n  a: &a {image: a, configs: [c]}\n" + aliasServices(n))
	}
	if _, err := ParseCompose(file(9), "p"); err != nil {
		t.Errorf("10 services with a 4 MiB config: %v", err)
	}
	if _, err := ParseCompose(file(900), "p"); !errors.Is(err, errDefBytes) {
		t.Errorf("901 services: %v, want %q", err, errDefBytes)
	}

	nowhere := []byte("services:\n  web: {image: *a}\n" + strings.Repeat("# *a\n", 40))
	const line = "parse compose: yaml: line 2: no such anchor, or a value that starts with * and needs quotes"
	if _, err := ParseCompose(nowhere, "p"); err == nil || err.Error() != line {
		t.Errorf("small file: %v, want %q", err, line)
	}
	const none = "parse compose: yaml: no such anchor, or a value that starts with * and needs quotes"
	if _, err := ParseCompose(append(nowhere, "# "+strings.Repeat("x", 1<<19)...), "p"); err == nil || err.Error() != none {
		t.Errorf("large file: %v, want %q", err, none)
	}
}
