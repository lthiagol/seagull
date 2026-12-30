package tui

import (
	"reflect"
	"testing"
)

// TestFuzzyMatch: the match class, the highlighted indexes and the rejects.
func TestFuzzyMatch(t *testing.T) {
	tests := []struct {
		name, pattern, s string
		ok               bool
		idx              []int
		class            int // 3 prefix, 2 word-start, 1 subsequence, 0 none
	}{
		{"prefix", "blo", "blog", true, []int{0, 1, 2}, 3},
		{"prefix is case-insensitive", "BLO", "blog-api", true, []int{0, 1, 2}, 3},
		{"word start after dash", "blog", "demo-blog", true, []int{5, 6, 7, 8}, 2},
		{"word start after underscore", "api", "blog_api", true, []int{5, 6, 7}, 2},
		{"word start after dot", "api", "blog.api", true, []int{5, 6, 7}, 2},
		{"word start after space", "api", "blog api", true, []int{5, 6, 7}, 2},
		{"subsequence", "og", "blog", true, []int{2, 3}, 1},
		{"subsequence inside a word", "lg", "blog", true, []int{1, 3}, 1},
		{"no match", "xyz", "blog", false, nil, 0},
		{"pattern longer than name", "blogger", "blog", false, nil, 0},
		{"order matters", "gb", "blog", false, nil, 0},
		{"empty pattern", "", "blog", true, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			score, idx, ok := fuzzyMatch(tt.pattern, tt.s)
			if ok != tt.ok {
				t.Fatalf("fuzzyMatch(%q, %q) ok = %v, want %v", tt.pattern, tt.s, ok, tt.ok)
			}
			if !reflect.DeepEqual(idx, tt.idx) {
				t.Errorf("idx = %v, want %v", idx, tt.idx)
			}
			if tt.ok && tt.pattern != "" {
				if got := scoreClass(score); got != tt.class {
					t.Errorf("score %d is class %d, want %d", score, got, tt.class)
				}
			}
		})
	}
}

// scoreClass maps a matching fuzzy score back to its class: the class scores
// are 1000 apart and a span is well under 1000 cells.
func scoreClass(score int) int {
	switch {
	case score > fuzzyWordStart:
		return 3
	case score > fuzzySubseq:
		return 2
	}
	return 1
}

// TestFuzzyRanking: prefix > word-start > subsequence, and a tighter span
// ranks above a looser one in the same class.
func TestFuzzyRanking(t *testing.T) {
	pattern := "blog"
	prefix, _, _ := fuzzyMatch(pattern, "blog")
	wordStart, _, _ := fuzzyMatch(pattern, "demo-blog")
	subseq, _, _ := fuzzyMatch(pattern, "bxlxoxg")
	if !(prefix > wordStart && wordStart > subseq) {
		t.Errorf("want prefix > word-start > subsequence, got %d, %d, %d", prefix, wordStart, subseq)
	}
	tight, _, _ := fuzzyMatch("bg", "bog")
	loose, _, _ := fuzzyMatch("bg", "bxxxxg")
	if tight <= loose {
		t.Errorf("tighter span should rank higher: tight %d, loose %d", tight, loose)
	}
	short, _, _ := fuzzyMatch("blo", "blog")
	long, _, _ := fuzzyMatch("blo", "blog-api-gateway")
	if short <= long {
		t.Errorf("a shorter prefix name should rank higher: short %d, long %d", short, long)
	}
}

// TestFuzzyUnicode: matching works on runes, so accents and case fold, and
// the indexes count runes, not bytes.
func TestFuzzyUnicode(t *testing.T) {
	score, idx, ok := fuzzyMatch("ÉC", "café-école")
	if !ok {
		t.Fatalf("fuzzyMatch(ÉC, café-école) = no match, score %d", score)
	}
	if want := []int{5, 6}; !reflect.DeepEqual(idx, want) {
		t.Errorf("idx = %v, want rune indexes %v", idx, want)
	}
	if _, idx, ok := fuzzyMatch("cf", "café"); !ok || !reflect.DeepEqual(idx, []int{0, 2}) {
		t.Errorf("cf in café: ok %v idx %v, want rune indexes [0 2]", ok, idx)
	}
}
