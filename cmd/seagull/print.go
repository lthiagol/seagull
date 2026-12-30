package main

import (
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/lthiagol/seagull/internal/plaintext"
)

// What the socket commands print comes from repos and from the daemon, and
// may hold terminal escapes. They print it with printLine and printText, which
// clean the values and leave the format alone. Only `draft cat` writes to the
// terminal as is: it prints a file.

// printLine is fmt.Fprintf for values of one line (names, table cells): a
// line break in a value is a space, so it cannot fake a line of its own.
func printLine(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, format, cleanArgs(args, plaintext.Value)...)
}

// printText is fmt.Fprintf for values that may have several lines (problems,
// event summaries).
func printText(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, format, cleanArgs(args, plaintext.Text)...)
}

// cleanArgs is args with clean applied to every string, of a named type too
// (model.SyncStatus).
func cleanArgs(args []any, clean func(string) string) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = a
		if v := reflect.ValueOf(a); v.Kind() == reflect.String {
			out[i] = clean(v.String())
		}
	}
	return out
}

// joinClean joins names for printLine, each cleaned first: an escape in one
// must not reach into the next.
func joinClean(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = plaintext.Value(n)
	}
	return strings.Join(out, ", ")
}

// errText is an error as the commands print it: cleaned, but the tabs stay,
// since a usage error lists its flags with them.
func errText(err error) string {
	parts := strings.Split(err.Error(), "\t")
	for i, p := range parts {
		parts[i] = plaintext.Text(p)
	}
	return strings.Join(parts, "\t")
}
