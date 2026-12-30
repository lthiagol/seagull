package config

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// git.credentials entries are edited like apps (AddApp/RemoveApp): only the
// lines of the entry change, and the file is replaced only when it loads as
// the old config with exactly that change. The token file of a new entry
// must exist first: Load checks it.

var credsKind = listKind{label: "credentials", hint: "- host: ...", noun: "a credential"}

// AddCredential appends c to git.credentials of the config file at path,
// creating the git: block or its credentials: key when missing.
func AddCredential(path string, c GitCredential) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	for _, o := range old.Git.Credentials {
		if strings.EqualFold(o.Host, c.Host) {
			return fmt.Errorf("a credential for %s is already in %s", c.Host, path)
		}
	}
	text, err := spliceCredAdd(raw, c)
	if err != nil {
		return err
	}
	want := *old
	want.Git.Credentials = append(append([]GitCredential(nil), old.Git.Credentials...), c)
	return commitEdit(target, raw, text, &want, "the credential")
}

// SetCredentialUser changes the username of host's entry. Only that value
// changes on its line; a comment after it stays.
func SetCredentialUser(path, host, user string) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	want := *old
	want.Git.Credentials = append([]GitCredential(nil), old.Git.Credentials...)
	idx := credIndex(want.Git.Credentials, host)
	if idx < 0 {
		return fmt.Errorf("no credential for %s in %s", host, path)
	}
	want.Git.Credentials[idx].Username = user
	text, err := spliceCredUser(raw, host, user)
	if err != nil {
		return err
	}
	return commitEdit(target, raw, text, &want, "the credential")
}

// RemoveCredential deletes host's entry from git.credentials. When it was
// the only one, the key stays as `credentials: []`.
func RemoveCredential(path, host string) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	idx := credIndex(old.Git.Credentials, host)
	if idx < 0 {
		return fmt.Errorf("no credential for %s in %s", host, path)
	}
	want := *old
	want.Git.Credentials = append(append([]GitCredential(nil), old.Git.Credentials[:idx]...), old.Git.Credentials[idx+1:]...)
	lines, final, err := splitConfig(raw)
	if err != nil {
		return err
	}
	key, val, err := credsNodes(raw)
	if err != nil {
		return err
	}
	if key == nil || val.Kind != yaml.SequenceNode || len(val.Content) == 0 {
		return fmt.Errorf("no block list of credentials to remove %s from", host)
	}
	text, err := spliceListRemove(lines, final, key, val, credsKind, hostMatch(host),
		fmt.Sprintf("no credential for %s in the credentials: list", host))
	if err != nil {
		return err
	}
	return commitEdit(target, raw, text, &want, "the credential")
}

func credIndex(creds []GitCredential, host string) int {
	for i, c := range creds {
		if strings.EqualFold(c.Host, host) {
			return i
		}
	}
	return -1
}

func hostMatch(host string) func(*yaml.Node) (bool, error) {
	return func(item *yaml.Node) (bool, error) {
		var probe struct {
			Host string `yaml:"host"`
		}
		if err := item.Decode(&probe); err != nil {
			return false, err
		}
		return strings.EqualFold(probe.Host, host), nil
	}
}

// gitNodes finds the git: key and its value; nil when there is none.
func gitNodes(raw []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil, nil
	}
	key, val := mapKey(doc.Content[0], "git")
	if val != nil && val.Kind == yaml.AliasNode {
		return nil, nil, errors.New("git: is an alias: write it out to edit it by hand")
	}
	return key, val, nil
}

// credsNodes finds git.credentials: the key and its value; nil when either
// level is missing.
func credsNodes(raw []byte) (*yaml.Node, *yaml.Node, error) {
	_, gval, err := gitNodes(raw)
	if err != nil || gval == nil {
		return nil, nil, err
	}
	key, val := mapKey(gval, "credentials")
	if val != nil && val.Kind == yaml.AliasNode {
		return nil, nil, errors.New("credentials: is an alias: write the list out to edit it by hand")
	}
	return key, val, nil
}

// spliceCredAdd returns the config text with c added to git.credentials.
func spliceCredAdd(raw []byte, c GitCredential) ([]byte, error) {
	lines, final, err := splitConfig(raw)
	if err != nil {
		return nil, err
	}
	render := func(dash, keyInd int) ([]string, error) { return renderCred(c, dash, keyInd) }
	gkey, gval, err := gitNodes(raw)
	if err != nil {
		return nil, err
	}
	if gkey == nil {
		entry, err := render(4, 6)
		if err != nil {
			return nil, err
		}
		lines = append(lines, "git:", "  credentials:")
		lines = append(lines, entry...)
		return joinConfig(lines, true), nil
	}
	key, val, err := credsNodes(raw)
	if err != nil {
		return nil, err
	}
	if key != nil {
		return spliceListAdd(lines, final, key, val, credsKind, render)
	}
	// git: without credentials: the key goes first under git:.
	var ind int
	switch {
	case gval.Kind == yaml.ScalarNode && gval.Tag == "!!null" && gval.Value == "":
		ind = gkey.Column - 1 + defaultDashIndent
	case gval.Kind == yaml.MappingNode && gval.Style&yaml.FlowStyle == 0 && len(gval.Content) > 0:
		ind = gval.Content[0].Column - 1
	default:
		return nil, errors.New("git: is not a block mapping: write it as git: with credentials: below it to add a credential by hand")
	}
	entry, err := render(ind+defaultDashIndent, ind+defaultKeyIndent)
	if err != nil {
		return nil, err
	}
	add := append([]string{strings.Repeat(" ", ind) + "credentials:"}, entry...)
	return joinConfig(insertLines(lines, gkey.Line, add), final), nil
}

// renderCred writes c as a block list entry (host, username, token_file).
func renderCred(c GitCredential, dashIndent, keyIndent int) ([]string, error) {
	gap := max(keyIndent-dashIndent-1, 1)
	var out []string
	for i, f := range [][2]string{{"host", c.Host}, {"username", c.Username}, {"token_file", c.TokenFile}} {
		v, err := yamlScalar(f[1])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f[0], err)
		}
		if i == 0 {
			out = append(out, strings.Repeat(" ", dashIndent)+"-"+strings.Repeat(" ", gap)+f[0]+": "+v)
		} else {
			out = append(out, strings.Repeat(" ", keyIndent)+f[0]+": "+v)
		}
	}
	return out, nil
}

// spliceCredUser returns the config text with the username value of host's
// entry replaced in place.
func spliceCredUser(raw []byte, host, user string) ([]byte, error) {
	lines, final, err := splitConfig(raw)
	if err != nil {
		return nil, err
	}
	_, val, err := credsNodes(raw)
	if err != nil {
		return nil, err
	}
	if val == nil || val.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("no credentials: list holds %s", host)
	}
	if val.Style&yaml.FlowStyle != 0 {
		return nil, errors.New("credentials: is a flow list: write it as a block list (- host: ...) to change a credential by hand")
	}
	match := hostMatch(host)
	for _, item := range val.Content {
		ok, err := match(item)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		_, u := mapKey(item, "username")
		if u == nil || u.Kind != yaml.ScalarNode || item.Style&yaml.FlowStyle != 0 {
			return nil, fmt.Errorf("the credential for %s has no block username: line to change", host)
		}
		line := lines[u.Line-1]
		start := u.Column - 1
		end, ok := scalarEnd(line, start, u)
		if !ok {
			return nil, fmt.Errorf("the username of %s spans lines: change it by hand", host)
		}
		v, err := yamlScalar(user)
		if err != nil {
			return nil, fmt.Errorf("username: %w", err)
		}
		lines[u.Line-1] = line[:start] + v + line[end:]
		return joinConfig(lines, final), nil
	}
	return nil, fmt.Errorf("no credential for %s in the credentials: list", host)
}

// scalarEnd is the index just past the scalar n written at line[start:]:
// plain, single- or double-quoted, on one line.
func scalarEnd(line string, start int, n *yaml.Node) (int, bool) {
	if start >= len(line) {
		return 0, false
	}
	switch n.Style {
	case 0:
		end := start + len(n.Value)
		return end, end <= len(line) && line[start:end] == n.Value
	case yaml.SingleQuotedStyle:
		for i := start + 1; i < len(line); i++ {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, true
			}
		}
	case yaml.DoubleQuotedStyle:
		for i := start + 1; i < len(line); i++ {
			switch line[i] {
			case '\\':
				i++
			case '"':
				return i + 1, true
			}
		}
	}
	return 0, false
}
