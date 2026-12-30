package manifest

import (
	"strings"
	"testing"
)

// The errors about a compose file say where and what, and quote no value of it. Names,
// ports and the author's own message stay.
func TestErrorsQuoteNoValue(t *testing.T) {
	clearEnv(t)
	env := map[string]string{"PW": "hunter2"}
	const web = "services:\n  web:\n    "
	unmarshal := "parse compose: yaml: unmarshal errors:\n  line "
	for _, c := range []struct{ name, in, want string }{
		{"a value for a mapping", "services:\n  web: hunter2\n", unmarshal + "2: cannot unmarshal !!str into manifest.composeService"},
		{"a long value", "services:\n  web: hunter2hunter2\n", unmarshal + "2: cannot unmarshal !!str into manifest.composeService"},
		{"a value from a variable", "services:\n  web: ${PW}\n", unmarshal + "2: cannot unmarshal !!str into manifest.composeService"},
		{"a value with the error's own words", "services:\n  web: \"`a` into b\\nhunter2\"\n", unmarshal + "2: cannot unmarshal !!str into manifest.composeService"},
		{"a value that starts with !", "services:\n  web: !hunter2 x\n", unmarshal + "2: cannot unmarshal a value into manifest.composeService"},
		{"two of them", "services:\n  a: hunter2\n  b: 5\n", unmarshal + "2: cannot unmarshal !!str into manifest.composeService\n  line 3: cannot unmarshal !!int into manifest.composeService"},
		{"a list in a list of names", web + "environment:\n      - [hunter2]\n", unmarshal + "4: cannot unmarshal !!seq into string"},
		{"a value in a long volume", web + "volumes:\n      - {type: [hunter2]}\n", unmarshal + "4: cannot unmarshal !!seq into string"},
		{"another type than its tag", web + "environment:\n      PW: !!int hunter2\n", "parse compose: yaml: line 4: cannot decode !!str as a !!int"},
		{"braces without quotes", web + "environment:\n      PW: {{A: hunter2}: x}\n", "parse compose: line 4: expected a single value, got a list or a mapping"},
		{"a mapping as a key", web + "configs: {{A: hunter2}: x}\n", "parse compose: yaml: line 3: invalid map key (a value that starts with { needs quotes)"},
		{"a value that starts with *", web + "environment:\n      PW: *hunter2\n", "parse compose: yaml: line 4: no such anchor, or a value that starts with * and needs quotes"},
		{"a typo in an anchor", "x-a: &defaults {init: true} # *defualts2\n# *defualts\nservices:\n  web:\n    <<: *defualts\n", "parse compose: yaml: line 5: no such anchor, or a value that starts with * and needs quotes"},
		{"an alias, and its text in quotes, a block and a plain value", web + "command: \"echo *hunter2 b\"\n    user: 'a *hunter2'\n    labels:\n      a: |\n        *hunter2\n      b: c *hunter2 d # *hunter2\n    image: *hunter2\n",
			"parse compose: yaml: line 9: no such anchor, or a value that starts with * and needs quotes"},
		{"an alias twice", web + "image: *hunter2\n    user: *hunter2\n", "parse compose: yaml: no such anchor, or a value that starts with * and needs quotes"},
		{"another alias after it", web + "image: *hunter2\n    user: *hunter3\n", "parse compose: yaml: line 3: no such anchor, or a value that starts with * and needs quotes"},
		{"a name twice", web + "environment:\n      DB.pw-1: a\n      DB.pw-1: hunter2\n", unmarshal + "5: mapping key \"DB.pw-1\" already defined at line 4"},
		{"KEY=value twice", web + "environment: {PW=hunter2, PW=hunter2}\n", unmarshal + "3: mapping key already defined at line 3"},
		{"a value for a list", web + "depends_on: hunter2\n", "parse compose: expected a list or a mapping, got !!str"},
		{"a tag for a list", web + "depends_on: !hunter2 x\n", "parse compose: expected a list or a mapping, got a value"},
		{"not closed", web + "image: ${IMG:-hunter2\n", `compose: line 3: invalid variable expression: IMG has no closing "}" on its line`},
		{"the end of a password", web + "environment:\n      PW: \"p${hunter2\"\n", `compose: line 4: invalid variable expression: no closing "}" on its line`},
		{"in a block", web + "image: x\n    command: |\n\n      a\n      echo ${X:-hunter2\n", `compose: line 7: invalid variable expression: X has no closing "}" on its line`},
		{"in a folded block", web + "image: x\n    command: >\n      a\n      echo ${X:-hunter2\n", `compose: in the value that starts at line 4: invalid variable expression: X has no closing "}" on its line`},
		{"on more lines", web + "command: echo a\n      b\n      ${X:-hunter2\n", `compose: in the value that starts at line 3: invalid variable expression: X has no closing "}" on its line`},
		{"on more lines, in quotes", web + "command: \"echo\n      ${X:-hunter2\"\n", `compose: in the value that starts at line 3: invalid variable expression: X has no closing "}" on its line`},
		{"on one line, in quotes", web + "command: 'é: a ${X:-hunter2' # b\n", `compose: line 3: invalid variable expression: X has no closing "}" on its line`},
		{"its text in the comment before it", web + "command: # a ${X:-hunter2\n      a\n      ${X:-hunter2\n", `compose: in the value that starts at line 4: invalid variable expression: X has no closing "}" on its line`},
		{"required", web + "image: ${IMG:?set it in .env}\n", "compose: line 3: required variable IMG is not set: set it in .env"},
		{"required, with a default in the message", web + "image: ${IMG:?set it, or ${B:-hunter2}}\n", "compose: line 3: required variable IMG is not set: set it, or ..."},
		{"bad YAML", web + "image: \"hunter2\n", "parse compose: yaml: line 3: found unexpected end of stream"},
		{"a port", web + "image: x\n    ports: [\"a:80\"]\n", `service "web": parse port "a:80": invalid host port`},
	} {
		_, err := ParseComposeWithEnv([]byte(c.in), env, "p")
		if err == nil || err.Error() != c.want {
			t.Errorf("%s:\n got %v\nwant %s", c.name, err, c.want)
		}
	}
	for _, in := range []string{"a: *hunter2\n", "a: ${X:-hunter2\n"} {
		if _, err := InterpolateDocument([]byte(in), nil); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("InterpolateDocument(%q): %v", in, err)
		}
	}
}

// parseSpecs decodes the file once more, into other types: its errors go the same way.
func TestSpecErrorsQuoteNoValue(t *testing.T) {
	clearEnv(t)
	root, err := InterpolateDocument([]byte("services:\n  web: hunter2\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	const want = "yaml: unmarshal errors:\n  line 2: cannot unmarshal !!str into map[string]interface {}"
	if _, err := parseSpecs(root); err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
}
