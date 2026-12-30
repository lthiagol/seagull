package config

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// SetAppSettings changes the autoSync and interval keys of the config app name
// in the file at path, with the byte-preserving rules of AddApp. A key already
// in the entry keeps its line and comment and takes the new value; an absent
// key is inserted after the entry's last line. A nil field is left as it is,
// and an edit that changes nothing writes nothing.
func SetAppSettings(path, name string, autoSync *bool, interval *Duration) error {
	appEditMu.Lock()
	defer appEditMu.Unlock()
	target, raw, old, err := readForEdit(path)
	if err != nil {
		return err
	}
	idx := -1
	for i, a := range old.Apps {
		if a.Name == name {
			idx = i
		}
	}
	if idx < 0 {
		return fmt.Errorf("no app named %q in %s", name, path)
	}
	want := *old
	want.Apps = append([]App(nil), old.Apps...)
	text := raw
	if autoSync != nil {
		want.Apps[idx].AutoSync = *autoSync
		// autoSync false is the default: it is written only over a key that
		// is already there.
		if text, err = spliceAppKey(text, name, "autoSync", strconv.FormatBool(*autoSync), *autoSync); err != nil {
			return err
		}
	}
	if interval != nil {
		want.Apps[idx].Interval = *interval
		// An interval of 0 is the default: its line goes.
		v := ""
		if *interval != 0 {
			v = DurationText(time.Duration(*interval))
		}
		if text, err = spliceAppKey(text, name, "interval", v, true); err != nil {
			return err
		}
	}
	if bytes.Equal(text, raw) {
		return nil
	}
	return commitEdit(target, raw, text, &want, "the app")
}

// spliceAppKey returns raw with key of the apps: entry name set to value. A
// present key is replaced in its line; an empty value deletes it. An absent
// key is inserted only when insert is set, and an empty value never inserts.
func spliceAppKey(raw []byte, name, key, value string, insert bool) ([]byte, error) {
	lines, final, err := splitConfig(raw)
	if err != nil {
		return nil, err
	}
	k, val, err := appsNodes(raw)
	if err != nil {
		return nil, err
	}
	if k == nil || val.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("no block list of apps holds %s", name)
	}
	if val.Style&yaml.FlowStyle != 0 {
		return nil, errors.New("apps: is a flow list: write it as a block list (- name: ...) to change an app by hand")
	}
	idx, err := appEntry(val, name)
	if err != nil {
		return nil, err
	}
	if idx < 0 {
		return nil, fmt.Errorf("no app named %q in the apps: list", name)
	}
	item := val.Content[idx]
	if item.Style&yaml.FlowStyle != 0 {
		return nil, fmt.Errorf("the app %s is a flow entry: write it as a block entry to change it by hand", name)
	}
	kn, vn := mapKey(item, key)
	if kn == nil {
		if value == "" || !insert {
			return raw, nil
		}
		// The keys of the entry sit at the column of its first key.
		lay := blockLayout(lines, k, val)
		add := strings.Repeat(" ", item.Content[0].Column-1) + key + ": " + value
		return joinConfig(insertLines(lines, lay.spans[idx].end+1, []string{add}), final), nil
	}
	return spliceKeyValue(raw, lines, final, kn, vn, key, value, key+" of "+name)
}

// spliceKeyValue sets the value of a key that is already there, in its line: an
// empty value deletes the line. raw is returned when the key already holds
// value. what names the key in the refusals.
func spliceKeyValue(raw []byte, lines []string, final bool, kn, vn *yaml.Node, key, value, what string) ([]byte, error) {
	if vn.Kind != yaml.ScalarNode || vn.Line != kn.Line {
		return nil, fmt.Errorf("%s is not a one-line value: change it by hand", what)
	}
	if sameAppValue(key, vn, value) {
		return raw, nil
	}
	line := lines[vn.Line-1]
	if value == "" {
		// A key that shares its line (the dash of an entry starting with it)
		// cannot be deleted by its line.
		if !strings.HasPrefix(strings.TrimSpace(line), key+":") {
			return nil, fmt.Errorf("%s shares its line: remove it by hand", what)
		}
		return joinConfig(deleteLines(lines, kn.Line-1, kn.Line-1), final), nil
	}
	start := vn.Column - 1
	end, ok := scalarEnd(line, start, vn)
	if !ok {
		return nil, fmt.Errorf("%s is not a one-line value: change it by hand", what)
	}
	lines[vn.Line-1] = line[:start] + value + line[end:]
	return joinConfig(lines, final), nil
}

// sameAppValue reports whether the scalar vn already holds value, so the edit
// leaves its line alone: 90s is the same interval as 1m30s, and yes the same
// autoSync as true. An empty value (delete) is never the same.
func sameAppValue(key string, vn *yaml.Node, value string) bool {
	switch key {
	case "interval":
		want, err := time.ParseDuration(value)
		if err != nil {
			return false
		}
		got, err := time.ParseDuration(vn.Value)
		return err == nil && got == want
	case "autoSync":
		var got bool
		return vn.Decode(&got) == nil && strconv.FormatBool(got) == value
	}
	return false
}

// appEntry is the index of the entry named name in the block list val, -1 when
// there is none.
func appEntry(val *yaml.Node, name string) (int, error) {
	for i, item := range val.Content {
		var probe struct {
			Name string `yaml:"name"`
		}
		if err := item.Decode(&probe); err != nil {
			return -1, err
		}
		if probe.Name == name {
			return i, nil
		}
	}
	return -1, nil
}

// DurationText is d as the config writes it: Go's duration form without its
// zero tails, so 1m is "1m" (not "1m0s") and 1h30m is "1h30m". It parses back
// to d.
func DurationText(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
