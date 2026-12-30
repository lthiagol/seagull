// Package plaintext makes text from outside (a repo, a daemon) safe to show
// in a terminal. The TUI and the CLI commands share it, so it imports no TUI
// package: the notui build links it too.
package plaintext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text is s as it may be shown: like Line (no escape sequences, control or
// format characters, a tab is a space), but line breaks stay (as \n):
// multi-line errors and summaries wrap where they did.
func Text(s string) string {
	if Clean(s) {
		return s
	}
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s), "\n")
	for i, l := range lines {
		lines[i] = Line(l)
	}
	return strings.Join(lines, "\n")
}

// Clean reports whether Text returns s unchanged: valid UTF-8 and no rune
// that Line drops or maps (C0 controls but \n, ESC, DEL, C1, format
// characters). Most strings are clean, so they skip the rebuild and allocate
// nothing.
func Clean(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		switch {
		case c == '\n', c >= 0x20 && c < 0x7f:
		case c > 0x9f && !unicode.Is(unicode.Cf, c):
		default:
			return false
		}
	}
	return true
}

// Value is Text for a value inside a line (a name, a table cell): a line
// break is a space, so it cannot fake a line of its own.
func Value(s string) string {
	return strings.ReplaceAll(Text(s), "\n", " ")
}

// Line is one line of text as it may be shown: escape sequences are removed,
// the control characters and the format characters (bidi overrides and
// isolates, marks, zero-width joiners) dropped, and a tab becomes a space. It
// cannot style the screen, move the cursor or reorder the text it shows.
//
// Of a sequence that does not end, only the introducer goes: a terminal would
// swallow what follows it, and here that may be text somebody has to read.
func Line(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if n := sequence(s[i:]); n > 0 {
			i += n
			continue
		}
		c, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case c == '\t':
			b.WriteByte(' ')
		case c < 0x20, c >= 0x7f && c <= 0x9f, unicode.Is(unicode.Cf, c), n == 1 && s[i] >= 0x80 && s[i] <= 0x9f:
			// Dropped. The last case is a C1 control as a bare byte.
		default:
			b.WriteRune(c) // U+FFFD for any other invalid byte
		}
		i += n
	}
	return b.String()
}

// sequence is the length of the whole escape sequence s starts with, 0 when
// there is none or it does not end.
func sequence(s string) int {
	kind, n := s[0], 1
	switch {
	case kind == 0x1b && len(s) > 1:
		// ESC and a byte of @ to _ is the two-byte form of a C1 control.
		kind, n = s[1]+0x40, 2
		if s[1] < 0x40 || s[1] > 0x5f {
			return ending(s, 1, 0x20, 0x2f, 0x30)
		}
	case kind < 0x80 || kind > 0x9f:
		return 0
	}
	switch kind {
	case 0x9b: // CSI: parameters, intermediates, a final byte
		for n < len(s) && s[n] >= 0x30 && s[n] <= 0x3f {
			n++
		}
		return ending(s, n, 0x20, 0x2f, 0x40)
	case 0x90, 0x98, 0x9d, 0x9e, 0x9f: // DCS, SOS, OSC, PM, APC: text up to ST
		return stringEnd(s, n, kind == 0x9d)
	}
	return n
}

// ending is the index after the final byte (final to ~) of a sequence, which
// follows any bytes of lo to hi from i on; 0 when another byte is there.
func ending(s string, i int, lo, hi, final byte) int {
	for i < len(s) && s[i] >= lo && s[i] <= hi {
		i++
	}
	if i < len(s) && s[i] >= final && s[i] <= 0x7e {
		return i + 1
	}
	return 0
}

// stringEnd is the index after the terminator of a control string whose text
// starts at i: ST, or BEL when bel is set. It is 0 when the line, or another
// escape, comes first.
func stringEnd(s string, i int, bel bool) int {
	for i < len(s) {
		c, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case bel && c == 0x07:
			return i + 1
		case c == 0x1b:
			if i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			return 0
		case n == 1 && s[i] == 0x9c:
			return i + 1
		case c == '\n', c == '\r', c == 0x18, c == 0x1a, n == 1 && s[i] >= 0x80 && s[i] <= 0x9f:
			return 0
		}
		i += n
	}
	return 0
}
