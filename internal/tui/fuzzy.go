package tui

import "unicode"

// Fuzzy scores: a prefix beats a word-start match, which beats a plain
// subsequence. Within a class a tighter span scores higher.
const (
	fuzzyPrefix    = 3000
	fuzzyWordStart = 2000
	fuzzySubseq    = 1000
)

// fuzzyMatch reports whether pattern is a case-insensitive subsequence of s.
// score ranks the match and idx holds the matched rune indexes of s, for
// highlighting. An empty pattern matches with score 0 and no indexes.
func fuzzyMatch(pattern, s string) (score int, idx []int, ok bool) {
	p := []rune(pattern)
	for i, r := range p {
		p[i] = unicode.ToLower(r)
	}
	if len(p) == 0 {
		return 0, nil, true
	}
	t := []rune(s)
	lower := make([]rune, len(t))
	for i, r := range t {
		lower[i] = unicode.ToLower(r)
	}

	if len(p) <= len(t) && string(lower[:len(p)]) == string(p) {
		return fuzzyPrefix - len(t), seqIndex(len(p)), true
	}
	// Word start: the first character opens a word, and the rest follow in order.
	for i := range lower {
		if lower[i] != p[0] || !wordStart(t, i) {
			continue
		}
		if rest, ok := greedy(lower, p, i); ok {
			return fuzzyWordStart - span(rest), rest, true
		}
	}
	if rest, ok := greedy(lower, p, 0); ok {
		return fuzzySubseq - span(rest), rest, true
	}
	return 0, nil, false
}

// greedy matches p in lower from start, taking each character at its first
// occurrence. It returns the matched indexes.
func greedy(lower, p []rune, start int) ([]int, bool) {
	idx := make([]int, 0, len(p))
	j := 0
	for i := start; i < len(lower) && j < len(p); i++ {
		if lower[i] == p[j] {
			idx = append(idx, i)
			j++
		}
	}
	return idx, j == len(p)
}

// wordStart reports whether rune i of t begins a word: the first rune, or one
// after a separator (-, _, ., or a space).
func wordStart(t []rune, i int) bool {
	if i == 0 {
		return true
	}
	prev := t[i-1]
	return prev == '-' || prev == '_' || prev == '.' || unicode.IsSpace(prev)
}

// span is the distance from the first matched index to the last.
func span(idx []int) int {
	return idx[len(idx)-1] - idx[0]
}

// seqIndex is the indexes 0..n-1.
func seqIndex(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}
