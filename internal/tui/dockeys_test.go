package tui

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// keysNamed are the keys in the code spans of text: `j/k` is two, `1-6` is six.
func keysNamed(text string) []string {
	var out []string
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(text, -1) {
		switch span := m[1]; {
		case span == "/":
			out = append(out, span)
		case span == "1-6":
			out = append(out, "1", "2", "3", "4", "5", "6")
		default:
			out = append(out, strings.Split(span, "/")...)
		}
	}
	return out
}

// textBetween is the part of the file at path from the text from to the text to.
func textBetween(t *testing.T, path, from, to string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(data), from)
	part, _, ended := strings.Cut(rest+to, to)
	if !ok || !ended {
		t.Fatalf("%s has no part from %q to %q", path, from, to)
	}
	return part
}

// TestDocKeys: the key list of docs/tui.md has every key that acts on an app, on seagull or
// on the screen. The keys of drafts and previews are in their own sections.
func TestDocKeys(t *testing.T) {
	named := keysNamed(textBetween(t, "../../docs/tui.md", "\n## Keys\n", "\n## "))
	for i := range keymap {
		s := &keymap[i]
		if s.id != "view-docker" && s.id != "compose-raw" && !slices.Contains([]string{groupApp, groupSeagull, groupScreen}, s.group) {
			continue
		}
		if !slices.Contains(named, s.keys[0]) {
			t.Errorf("docs/tui.md does not list %s (%s)", s.keys[0], s.desc)
		}
	}
}

// TestSkillKeys: every key the agent skill names is in the shortcut table, and the numbers
// open what it says.
func TestSkillKeys(t *testing.T) {
	text := textBetween(t, "../skill/SKILL.md.tmpl", "\n## TUI keys that matter\n", "\n## ")
	for _, k := range keysNamed(text) {
		if !slices.ContainsFunc(keymap, func(s shortcut) bool { return slices.Contains(s.keys, k) }) {
			t.Errorf("the skill names the key %q, which does nothing", k)
		}
	}
	for id, opens := range map[string]string{
		"tab-detail": "detail", "tab-activity": "activity", "tab-diff": "diff", "tab-host": "host", "tab-logs": "the app's log", "tab-compose": "compose file",
	} {
		s := keymap[slices.IndexFunc(keymap, func(s shortcut) bool { return s.id == id })]
		if want := "`" + s.keys[0] + "` " + opens; !strings.Contains(text, want) {
			t.Errorf("the skill does not say %q (%s)", want, s.desc)
		}
	}
}
