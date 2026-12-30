package plaintext

import (
	"math/rand"
	"strings"
	"testing"
)

// TestTextAndLine: both drop escape sequences, control and format characters
// and make a tab a space; only Text keeps line breaks. The TUI's tests hold
// the full reference check.
func TestTextAndLine(t *testing.T) {
	for _, c := range []struct{ in, text, line string }{
		{"plain é 😀", "plain é 😀", "plain é 😀"},
		{"a\x1b]0;owned\x07b", "ab", "ab"},
		{"a\x1b]52;c;eA==\x1b\\b", "ab", "ab"},
		{"\x1b[31mred\x1b[0m\tx\x01\x7f", "red x", "red x"},
		{"a\u202eb\u200bc", "abc", "abc"},
		{"one\r\ntwo\rthree\nfour", "one\ntwo\nthree\nfour", "onetwothreefour"},
	} {
		if got := Text(c.in); got != c.text {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.text)
		}
		if got := Line(c.in); got != c.line {
			t.Errorf("Line(%q) = %q, want %q", c.in, got, c.line)
		}
		if got := Clean(c.in); got != (c.in == c.text) {
			t.Errorf("Clean(%q) = %v", c.in, got)
		}
	}
}

// TestUnterminatedKeepsTheText: a sequence that does not end loses its
// introducer only, so it cannot hide the text behind it.
func TestUnterminatedKeepsTheText(t *testing.T) {
	for in, want := range map[string]string{
		"web\x1b]: privileged is refused":       "web]: privileged is refused",
		"web\x9d: privileged":                   "web: privileged",
		"web\x1bP: privileged":                  "webP: privileged",
		"web\x90: privileged":                   "web: privileged",
		"web\x1b_a \x1b^b \x1bXc":               "web_a ^b Xc",
		"web\x1b[":                              "web[",
		"web\x1b[31":                            "web[31",
		"web\x1b[ 8080 is taken":                "web[ 8080 is taken",
		"web\x1b":                               "web",
		"web\x1b]: miner\x1b[31m, \x1b]: other": "web]: miner, ]: other", // another escape cuts it off
		"web\x1b]: miner\x18 x":                 "web]: miner x",
		"web\x1b]: miner\x18 x\x07 y":           "web]: miner x y", // CAN ended it, not BEL
		"web\x1b]: miner\x1a x\x07 y":           "web]: miner x y", // SUB too
		"a\x1b]0;t\nb\x07c":                     "a]0;tbc",         // a line break too
		"a\x1bPq\x07b\x1b\\c":                   "ac",              // BEL ends only an OSC
		"a\x1b]0;\u011b\u015c\x07b":             "ab",              // bytes 9b and 9c inside a rune
		"a\x1b]0;t\x9cb\x9b31mc\x1b(Bd\x1bMe":   "abcde",
	} {
		if got := Line(in); got != want {
			t.Errorf("Line(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Text("one\x1b]\ntwo\x1bP\nthree"); got != "one]\ntwoP\nthree" {
		t.Errorf("Text of three lines = %q", got)
	}
	if got := Value("one\x1b]\r\ntwo"); got != "one] two" {
		t.Errorf("Value = %q", got)
	}
}

// TestNoControlComesThrough: whatever goes in, what comes out is Clean, and
// cleaning it again changes nothing.
func TestNoControlComesThrough(t *testing.T) {
	pieces := []string{"a", "m", "0", ";", " ", "\t", "\n", "\r", "\x1b", "\x1b\x1b", "[", "]", "P", "\\", "\x07", "\x18", "\x7f",
		"\x90", "\x9b", "\x9c", "\x9d", "\u009b", "\u011b", "\u202e", "\xc2", "\xff"}
	rng := rand.New(rand.NewSource(1))
	for range 100000 {
		var b strings.Builder
		for n := rng.Intn(12); n > 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		in := b.String()
		line, text := Line(in), Text(in)
		if !Clean(line) || strings.Contains(line, "\n") || Line(line) != line {
			t.Fatalf("Line(%q) = %q", in, line)
		}
		if !Clean(text) || strings.Count(text, "\n") != strings.Count(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(in), "\n") {
			t.Fatalf("Text(%q) = %q", in, text)
		}
	}
}
