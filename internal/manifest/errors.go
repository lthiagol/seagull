package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// The errors about a user's file are logged, kept as events and shown on pages, so they
// quote no value of it: it may be a secret. Names, ports, paths and images stay.

var (
	unmarshalErr = regexp.MustCompile(`(?s)^(line \d+: cannot unmarshal )(\S*).*( into .+)$`)
	twiceErr     = regexp.MustCompile(`(?s)^(line \d+: mapping key )(".*") (already defined at line \d+)$`)
	decodeAsErr  = regexp.MustCompile(`(?s)^(yaml: cannot decode )(\S*).*( as a )(\S+)$`)
	plainKey     = regexp.MustCompile(`^"[A-Za-z0-9_./-]+"$`)
	yamlTag      = regexp.MustCompile(`^!!(?:str|bool|int|float|null|seq|map|binary|timestamp|merge)$`)
)

// decodeError is an error of the YAML library without the values that it quotes. The
// lines, the types and the names of keys stay. Where the library gives no line, the value
// was what told the place: its line is looked up in the file, data, or in its nodes, root.
func decodeError(err error, root *yaml.Node, data []byte) error {
	if te, ok := err.(*yaml.TypeError); ok {
		out := &yaml.TypeError{Errors: make([]string, len(te.Errors))}
		for i, s := range te.Errors {
			out.Errors[i] = decodeText(s)
		}
		return out
	}
	if err == nil {
		return nil
	}
	if s := decodeText(err.Error()); s != err.Error() {
		if n := errorLine(err.Error(), root, data); n > 0 {
			s = fmt.Sprintf("yaml: line %d: %s", n, strings.TrimPrefix(s, "yaml: "))
		}
		return errors.New(s)
	}
	return err
}

// errorLine is the line that the error text is about, 0 when it is not found.
func errorLine(text string, root *yaml.Node, data []byte) int {
	if name, ok := strings.CutPrefix(text, "yaml: unknown anchor '"); ok {
		return aliasLine(text, "*"+strings.TrimSuffix(name, "' referenced"), data)
	}
	is := func(n, _ *yaml.Node) bool { // a value that is not of the type its tag says
		return n.Kind == yaml.ScalarNode && n.Style&yaml.TaggedStyle != 0 && strings.Contains(text, " `"+n.Value+"` as a ")
	}
	if strings.HasPrefix(text, "yaml: invalid map key: ") {
		is = func(n, key *yaml.Node) bool { return n == key && n.Kind != yaml.ScalarNode && n.Kind != yaml.AliasNode }
	}
	return findLine(root, nil, is)
}

// maxAliasBytes bounds what aliasLine parses in all: the whole file for each try.
const maxAliasBytes = 4 << 20

// aliasLine is the line of the one alias that the error text is about, 0 when that is not
// certain. The same text may stand in a comment, a string or a block: only without the
// "*" of the alias itself does the parser stop saying text. With two such aliases it goes
// on about the other one, so none is found.
func aliasLine(text, alias string, data []byte) int {
	if bytes.Count(data, []byte(alias))*len(data) > maxAliasBytes {
		return 0
	}
	for at := 0; ; at++ {
		i := bytes.Index(data[at:], []byte(alias))
		if i < 0 {
			return 0
		}
		at += i
		without := bytes.Clone(data)
		without[at] = 'x'
		var root yaml.Node
		if err := yaml.Unmarshal(without, &root); err == nil || err.Error() != text {
			return 1 + bytes.Count(data[:at], []byte("\n"))
		}
	}
}

// findLine is the line of the first node below n that is reports, 0 without one. key is
// the node itself when it is the key of a mapping.
func findLine(n, key *yaml.Node, is func(n, key *yaml.Node) bool) int {
	if n == nil {
		return 0
	}
	if is(n, key) {
		return n.Line
	}
	for i, c := range n.Content {
		var key *yaml.Node
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			key = c
		}
		if line := findLine(c, key, is); line > 0 {
			return line
		}
	}
	return 0
}

// exprError is an error of the expression that starts at byte at of a value.
type exprError struct {
	error
	at int
}

func (e exprError) Unwrap() error { return e.error }

// exprPlace says where in the file, data, the expression of err is, a part of the value
// n. A literal block keeps its lines; another value may have been folded from more than
// one, unless all of it stands on its first line.
func exprPlace(n *yaml.Node, err error, data []byte) string {
	var e exprError
	if n.Style&yaml.LiteralStyle != 0 && errors.As(err, &e) {
		return fmt.Sprintf("line %d", n.Line+1+strings.Count(n.Value[:e.at], "\n"))
	}
	lines := strings.Split(string(data), "\n")
	if n.Style&yaml.FoldedStyle == 0 && n.Line >= 1 && n.Line <= len(lines) {
		line := []rune(lines[n.Line-1])
		if strings.Contains(string(line[min(max(n.Column-1, 0), len(line)):]), n.Value) {
			return fmt.Sprintf("line %d", n.Line)
		}
	}
	return fmt.Sprintf("in the value that starts at line %d", n.Line)
}

func decodeText(s string) string {
	if m := unmarshalErr.FindStringSubmatch(s); m != nil {
		return m[1] + tagText(m[2]) + m[3]
	}
	if m := decodeAsErr.FindStringSubmatch(s); m != nil {
		return m[1] + tagText(m[2]) + m[3] + tagText(m[4])
	}
	if m := twiceErr.FindStringSubmatch(s); m != nil && !plainKey.MatchString(m[2]) {
		return m[1] + m[3] // it may be a KEY=value with a colon after it
	}
	switch {
	case strings.HasPrefix(s, "yaml: invalid map key: "): // it prints the whole key, a mapping with its values
		return "yaml: invalid map key (a value that starts with { needs quotes)"
	case strings.HasPrefix(s, "yaml: unknown anchor '"): // it may be a password that starts with *
		return "yaml: no such anchor, or a value that starts with * and needs quotes"
	}
	return s
}

// tagText is a YAML type as an error shows it. A tag of the file's own is not shown: it
// may be a value that starts with "!".
func tagText(tag string) string {
	if yamlTag.MatchString(tag) {
		return tag
	}
	return "a value"
}

// maxNameShown bounds the name an error shows of a malformed expression.
const maxNameShown = 60

// invalidExpr is the error for the malformed expression s starts with. It gives the
// variable's name and what is wrong, never a default or the rest of the line.
func invalidExpr(s string) error {
	name, unclosed := exprName(s[len("${"):])
	switch {
	case name == "" && unclosed:
		return errors.New(`invalid variable expression: no closing "}" on its line`)
	case name == "":
		return errors.New(`invalid variable expression: want a name, then "}" or an operator such as ":-"`)
	case unclosed:
		return fmt.Errorf(`invalid variable expression: %s has no closing "}" on its line`, name)
	}
	return fmt.Errorf("invalid variable expression: %s is not a variable name", name)
}

// exprName is the name that s, the text after a "${", starts with, and whether it is a
// good one, so that only the "}" can be missing. It is "" when what follows the name
// does not show where it ends: the text may then be anything. A "-" ends it, as the
// operator: what comes after may be a default.
func exprName(s string) (name string, unclosed bool) {
	i := 0
	for i < len(s) && (s[i] == '_' || s[i] == '.' || s[i] >= '0' && s[i] <= '9' ||
		s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
		i++
	}
	name = s[:i]
	if s[i:] == "" || s[i] == '\n' {
		return "", true // it may be the end of a password with a "${" in it
	}
	if rest := s[i:]; rest[0] != '}' && varOperator(rest) == "" {
		return "", false
	}
	unclosed = name != "" && varName(name) == name
	if len(name) > maxNameShown {
		name = name[:maxNameShown] + "..."
	}
	return name, unclosed
}

// requiredText is the message of a ${NAME:?message}, up to an expression in it: that one
// may have a default.
func requiredText(msg string) string {
	if i := strings.Index(msg, "${"); i >= 0 {
		return msg[:i] + "..."
	}
	return msg
}
