package manifest

import (
	"reflect"
	"testing"
)

// The .env forms compose reads, and how far a file it refuses is still read.
func TestParseDotEnvForms(t *testing.T) {
	clearEnv(t)
	for _, c := range []struct {
		name, in string
		want     map[string]string
	}{
		{"double quotes span lines", "A=\"l1\n# l2\n\nl4\" # c\nB=x\n", map[string]string{"A": "l1\n# l2\n\nl4", "B": "x"}},
		{"single quotes span lines", "A='l1\n$B'\nB=x\n", map[string]string{"A": "l1\n$B", "B": "x"}},
		{"CRLF", "A=1\r\nB=\"l1\r\nl2\"\r\nC=3\r\n", map[string]string{"A": "1", "B": "l1\r\nl2", "C": "3"}},
		{"colon", "A: 1\nB : \"x y\"\nC=a:b\nD:e=f\n", map[string]string{"A": "1", "B": "x y", "C": "a:b", "D": "e=f"}},
		{"colon after no name", "a b: c\na b: c=d\n", map[string]string{"a b: c": "d"}},
		{"escaped single quote", `A='it\'s' # c` + "\n" + `B='a\nb\\'` + "\n", map[string]string{"A": "it's", "B": `a\nb\\`}},
		{"double-quote escapes", `A="\a\b\f\n\r\t\v\\\"\q\c\0101\08"`, map[string]string{"A": "\a\b\f\n\r\t\v\\\"\\q\\cA\\08"}},
		{"BOM", "\ufeffA=1\nB=\ufeff2\n", map[string]string{"A": "1", "B": "\ufeff2"}},
		{"export", "export A=1\nexport\tB=2\nexporter=3\nexport=4\n", map[string]string{"A": "1", "B": "2", "exporter": "3", "export": "4"}},
		{"comment needs a space", "A=x\t#y\nB=x #y\nC= #y\n", map[string]string{"A": "x\t#y", "B": "x", "C": "#y"}},
		{"entry after a quoted one", "A='x' B=2\nC=3\n", map[string]string{"A": "x", "B": "2", "C": "3"}},
		{"text after a quoted value", "A='x'\"y\"\nB=2\n", map[string]string{"A": "x", "B": "2"}},

		{"path after a quoted value", "A=\"x\"/y\nB=2\n", map[string]string{"A": "x", "B": "2"}},
		{"export after a multi-line value", "A=\"l1\nl2\" export B=1\nC=2\n", map[string]string{"A": "l1\nl2", "B": "1", "C": "2"}},

		// No closing quote: the value is its line, the next lines are entries.
		{"unterminated double", "A=\"open # c\nB=1\n", map[string]string{"A": `"open`, "B": "1"}},
		{"unterminated single", "A='open\nB=1\n", map[string]string{"A": "'open", "B": "1"}},
		{"closed by the next value", "A=\"open\nB=\"x\"\nC='open\nD='y z'\n",
			map[string]string{"A": `"open`, "B": "x", "C": "'open", "D": "y z"}},
		{"backslash before the last quote", `A='C:\dir\'` + "\nB=1\n", map[string]string{"A": `C:\dir\`, "B": "1"}},
	} {
		if got := ParseDotEnv([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: ParseDotEnv(%q)\n got %q\nwant %q", c.name, c.in, got, c.want)
		}
	}
}
