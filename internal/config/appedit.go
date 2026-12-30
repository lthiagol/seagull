package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/atomicfile"
)

// Entry indents for a list that has no entries to copy the layout from: the
// "  - name:" style of config.example.yaml.
const (
	defaultDashIndent = 2
	defaultKeyIndent  = 4
)

// appEditMu serializes AddApp and RemoveApp in this process, so two edits
// never read the same file and write over each other.
var appEditMu sync.Mutex

// beforeRename runs after the new text is verified and before the file is
// replaced. Tests set it to change the file under an edit.
var beforeRename func()

// chownTemp sets the owner and group of the temp file. Tests replace it to
// make a chown fail the way it does for a service user.
var chownTemp = (*os.File).Chown

// AddApp appends a to the apps: list of the config file at path. Only the
// lines of the new entry are added: every other byte of the file (comments,
// blank lines, quoting, key order) stays as it was. The file is replaced only
// when the new text loads as the old config with the entry added.
func AddApp(path string, a App) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	for _, o := range old.Apps {
		if o.Name == a.Name {
			return fmt.Errorf("app %q is already in %s", a.Name, path)
		}
	}
	text, err := spliceAdd(raw, a)
	if err != nil {
		return err
	}
	want := *old
	want.Apps = append(append([]App(nil), old.Apps...), a)
	return commitEdit(target, raw, text, &want, "the app")
}

// RemoveApp deletes the entry named name from the apps: list of the config
// file at path, with the same byte-preserving rules as AddApp. When it was the
// only entry, the key stays as `apps: []`.
func RemoveApp(path, name string) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	want := make([]App, 0, len(old.Apps))
	found := false
	for _, o := range old.Apps {
		if o.Name == name {
			found = true
			continue
		}
		want = append(want, o)
	}
	if !found {
		return fmt.Errorf("no app named %q in %s", name, path)
	}
	text, err := spliceRemove(raw, name)
	if err != nil {
		return err
	}
	cfg := *old
	cfg.Apps = want
	return commitEdit(target, raw, text, &cfg, "the app")
}

// readForEdit resolves path through symlinks, so an edit replaces the file a
// link points at, and loads it. A file that does not load is not edited.
func readForEdit(path string) (string, []byte, *Config, error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, nil, err
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return "", nil, nil, err
	}
	old, err := Load(target)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%s does not load, fix it before editing: %w", path, err)
	}
	return target, raw, old, nil
}

// listKind names a block list a splice edits, for its error messages.
type listKind struct {
	label string // the key: "apps"
	hint  string // the start of an entry: "- name: ..."
	noun  string // one entry: "an app"
}

var appsKind = listKind{label: "apps", hint: "- name: ...", noun: "an app"}

// spliceAdd returns the config text with a's entry added to the apps: list.
func spliceAdd(raw []byte, a App) ([]byte, error) {
	lines, final, err := splitConfig(raw)
	if err != nil {
		return nil, err
	}
	key, val, err := appsNodes(raw)
	if err != nil {
		return nil, err
	}
	render := func(dash, keyInd int) ([]string, error) { return renderEntry(a, dash, keyInd) }
	if key == nil {
		entry, err := render(defaultDashIndent, defaultKeyIndent)
		if err != nil {
			return nil, err
		}
		lines = append(lines, "apps:")
		lines = append(lines, entry...)
		return joinConfig(lines, true), nil
	}
	return spliceListAdd(lines, final, key, val, appsKind, render)
}

// spliceListAdd adds the entry render writes to the list val of key. An
// empty list takes the default indents, counted from the key's column.
func spliceListAdd(lines []string, final bool, key, val *yaml.Node, k listKind, render func(dash, keyInd int) ([]string, error)) ([]byte, error) {
	switch {
	case val.Kind == yaml.SequenceNode && val.Style&yaml.FlowStyle != 0 && len(val.Content) > 0:
		return nil, fmt.Errorf("%s: is a flow list with entries: write it as a block list (%s) to add %s by hand", k.label, k.hint, k.noun)
	case val.Kind == yaml.ScalarNode && val.Tag == "!!null" && val.Value != "":
		return nil, fmt.Errorf("%s: has an inline null value: write it as a bare %s: or a block list to add %s by hand", k.label, k.label, k.noun)
	case val.Kind == yaml.ScalarNode && val.Tag == "!!null", val.Kind == yaml.SequenceNode && len(val.Content) == 0:
		// key: / key: [] : the entry goes below the key, and the brackets
		// of an empty flow list go.
		if val.Kind == yaml.SequenceNode {
			if err := emptyFlowToBare(lines, key, k); err != nil {
				return nil, err
			}
		}
		base := key.Column - 1
		entry, err := render(base+defaultDashIndent, base+defaultKeyIndent)
		if err != nil {
			return nil, err
		}
		return joinConfig(insertLines(lines, key.Line, entry), final), nil
	case val.Kind != yaml.SequenceNode:
		return nil, fmt.Errorf("%s: is not a list", k.label)
	}
	lay := blockLayout(lines, key, val)
	entry, err := render(lay.dashIndent, lay.keyIndent)
	if err != nil {
		return nil, err
	}
	last := lay.spans[len(lay.spans)-1].end
	return joinConfig(insertLines(lines, last+1, entry), final), nil
}

// spliceRemove returns the config text with the entry named name deleted.
func spliceRemove(raw []byte, name string) ([]byte, error) {
	lines, final, err := splitConfig(raw)
	if err != nil {
		return nil, err
	}
	key, val, err := appsNodes(raw)
	if err != nil {
		return nil, err
	}
	if key == nil || val.Kind != yaml.SequenceNode || len(val.Content) == 0 {
		return nil, fmt.Errorf("no block list of apps to remove %q from", name)
	}
	match := func(item *yaml.Node) (bool, error) {
		var probe struct {
			Name string `yaml:"name"`
		}
		if err := item.Decode(&probe); err != nil {
			return false, err
		}
		return probe.Name == name, nil
	}
	return spliceListRemove(lines, final, key, val, appsKind, match, fmt.Sprintf("no app named %q in the apps: list", name))
}

// spliceListRemove deletes the first entry of the block list val that match
// accepts; notFound is the error when none does. When it was the only entry,
// the key stays as `key: []`.
func spliceListRemove(lines []string, final bool, key, val *yaml.Node, k listKind, match func(*yaml.Node) (bool, error), notFound string) ([]byte, error) {
	if val.Style&yaml.FlowStyle != 0 {
		return nil, fmt.Errorf("%s: is a flow list: write it as a block list (%s) to remove %s by hand", k.label, k.hint, k.noun)
	}
	lay := blockLayout(lines, key, val)
	idx := -1
	for i, item := range val.Content {
		ok, err := match(item)
		if err != nil {
			return nil, err
		}
		if ok {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, errors.New(notFound)
	}
	// The key line is above every entry, so deleting entries first leaves its
	// index valid.
	start, end := lay.spans[idx].start, lay.spans[idx].end
	// An entry between two blank lines takes the one after it, so the list
	// keeps a single separator.
	if start > 0 && end+1 < len(lines) && strings.TrimSpace(lines[start-1]) == "" && strings.TrimSpace(lines[end+1]) == "" {
		end++
	}
	lines = deleteLines(lines, start, end)
	if len(val.Content) == 1 {
		lines[key.Line-1] = addEmptyFlow(lines[key.Line-1], key.Column)
	}
	return joinConfig(lines, final), nil
}

// appsNodes finds the apps: key and its value in the config text. Both are nil
// when the file has no apps: key.
func appsNodes(raw []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil, nil
	}
	key, val := mapKey(doc.Content[0], "apps")
	if val != nil && val.Kind == yaml.AliasNode {
		return nil, nil, errors.New("apps: is an alias: write the list out to edit it by hand")
	}
	return key, val, nil
}

// mapKey finds key name in the mapping m: the key node and its value, both
// nil when m is not a mapping or has no such key.
func mapKey(m *yaml.Node, name string) (*yaml.Node, *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == name {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

// entrySpan is the 0-based, inclusive line range of one apps: entry.
type entrySpan struct{ start, end int }

// appsLayout is where the entries of a block list sit: one span per entry,
// and the indents a new entry copies.
type appsLayout struct {
	spans      []entrySpan
	dashIndent int
	keyIndent  int
}

// blockLayout finds the line spans of the entries of a block apps: list.
//
// An entry's body runs from its "-" line to its last content line, where
// content is any non-blank line except a comment indented at or left of the
// dash. Comments and blank lines after a body belong to no entry, so they stay
// when an entry is removed. A comment directly above an entry (no blank line
// between) belongs to that entry, the first one included. Not when a
// commented-out entry is among them: which lines are whose is then not known,
// so they all stay. The last body ends before the next top-level key, or at
// the end of the file.
func blockLayout(lines []string, key, val *yaml.Node) appsLayout {
	n := len(val.Content)
	dashes := make([]int, n)
	for i, item := range val.Content {
		d := item.Line - 1
		for d > 0 && !isDashLine(lines[d]) {
			d--
		}
		dashes[i] = d
	}
	dashIndent := indentOf(lines[dashes[0]])
	keyIndent := defaultKeyIndent
	if first := val.Content[0]; first.Style&yaml.FlowStyle == 0 && len(first.Content) > 0 {
		keyIndent = first.Content[0].Column - 1
	}
	ends := make([]int, n)
	for i := range val.Content {
		var limit int
		if i+1 < n {
			limit = dashes[i+1]
		} else {
			limit = blockEnd(lines, dashes[i]+1, key.Column-1)
		}
		ends[i] = dashes[i]
		for j := dashes[i] + 1; j < limit; j++ {
			if isContent(lines[j], dashIndent) {
				ends[i] = j
			}
		}
	}
	spans := make([]entrySpan, n)
	prev := key.Line - 1
	for i := range val.Content {
		head := dashes[i]
		for head-1 > prev && isLowComment(lines[head-1], dashIndent) {
			head--
			if isCommentedEntry(lines[head]) {
				head = dashes[i]
				break
			}
		}
		spans[i] = entrySpan{start: head, end: ends[i]}
		prev = ends[i]
	}
	return appsLayout{spans: spans, dashIndent: dashIndent, keyIndent: keyIndent}
}

// blockEnd is the first line from `from` that ends the apps: block: a
// non-blank, non-comment line indented left of the key, or at the key's
// column unless it is another "-" entry. len(lines) when none does.
func blockEnd(lines []string, from, keyIndent int) int {
	for j := from; j < len(lines); j++ {
		t := strings.TrimSpace(lines[j])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		ind := indentOf(lines[j])
		if ind < keyIndent || (ind == keyIndent && !strings.HasPrefix(t, "-")) {
			return j
		}
	}
	return len(lines)
}

// isContent reports whether a line is part of an entry body: not blank, and
// not a comment at or left of the dash.
func isContent(line string, dashIndent int) bool {
	t := strings.TrimSpace(line)
	return t != "" && !(strings.HasPrefix(t, "#") && indentOf(line) <= dashIndent)
}

// isLowComment reports whether a line is a comment at or left of the dash.
func isLowComment(line string, dashIndent int) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "#") && indentOf(line) <= dashIndent
}

// isCommentedEntry reports whether a comment line starts a list entry that is
// commented out ("# - name: x"), and not a rule such as "# -----".
func isCommentedEntry(line string) bool {
	return strings.HasPrefix(strings.TrimLeft(strings.TrimSpace(line), "# \t"), "- ")
}

// isDashLine reports whether a line starts with a sequence "-".
func isDashLine(line string) bool {
	t := strings.TrimLeft(line, " ")
	return t == "-" || strings.HasPrefix(t, "- ")
}

// indentOf counts the leading spaces of a line.
func indentOf(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// renderEntry writes a as a block list entry: the dash at dashIndent, the
// keys at keyIndent. Keys come in the order of the App fields; empty values
// and a false autoSync are left out.
func renderEntry(a App, dashIndent, keyIndent int) ([]string, error) {
	// raw values are written as they are: a bool and a duration are not strings.
	type field struct {
		key, val string
		raw      bool
	}
	var fields []field
	for _, f := range []field{
		{key: "name", val: a.Name}, {key: "repo", val: a.Repo}, {key: "ref", val: a.Ref},
		{key: "path", val: a.Path}, {key: "host", val: a.Host},
	} {
		if f.val != "" {
			fields = append(fields, f)
		}
	}
	if a.AutoSync {
		fields = append(fields, field{key: "autoSync", val: "true", raw: true})
	}
	if a.Interval != 0 {
		fields = append(fields, field{key: "interval", val: DurationText(time.Duration(a.Interval)), raw: true})
	}
	if a.SecretEnv != "" {
		fields = append(fields, field{key: "secretEnv", val: a.SecretEnv})
	}
	// The first key sits on the dash line, so the gap after the dash is what
	// puts it at keyIndent.
	gap := max(keyIndent-dashIndent-1, 1)
	out := make([]string, 0, len(fields))
	for i, f := range fields {
		v := f.val
		if !f.raw {
			var err error
			if v, err = yamlScalar(f.val); err != nil {
				return nil, fmt.Errorf("%s: %w", f.key, err)
			}
		}
		text := f.key + ": " + v
		if i == 0 {
			out = append(out, strings.Repeat(" ", dashIndent)+"-"+strings.Repeat(" ", gap)+text)
		} else {
			out = append(out, strings.Repeat(" ", keyIndent)+text)
		}
	}
	return out, nil
}

// yamlScalar quotes a value as yaml.Marshal does, so a ":" or "#" in it
// round-trips. A value that would span lines is refused: the entry is written
// line by line.
func yamlScalar(v string) (string, error) {
	if strings.ContainsAny(v, "\r\n") {
		return "", errors.New("a value may not span lines")
	}
	q, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	s := strings.TrimSuffix(string(q), "\n")
	if strings.Contains(s, "\n") {
		return "", errors.New("a value may not span lines")
	}
	return s, nil
}

// emptyFlowToBare removes the "[]" of an empty flow list key, leaving the key
// bare: `apps: []  # none` becomes `apps:  # none`.
func emptyFlowToBare(lines []string, key *yaml.Node, k listKind) error {
	line := lines[key.Line-1]
	split := fmt.Errorf("%s: [] is split over lines: write it as a bare %s: to add %s by hand", k.label, k.label, k.noun)
	colon, rest, ok := keyColon(line, key.Column)
	if !ok {
		return split
	}
	lb := strings.Index(rest, "[")
	rb := strings.Index(rest, "]")
	if lb < 0 || rb < lb {
		return split
	}
	lines[key.Line-1] = strings.TrimRight(line[:colon+lb], " ") + line[colon+rb+1:]
	return nil
}

// addEmptyFlow writes `[]` after the apps: key, so an emptied list still says
// it has no apps: `apps:  # list` becomes `apps: []  # list`.
func addEmptyFlow(line string, keyCol int) string {
	colon, _, ok := keyColon(line, keyCol)
	if !ok {
		return line
	}
	return line[:colon+1] + " []" + line[colon+1:]
}

// keyColon finds the colon that ends the key starting at column keyCol (1-based)
// of line, and the text after it.
func keyColon(line string, keyCol int) (int, string, bool) {
	start := keyCol - 1
	if start > len(line) {
		return 0, "", false
	}
	i := strings.Index(line[start:], ":")
	if i < 0 {
		return 0, "", false
	}
	colon := start + i
	return colon, line[colon:], true
}

// splitConfig splits the file into lines, without their newlines. final
// reports whether the file ends with one, which a splice keeps.
func splitConfig(raw []byte) ([]string, bool, error) {
	if bytes.ContainsRune(raw, '\r') {
		return nil, false, errors.New("config has CR characters (CRLF line endings): edit it by hand")
	}
	s := string(raw)
	final := strings.HasSuffix(s, "\n")
	if final {
		s = s[:len(s)-1]
	}
	if s == "" && !final {
		return nil, false, nil
	}
	return strings.Split(s, "\n"), final, nil
}

// joinConfig is the inverse of splitConfig.
func joinConfig(lines []string, final bool) []byte {
	s := strings.Join(lines, "\n")
	if final {
		s += "\n"
	}
	return []byte(s)
}

// insertLines returns lines with add put in before index at.
func insertLines(lines []string, at int, add []string) []string {
	out := make([]string, 0, len(lines)+len(add))
	out = append(out, lines[:at]...)
	out = append(out, add...)
	return append(out, lines[at:]...)
}

// deleteLines returns lines without the inclusive range start..end.
func deleteLines(lines []string, start, end int) []string {
	out := make([]string, 0, len(lines)-(end-start+1))
	out = append(out, lines[:start]...)
	return append(out, lines[end+1:]...)
}

// commitEdit replaces the file at target with text, but only when text loads
// as want: the old config with exactly the edit made (what names it for the
// error). raw is the
// file the edit started from. The text is written to a temp file in the same
// directory first and loaded from there: the file is replaced by rename, so a
// reader sees the old file or the new one.
func commitEdit(target string, raw, text []byte, want *Config, what string) error {
	fi, err := os.Stat(target)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".config-*.tmp")
	if err != nil {
		return dirError(target, err)
	}
	defer os.Remove(tmp.Name()) // no-op once renamed into place
	own := func() error {
		return atomicfile.KeepOwner(fi, func(uid, gid int) error { return chownTemp(tmp, uid, gid) })
	}
	if err := atomicfile.Fill(tmp, text, fi.Mode().Perm(), own); err != nil {
		return err
	}
	got, err := Load(tmp.Name())
	if err != nil {
		return fmt.Errorf("the edit would leave a config that does not load (file unchanged): %w", err)
	}
	if !sameConfig(got, want) {
		return fmt.Errorf("the edit would change more than %s (file unchanged)", what)
	}
	if beforeRename != nil {
		beforeRename()
	}
	// Another writer may have changed the file since readForEdit. Replacing it
	// would drop that change, so the edit stops instead.
	now, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	if !bytes.Equal(now, raw) {
		return errors.New("config.yaml changed while editing; try again (file unchanged)")
	}
	if err := atomicfile.Rename(tmp.Name(), target); err != nil {
		return dirError(target, err)
	}
	return nil
}

// dirError says what to do when the config dir cannot take the temp file or
// the rename: the usual cause is an install that skipped the upgrade step.
func dirError(target string, err error) error {
	return fmt.Errorf("cannot write next to %s (the seagull service needs write access to %s; see deploy/systemd/README.md \"Upgrading to v0.6.3\"): %w",
		target, filepath.Dir(target), err)
}

// sameConfig reports whether two configs are equal, an empty list of apps or
// credentials being the same as none.
func sameConfig(a, b *Config) bool {
	ac, bc := *a, *b
	for _, c := range []*Config{&ac, &bc} {
		if len(c.Apps) == 0 {
			c.Apps = nil
		}
		if len(c.Git.Credentials) == 0 {
			c.Git.Credentials = nil
		}
	}
	return reflect.DeepEqual(ac, bc)
}
