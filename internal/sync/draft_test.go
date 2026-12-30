package sync

import (
	"fmt"
	"strings"
	"testing"
)

// deployName is the project name a compose file deploys as.
func deployName(raw, envData []byte, project string) (string, error) {
	proj, err := ParseProject(raw, envData, project)
	if err != nil {
		return "", err
	}
	return proj.Name, nil
}

func TestParseProjectName(t *testing.T) {
	if name, err := deployName([]byte("name: shop\nservices:\n  web:\n    image: nginx:1.27\n"), nil, "ledger"); err != nil || name != "shop" {
		t.Errorf("name: shop: got %q, %v", name, err)
	}
	if name, err := deployName([]byte("services:\n  web:\n    image: nginx:1.27\n"), nil, "ledger"); err != nil || name != "ledger" {
		t.Errorf("no name: got %q, %v; want the draft's name", name, err)
	}
}

// TestSetProjectName: the name's value changes and nothing else: an anchor,
// a tag, a comment and a value on the next line stay; the result parses with
// the draft's name as its project; a form it cannot rewrite is refused.
func TestSetProjectName(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", "name: shop\nservices:\n  web:\n    image: nginx\n", "name: ledger\nservices:\n  web:\n    image: nginx\n"},
		{"anchor kept, alias follows", "name: &proj shop\nx-owner: *proj\nservices:\n  web:\n    image: nginx\n",
			"name: &proj ledger\nx-owner: *proj\nservices:\n  web:\n    image: nginx\n"},
		{"tag kept", "name: !!str shop\nservices:\n  web:\n    image: nginx\n", "name: !!str ledger\nservices:\n  web:\n    image: nginx\n"},
		{"comment kept", "name: shop # the shop\nservices:\n  web:\n    image: nginx\n", "name: ledger # the shop\nservices:\n  web:\n    image: nginx\n"},
		{"double quoted", "name: \"shop\"\nservices:\n  web:\n    image: nginx\n", "name: ledger\nservices:\n  web:\n    image: nginx\n"},
		{"single quoted", "name: 'shop'\nservices:\n  web:\n    image: nginx\n", "name: ledger\nservices:\n  web:\n    image: nginx\n"},
		{"value on the next line", "name:\n  shop\nservices:\n  web:\n    image: nginx\n", "name:\n  ledger\nservices:\n  web:\n    image: nginx\n"},
		{"anchor then value on the next line", "name: &proj\n  shop\nservices:\n  web:\n    image: nginx\n",
			"name: &proj\n  ledger\nservices:\n  web:\n    image: nginx\n"},
		{"crlf", "name: shop\r\nservices:\r\n  web:\r\n    image: nginx\r\n", "name: ledger\r\nservices:\r\n  web:\r\n    image: nginx\r\n"},
		{"no name key", "services:\n  web:\n    image: nginx\n", "services:\n  web:\n    image: nginx\n"},
	}
	for _, c := range cases {
		got, err := SetProjectName([]byte(c.in), "ledger")
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if string(got) != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if c.in != "services:\n  web:\n    image: nginx\n" {
			if name, err := deployName(got, nil, "ledger"); err != nil || name != "ledger" {
				t.Errorf("%s: rewritten file deploys as %q, %v; want ledger", c.name, name, err)
			}
		}
	}
	refused := []string{
		"name: a#b\nservices:\n  web:\n    image: nginx\n",       // a # without a space is part of the value: not rewritten
		"name: |\n  shop\nservices:\n  web:\n    image: nginx\n", // a block scalar: the rewrite would not parse
		"name:\nservices:\n  web:\n    image: nginx\n",           // no value at all
		"name: shop\nname: shop2\nservices: {}\n",                // a duplicate key
		"\"name\": shop\nservices: {}\n",                         // a quoted key: no column-0 name: line
		"name : shop\nservices: {}\n",                            // a space before the colon
		"\uFEFFname: shop\nservices: {}\n",                       // a byte order mark before the key
	}
	for _, in := range refused {
		if got, err := SetProjectName([]byte(in), "ledger"); err == nil {
			t.Errorf("SetProjectName(%q) = %q, want a refusal", in, got)
		}
	}
}

// A draft whose env file is over a limit fails its check, as it would fail to
// load once it is sealed.
func TestParseProjectEnvLimit(t *testing.T) {
	compose := []byte("services:\n  web: {image: nginx}\n")
	env := "A0=0123456789abcdef\n"
	for i := 1; i <= 40; i++ {
		env += fmt.Sprintf("A%d=$A%d$A%d\n", i, i-1, i-1)
	}
	for text, want := range map[string]string{
		env:                              "read the env file: the file is too large: over 16 MiB with its variables and aliases written out",
		"#" + strings.Repeat("x", 1<<20): "read the env file: the file is larger than 1 MiB",
	} {
		if _, err := ParseProject(compose, []byte(text), "ledger"); err == nil || err.Error() != want {
			t.Errorf("error %v, want %q", err, want)
		}
	}
}
