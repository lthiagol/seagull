package config

import (
	"bytes"
	"errors"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// SetInterval changes the top-level interval: key of the config file at path,
// with the byte-preserving rules of SetAppSettings. A key already there keeps
// its line and comment and takes the new value; an absent key is inserted
// before apps:, or at the end of a file without it. 0 is the default: it
// deletes the line. An edit that changes nothing writes nothing.
func SetInterval(path string, interval Duration) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	value := ""
	if interval != 0 {
		value = DurationText(time.Duration(interval))
	}
	text, err := spliceInterval(raw, value)
	if err != nil {
		return err
	}
	if bytes.Equal(text, raw) {
		return nil
	}
	want := *old
	want.Interval = interval
	return commitEdit(target, raw, text, &want, "the interval")
}

// spliceInterval returns raw with the top-level interval: set to value, an
// empty value deleting it.
func spliceInterval(raw []byte, value string) ([]byte, error) {
	lines, final, err := splitConfig(raw)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var root *yaml.Node
	if len(doc.Content) > 0 {
		root = doc.Content[0]
	}
	if root != nil && root.Style&yaml.FlowStyle != 0 {
		return nil, errors.New("the config is a flow mapping ({...}): write it as block keys to change the interval by hand")
	}
	kn, vn := mapKey(root, "interval")
	if kn != nil {
		// A bare interval: has no value to replace: it goes after the colon.
		if value != "" && vn.Tag == "!!null" && vn.Value == "" {
			if colon, _, ok := keyColon(lines[kn.Line-1], kn.Column); ok {
				line := lines[kn.Line-1]
				lines[kn.Line-1] = line[:colon+1] + " " + value + line[colon+1:]
				return joinConfig(lines, final), nil
			}
		}
		return spliceKeyValue(raw, lines, final, kn, vn, "interval", value, "the top-level interval")
	}
	if value == "" {
		return raw, nil
	}
	at, indent := len(lines), 0
	if apps, _ := mapKey(root, "apps"); apps != nil {
		at, indent = apps.Line-1, apps.Column-1
		// Above the comment attached to apps:, so that stays with it. An
		// indented comment belongs to the block before.
		for at > 0 && indentOf(lines[at-1]) == indent && strings.HasPrefix(strings.TrimSpace(lines[at-1]), "#") {
			at--
		}
	} else if root != nil && root.Kind == yaml.MappingNode && len(root.Content) > 0 {
		indent = root.Content[0].Column - 1
	}
	add := strings.Repeat(" ", indent) + "interval: " + value
	// A file with nothing in it gets a final newline.
	return joinConfig(insertLines(lines, at, []string{add}), final || len(lines) == 0), nil
}
