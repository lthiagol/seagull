package setup

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/lthiagol/seagull/internal/plaintext"
)

// RunAll runs every pending step without asking (-yes), the token step
// skipped, and writes each step as Print does. It stops at the first failure.
func RunAll(ctx context.Context, e *Env, w io.Writer) error {
	for _, s := range Steps() {
		if _, ok := s.(TokenStep); ok {
			fmt.Fprintln(w, "- "+s.Name()+": skipped")
			continue
		}
		c := CheckStep(ctx, e, s)
		switch c.State {
		case Done, Skipped:
			fmt.Fprintln(w, c.State.Mark()+" "+s.Name())
			continue
		case Failed, Unknown:
			fmt.Fprintln(w, "✗ "+s.Name()+": "+plaintext.Value(c.Note))
			return fmt.Errorf("%s: %s", s.Name(), c.Note)
		}
		out, err := s.Run(ctx, e, c)
		if err != nil {
			fmt.Fprintln(w, "✗ "+s.Name())
			if out != "" {
				fmt.Fprint(w, indent(out, "    "))
			}
			return fmt.Errorf("%s: %w", s.Name(), err)
		}
		fmt.Fprintln(w, "✓ "+s.Name())
	}
	return nil
}

// indent is a command's output, cleaned, with pad before each line.
func indent(s, pad string) string {
	var b strings.Builder
	for _, ln := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		b.WriteString(pad + plaintext.Line(ln) + "\n")
	}
	return b.String()
}
