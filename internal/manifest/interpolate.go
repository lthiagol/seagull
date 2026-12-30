package manifest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/model"
)

// ParseComposeFile parses a compose file from disk using compose
// interpolation semantics: variables resolve from the process environment
// first, then from a sibling `.env` file, undefined `${VAR}` expand to empty.
func ParseComposeFile(path string, projectName string) (*model.ComposeProject, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	env, err := LoadDotEnv(filepath.Join(filepath.Dir(path), ".env"))
	if err != nil {
		return nil, err
	}
	return ParseComposeWithEnv(data, env, projectName)
}

// LoadDotEnv reads KEY=VAL statements from a .env file. Missing file is not an
// error (returns empty). Values keep inner quotes stripped, matching compose.
func LoadDotEnv(path string) (map[string]string, error) {
	data, err := readFile(path)
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	env, err := ReadDotEnv(data)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return env, nil
}

// ParseDotEnv parses .env bytes (see LoadDotEnv) with compose's dotenv
// rules: `KEY=value` or `KEY: value`, an optional `export ` prefix; unquoted
// values end at an inline ` #` comment; quoted values may span lines; single
// quotes are literal but for \'; double quotes process the \n \t \$ \" \\ kind
// of escapes; unquoted and double-quoted values expand $VAR / ${VAR} from the
// process environment, then from keys defined earlier in the file.
//
// It is more tolerant than compose: a malformed line is skipped, and a value
// it cannot expand stays as written. Compose reports those when it applies.
func ParseDotEnv(data []byte) map[string]string {
	env, _ := parseDotEnv(data)
	return env
}

// ReadDotEnv is ParseDotEnv for a file that is going to be applied: one that is
// over a limit is an error, as it is for LoadDotEnv.
func ReadDotEnv(data []byte) (map[string]string, error) {
	if len(data) > maxFileBytes {
		return nil, errFileSize
	}
	env, err := parseDotEnv(data)
	if err != nil {
		return nil, err
	}
	return env, nil
}

// parseDotEnv is ParseDotEnv that also reports the first limit a value is over.
func parseDotEnv(data []byte) (map[string]string, error) {
	var over error
	env := map[string]string{}
	// Expansion sees the process env first, then earlier keys.
	lookup := map[string]string{}
	inProc := map[string]bool{}
	for _, kv := range os.Environ() {
		if ek, ev, ok := strings.Cut(kv, "="); ok {
			lookup[ek] = ev
			inProc[ek] = true
		}
	}
	x := newExpansion(lookup)
	src := strings.TrimPrefix(string(data), "\ufeff")
	for {
		src = strings.TrimLeftFunc(src, unicode.IsSpace)
		if src == "" {
			return env, over
		}
		line, next, _ := strings.Cut(src, "\n")
		stmt := trimExport(line)
		k, size, ok := dotEnvKey(stmt)
		if line[0] == '#' || !ok {
			src = next
			continue
		}
		var v string
		var expand bool
		v, expand, src = dotEnvValue(src[len(line)-len(stmt)+size:])
		if expand {
			var limit limitError
			if text, err := x.expand(v, 0); err == nil {
				v = text
			} else if over == nil && errors.As(err, &limit) {
				over = limit
			}
		}
		env[k] = v
		if !inProc[k] {
			lookup[k] = v
		}
	}
}

// trimExport cuts a leading `export ` off a .env statement.
func trimExport(line string) string {
	rest, ok := strings.CutPrefix(line, "export")
	if trimmed := strings.TrimLeft(rest, " \t"); ok && len(trimmed) < len(rest) {
		return trimmed
	}
	return line
}

// dotEnvKey reads the key a .env line starts with; size counts its bytes up to
// and including the separator. A colon separates only after a name compose
// accepts, so other odd lines keep splitting at their "=".
func dotEnvKey(line string) (key string, size int, ok bool) {
	i := strings.IndexByte(line, '=')
	if c := strings.IndexByte(line, ':'); c >= 0 && (i < 0 || c < i) && isDotEnvName(line[:c]) {
		i = c
	}
	if i < 0 {
		return "", 0, false
	}
	key = strings.TrimSpace(line[:i])
	return key, i + 1, key != ""
}

// isDotEnvName reports whether compose accepts s as the name of a .env entry.
func isDotEnvName(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("_.-[]", r)
	})
}

// dotEnvValue reads the value src starts with. It reports whether the value is
// subject to variable expansion (everything but single-quoted values) and
// returns the text after it.
func dotEnvValue(src string) (v string, expand bool, rest string) {
	src = strings.TrimLeftFunc(src, func(r rune) bool { return r != '\n' && unicode.IsSpace(r) })
	if v, rest, ok := dotEnvQuoted(src); ok {
		return v, src[0] == '"', rest
	}
	line, rest, _ := strings.Cut(src, "\n")
	if strings.HasPrefix(line, "'") {
		// No closing quote by compose's rules, as in 'C:\dir\': end at the
		// next quote on this line.
		if v, _, ok := strings.Cut(line[1:], "'"); ok {
			return v, false, rest
		}
	}
	line, _, _ = strings.Cut(line, " #")
	return strings.TrimRightFunc(line, unicode.IsSpace), true, rest
}

// dotEnvQuoted reads a quoted value, over several lines if need be. It is not
// ok when src has no quote, or no closing one. A quote on a later line followed
// by something compose refuses (`A="x`, then `B="y"`) does not count as
// closing: the first line lacks its quote, and the next ones are entries.
func dotEnvQuoted(src string) (v, rest string, ok bool) {
	if src == "" || src[0] != '"' && src[0] != '\'' {
		return "", "", false
	}
	quote := src[0]
	var b strings.Builder
	for i := 1; i < len(src); i++ {
		c := src[i]
		if c == quote {
			rest = src[i+1:]
			if strings.Contains(src[:i], "\n") && !startsDotEnvStatement(rest) {
				return "", "", false
			}
			return b.String(), rest, true
		}
		if c != '\\' || i+1 == len(src) {
			b.WriteByte(c)
			continue
		}
		i++
		switch {
		case src[i] == quote:
			b.WriteByte(quote)
		case quote == '"':
			i += writeDotEnvEscape(&b, src[i:])
		default:
			b.WriteByte('\\')
			b.WriteByte(src[i])
		}
	}
	return "", "", false
}

// startsDotEnvStatement reports whether compose can go on reading at src: the
// line is empty, a comment, or starts with a name.
func startsDotEnvStatement(src string) bool {
	line, _, _ := strings.Cut(src, "\n")
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return true
	}
	line = trimExport(line)
	if i := strings.IndexAny(line, "=:"); i >= 0 {
		line = line[:i]
	}
	return isDotEnvName(line)
}

// dotEnvEscapes are the one-letter escapes of a double-quoted .env value. The
// $ stays doubled: the expansion that follows makes it one literal $.
var dotEnvEscapes = map[byte]string{
	'a': "\a", 'b': "\b", 'f': "\f", 'n': "\n", 'r': "\r", 't': "\t", 'v': "\v",
	'\\': "\\", '$': "$$",
}

// writeDotEnvEscape writes the escape whose text after the backslash starts s,
// and returns how many bytes past the first it used. \0 and three octal digits
// are a character; an unknown escape stays as written.
func writeDotEnvEscape(b *strings.Builder, s string) int {
	if x, ok := dotEnvEscapes[s[0]]; ok {
		b.WriteString(x)
		return 0
	}
	if s[0] == '0' && len(s) >= 4 {
		if n, err := strconv.ParseUint(s[1:4], 8, 8); err == nil {
			b.WriteRune(rune(n))
			return 3
		}
	}
	b.WriteByte('\\')
	b.WriteByte(s[0])
	return 0
}

// ParseComposeWithEnv parses compose bytes, interpolating every scalar with
// the given environment (shell env takes precedence, matching compose).
func ParseComposeWithEnv(data []byte, fileEnv map[string]string, projectName string) (*model.ComposeProject, error) {
	env := map[string]string{}
	for k, v := range fileEnv {
		env[k] = v
	}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}

	root, err := InterpolateDocument(data, env)
	if err != nil {
		return nil, err
	}

	var cf composeFile
	if err := root.Decode(&cf); err != nil {
		return nil, fmt.Errorf("parse compose: %w", decodeError(err, root, data))
	}
	proj, err := buildProject(&cf, env, projectName)
	if err != nil {
		return nil, err
	}
	if proj.Specs, err = parseSpecs(root); err != nil {
		return nil, fmt.Errorf("parse compose: %w", err)
	}
	return proj, nil
}

// interpolateNode walks the YAML tree and expands variables in every scalar,
// the same fields compose interpolates. data is the file, for the places in errors.
func interpolateNode(n *yaml.Node, x *expansion, ctx string, data []byte) error {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, item := range n.Content {
			if err := interpolateNode(item, x, ctx, data); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if n.Tag == "!!str" {
			v, err := x.expand(n.Value, 0)
			if err != nil {
				return fmt.Errorf("%s: %s: %w", ctx, exprPlace(n, err, data), err)
			}
			n.Value = v
		}
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			// Keys are not interpolated.
			if err := interpolateNode(n.Content[i+1], x, ctx, data); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if err := interpolateNode(item, x, ctx, data); err != nil {
				return err
			}
		}
	}
	return nil
}

// interpolateString is expand for a value on its own.
func interpolateString(s string, env map[string]string) (string, error) {
	return newExpansion(env).expand(s, 0)
}

// expand expands $VAR, ${VAR}, ${VAR:-def}, ${VAR-def},
// ${VAR:?err}, ${VAR?err}, ${VAR:+alt}, ${VAR+alt}; $$ is a literal $.
// Undefined vars expand to empty unless a ? form demands them (compose
// behavior). A $ that starts none of these is literal, but a ${ that does not
// start a whole expression is an error. depth counts the expressions s is in.
func (x *expansion) expand(s string, depth int) (string, error) {
	if depth > maxExprDepth {
		return "", errExprDepth
	}
	var b strings.Builder
	// Where the line of the last expression with an operator ends, and its
	// last '}'. Kept, so a line is searched once and not per expression.
	lineEnd, lastClose := -1, -1
	for i := 0; i < len(s); {
		if s[i] != '$' {
			n := strings.IndexByte(s[i:], '$')
			if n < 0 {
				n = len(s) - i
			}
			if err := x.write(&b, s[i:i+n]); err != nil {
				return "", exprError{err, i}
			}
			i += n
			continue
		}
		rest := s[i+1:]
		if strings.HasPrefix(rest, "$") { // $$ → literal $
			if err := x.write(&b, "$"); err != nil {
				return "", exprError{err, i}
			}
			i += 2
			continue
		}
		if !strings.HasPrefix(rest, "{") {
			name := varName(rest)
			val := x.env[name]
			if name == "" { // lone $
				val = "$"
			}
			if err := x.write(&b, val); err != nil {
				return "", exprError{err, i}
			}
			i += 1 + len(name)
			continue
		}
		name := varName(rest[1:])
		p := i + 2 + len(name)
		if name != "" && strings.HasPrefix(s[p:], "}") {
			if err := x.write(&b, x.env[name]); err != nil { // undefined → empty, like compose
				return "", exprError{err, i}
			}
			i = p + 1
			continue
		}
		op := varOperator(s[p:])
		if name == "" || op == "" {
			return "", exprError{invalidExpr(s[i:]), i}
		}
		if i >= lineEnd {
			lineEnd = len(s)
			if n := strings.IndexByte(s[i:], '\n'); n >= 0 {
				lineEnd = i + n
			}
			lastClose = i + strings.LastIndexByte(s[i:lineEnd], '}')
		}
		arg := p + len(op)
		if lastClose < arg {
			return "", exprError{invalidExpr(s[i:]), i}
		}
		end := lastClose
		if n := matchBrace(s[i : lastClose+1]); n >= 0 {
			end = i + n
		}
		val, err := x.expandExpr(name, op, s[arg:end], depth)
		if err == nil {
			err = x.write(&b, val)
		}
		if err != nil {
			return "", exprError{err, i}
		}
		i = end + 1
	}
	return b.String(), nil
}

// expandExpr evaluates ${name op arg}. Only the operator right after the name
// counts: in ${A-b:-c} the default is "b:-c".
func (x *expansion) expandExpr(name, op, arg string, depth int) (string, error) {
	val, set := x.env[name]
	if op[0] == ':' && val == "" { // the : forms take empty as unset
		set = false
	}
	switch op[len(op)-1] {
	case '-':
		if !set {
			return x.expand(arg, depth+1)
		}
	case '+':
		if set {
			return x.expand(arg, depth+1)
		}
		return "", nil
	case '?':
		if !set {
			// arg as written: expanded, it could show a value
			return "", fmt.Errorf("required variable %s is not set: %s", name, requiredText(arg))
		}
	}
	return val, nil
}

// varName returns the variable name s starts with, "" for none.
func varName(s string) string {
	i := 0
	for i < len(s) && (s[i] == '_' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' ||
		i > 0 && s[i] >= '0' && s[i] <= '9') {
		i++
	}
	return s[:i]
}

// varOperator returns the operator s starts with, "" for none.
func varOperator(s string) string {
	for _, op := range []string{":-", ":?", ":+", "-", "?", "+"} {
		if strings.HasPrefix(s, op) {
			return op
		}
	}
	return ""
}

// matchBrace returns the index of the '}' closing the first '{' of s, counting
// nesting so defaults like ${A:-${B}} parse whole, or -1. As in compose, the
// byte after a '{' never counts, so in ${A:-{}} the last '}' closes.
func matchBrace(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
			i++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// InterpolateDocument parses compose bytes and expands variables in every
// scalar with exactly env (no process environment), keeping the node tree
// (key order, comments) for re-serialization. Every compose file goes through
// here before anything decodes it, so this is where its limits are checked; only
// the ports are counted later, by checkPorts.
func InterpolateDocument(data []byte, env map[string]string) (*yaml.Node, error) {
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("parse compose: %w", errFileSize)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse compose: %w", decodeError(err, &root, data))
	}
	x := newExpansion(env)
	if err := interpolateNode(&root, x, "compose", data); err != nil {
		return nil, err
	}
	if err := x.checkWritten(&root); err != nil {
		return nil, err
	}
	return &root, nil
}
