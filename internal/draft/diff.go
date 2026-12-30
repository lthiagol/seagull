package draft

import (
	"fmt"
	"strings"
)

// FileDiff is the text difference of one changed file from the last seal.
type FileDiff struct {
	Path string
	Kind string // as Change.Kind
	Text string // hunks: "@@" headers, then " " context, "-" and "+" lines
}

// diffContext is the unchanged lines shown around each change.
const diffContext = 3

// maxDiffLines caps the diff lines of one file; the rest are counted.
const maxDiffLines = 200

// maxDiffCells bounds the LCS table (lines of old times lines of new, between
// the first and the last changed line). A file past it has no diff.
const maxDiffCells = 4_000_000

// diffOp is one line of an edit script: ' ' same, '-' removed, '+' added.
type diffOp struct {
	kind byte
	text string
}

// splitLines is the lines of s, without the final newline.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// editScript is the line-wise edit script from a to b (LCS). ok is false when
// the changed part is past maxDiffCells.
func editScript(a, b []string) (ops []diffOp, ok bool) {
	// The common first and last lines stay out of the table: a local change
	// in a long file needs a small one.
	head := 0
	for head < min(len(a), len(b)) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < min(len(a), len(b))-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	for _, l := range a[:head] {
		ops = append(ops, diffOp{' ', l})
	}
	last := a[len(a)-tail:]
	a, b = a[head:len(a)-tail], b[head:len(b)-tail]
	n, m := len(a), len(b)
	if n*m > maxDiffCells {
		return nil, false
	}
	// lcs[i*(m+1)+j] is the LCS length of a[i:] and b[j:].
	w := m + 1
	lcs := make([]int32, (n+1)*w)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
			} else {
				lcs[i*w+j] = max(lcs[(i+1)*w+j], lcs[i*w+j+1])
			}
		}
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[(i+1)*w+j] >= lcs[i*w+j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	for _, l := range last {
		ops = append(ops, diffOp{' ', l})
	}
	return ops, true
}

// Unified renders the difference of oldText and newText as hunks: each change
// with diffContext lines around it, under an @@ header with line numbers. It
// is "" when the texts are equal, and capped at maxDiffLines lines. A text that
// does not show the whole change says so.
func Unified(oldText, newText []byte) string {
	a, b := splitLines(string(oldText)), splitLines(string(newText))
	ops, ok := editScript(a, b)
	if !ok {
		return fmt.Sprintf("the change is not shown: too much of the file changed to compare (%d lines before, %d now)", len(a), len(b))
	}
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		for k := max(0, i-diffContext); k <= min(len(ops)-1, i+diffContext); k++ {
			keep[k] = true
		}
	}
	var lines []string
	oldNo, newNo := 1, 1
	for i := 0; i < len(ops); {
		if !keep[i] {
			if ops[i].kind != '+' {
				oldNo++
			}
			if ops[i].kind != '-' {
				newNo++
			}
			i++
			continue
		}
		j := i
		var oc, nc int
		for ; j < len(ops) && keep[j]; j++ {
			if ops[j].kind != '+' {
				oc++
			}
			if ops[j].kind != '-' {
				nc++
			}
		}
		lines = append(lines, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldNo, oc, newNo, nc))
		for ; i < j; i++ {
			lines = append(lines, string(ops[i].kind)+ops[i].text)
			if ops[i].kind != '+' {
				oldNo++
			}
			if ops[i].kind != '-' {
				newNo++
			}
		}
	}
	if len(lines) > maxDiffLines {
		more := len(lines) - maxDiffLines
		lines = append(lines[:maxDiffLines], fmt.Sprintf("... %d more lines are not shown: this is not the whole change", more))
	}
	return strings.Join(lines, "\n")
}

// Diffs is the text difference of every change since the last seal, in the
// order of Pending. files is the folder's snapshot: its bytes are the new
// side, the last seal's blobs the old side.
func (s Store) Diffs(files []FileState) ([]FileDiff, error) {
	changes, err := s.Pending(files)
	if err != nil {
		return nil, err
	}
	base := map[string]string{}
	if s.HasSeal() {
		if base, err = s.tree("refs/heads/" + Branch); err != nil {
			return nil, err
		}
	}
	now := map[string][]byte{}
	for _, f := range files {
		now[f.Path] = f.data
	}
	var out []FileDiff
	for _, c := range changes {
		var oldText []byte
		if sha, ok := base[c.Path]; ok {
			if oldText, err = s.Blob(sha); err != nil {
				return nil, err
			}
		}
		out = append(out, FileDiff{Path: c.Path, Kind: c.Kind, Text: Unified(oldText, now[c.Path])})
	}
	return out, nil
}
