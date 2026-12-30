package manifest

import (
	"fmt"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// volumeList is a service's volumes: as short-syntax strings, the form the rest
// of seagull reads: "source:target[:mode]", or "target" for an anonymous volume.
// A long entry becomes the short one that mounts the same. Its other options
// (propagation, nocopy, ...) are not compared with the container; a change to
// them in the file is drift through the service's digest (Specs). A long tmpfs
// or image mount is left out for the same reason. Targets are clean, and the
// last entry of a target wins, as in compose.
type volumeList struct{ v []string }

func (vl *volumeList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d: volumes: want a list", n.Line)
	}
	at := map[string]int{} // target -> index in all
	var all []string
	for _, e := range n.Content {
		if e.Kind == yaml.AliasNode {
			e = e.Alias
		}
		var target, entry string
		switch e.Kind {
		case yaml.ScalarNode:
			target, entry = shortVolume(e.Value)
		case yaml.MappingNode:
			var lv longVolume
			if err := e.Decode(&lv); err != nil {
				return err
			}
			var err error
			// The error names no path: it is interpolated and may hold a secret.
			if target, entry, err = lv.short(); err != nil {
				return fmt.Errorf("line %d: volume: %w", e.Line, err)
			}
		default:
			return fmt.Errorf("line %d: volumes: unsupported entry", e.Line)
		}
		if i, ok := at[target]; ok {
			all[i] = entry
			continue
		}
		at[target] = len(all)
		all = append(all, entry)
	}
	for _, entry := range all {
		if entry != "" {
			vl.v = append(vl.v, entry)
		}
	}
	return nil
}

// shortVolume returns the target of a short entry, and the entry with that
// target clean.
func shortVolume(s string) (target, entry string) {
	parts := strings.SplitN(s, ":", 3)
	i := min(1, len(parts)-1)
	if parts[i] == "" {
		return s, s // compose refuses it
	}
	parts[i] = path.Clean(parts[i])
	return parts[i], strings.Join(parts, ":")
}

type longVolume struct {
	Type     string  `yaml:"type"`
	Source   string  `yaml:"source"`
	Target   string  `yaml:"target"`
	ReadOnly *string `yaml:"read_only"`
}

// short is the entry in short syntax, "" for a mount that is not compared.
func (lv longVolume) short() (target, entry string, err error) {
	if lv.Target == "" {
		return "", "", fmt.Errorf("target is missing")
	}
	ro, err := lv.readOnly()
	if err != nil {
		return "", "", err
	}
	target = path.Clean(lv.Target)
	if lv.Type == "tmpfs" || lv.Type == "image" { // an image's source may have a tag
		return target, "", nil
	}
	if strings.Contains(lv.Source+lv.Target, ":") {
		return "", "", fmt.Errorf("a path with a colon is not supported")
	}
	src := lv.Source
	switch lv.Type {
	case "bind":
		switch {
		case src == "":
			return "", "", fmt.Errorf("type bind needs a source")
		case !strings.HasPrefix(src, "/") && !strings.HasPrefix(src, ".") && !strings.HasPrefix(src, "~"):
			src = "./" + src // a path even without a slash; short syntax would name a volume
		}
	case "volume":
		if strings.ContainsAny(src, "/~") || strings.HasPrefix(src, ".") {
			return "", "", fmt.Errorf("type volume needs a volume name as its source, not a path")
		}
		if src == "" {
			return target, target, nil
		}
	case "":
		return "", "", fmt.Errorf("type is missing")
	default:
		return "", "", fmt.Errorf("unsupported type (want bind, volume, tmpfs or image)")
	}
	entry = src + ":" + target
	if ro {
		entry += ":ro"
	}
	return target, entry, nil
}

// readOnly reads the words compose takes for a bool, also from a variable.
func (lv longVolume) readOnly() (bool, error) {
	if lv.ReadOnly == nil {
		return false, nil
	}
	switch strings.ToLower(*lv.ReadOnly) {
	case "true", "yes", "y", "on":
		return true, nil
	case "false", "no", "n", "off":
		return false, nil
	}
	return false, fmt.Errorf("read_only: want true or false")
}
