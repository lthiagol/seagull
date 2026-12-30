package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/model"
)

// specFile decodes what the spec digests need. Values stay untyped so every
// key of a service is digested whatever its shape, and merge keys and anchors
// are resolved by the decoder.
type specFile struct {
	Include  any                       `yaml:"include"`
	Services map[string]map[string]any `yaml:"services"`
	Networks map[string]any            `yaml:"networks"`
	Configs  map[string]any            `yaml:"configs"`
	Secrets  map[string]any            `yaml:"secrets"`
}

// FileSpecs is the entry of model.ComposeProject.Specs, under a name no service
// has, for the top-level keys that say other files are part of the project.
const FileSpecs = ""

// parseSpecs digests every key each service sets (model.ComposeProject.Specs).
// Extension keys (x-) are not part of a service. Env and label values are
// never digested, only their names and whether each has a value: the values
// are compared live. A service whose profiles are inactive has its entry too:
// that is how its container is told from one that the file does not name.
func parseSpecs(root *yaml.Node) (map[string]map[string]string, error) {
	var sf specFile
	if err := root.Decode(&sf); err != nil {
		return nil, decodeError(err, root, nil)
	}
	out := make(map[string]map[string]string, len(sf.Services))
	defBytes := 0
	for name, raw := range sf.Services {
		specs := map[string]string{}
		for key, val := range raw {
			if strings.HasPrefix(key, "x-") {
				continue
			}
			var (
				d   string
				err error
			)
			if key == "environment" || key == "labels" {
				d, err = digest(keyNames(val))
			} else {
				d, err = digest(val)
			}
			if err != nil {
				return nil, fmt.Errorf("service %q: %s: %w", name, key, err)
			}
			specs[key] = d
		}
		for key, defs := range map[string]map[string]any{
			"networks (top level)": usedDefs(serviceNetworks(raw), sf.Networks),
			model.SpecConfigDefs:   usedDefs(sourceNames(raw["configs"]), sf.Configs),
			model.SpecSecretDefs:   usedDefs(sourceNames(raw["secrets"]), sf.Secrets),
		} {
			if len(defs) == 0 {
				continue
			}
			d, n, err := digestSize(defs)
			if err != nil {
				return nil, fmt.Errorf("service %q: %s: %w", name, key, err)
			}
			if defBytes += n; defBytes > maxDefBytes {
				return nil, errDefBytes
			}
			specs[key] = d
		}
		out[name] = specs
	}
	if !emptyValue(sf.Include) {
		d, err := digest(sf.Include)
		if err != nil {
			return nil, fmt.Errorf("include: %w", err)
		}
		out[FileSpecs] = map[string]string{"include": d}
	}
	return out, nil
}

// keyNames lists, sorted, the names of an environment or labels value: a
// mapping's keys, or the part of each list entry before its "=". A name that
// has a value, even an empty one, ends in "=": FOO=bar and a bare FOO differ.
func keyNames(v any) []any {
	var names []string
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			names = append(names, valueMark(k, x != nil))
		}
	case map[any]any:
		for k, x := range t {
			names = append(names, valueMark(fmt.Sprint(k), x != nil))
		}
	case []any:
		for _, item := range t {
			k, _, ok := strings.Cut(fmt.Sprint(item), "=")
			names = append(names, valueMark(k, ok))
		}
	}
	sort.Strings(names)
	out := make([]any, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

func valueMark(name string, hasValue bool) string {
	if hasValue {
		return name + "="
	}
	return name
}

// serviceNetworks names the networks a service uses. A service with no
// networks: key is on `default` unless network_mode says otherwise.
func serviceNetworks(svc map[string]any) []string {
	if _, ok := svc["networks"]; !ok && svc["network_mode"] == nil {
		return []string{"default"}
	}
	return networkNames(svc["networks"])
}

// sourceNames names the top-level entries a service's configs or secrets list
// uses: the short form is the name, the long form has it under source.
func sourceNames(v any) []string {
	list, _ := v.([]any)
	var names []string
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			item = m["source"]
		}
		names = append(names, fmt.Sprint(item))
	}
	return names
}

// usedDefs returns the top-level definitions of the given names, keeping only
// the non-empty ones. Empty when none has a definition, so a bare `default:`
// network adds no spec.
func usedDefs(names []string, defs map[string]any) map[string]any {
	out := map[string]any{}
	for _, name := range names {
		if def := defs[name]; !emptyValue(def) {
			out[name] = def
		}
	}
	return out
}

func networkNames(v any) []string {
	var names []string
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			names = append(names, fmt.Sprint(item))
		}
	case map[string]any:
		for k := range t {
			names = append(names, k)
		}
	case map[any]any:
		for k := range t {
			names = append(names, fmt.Sprint(k))
		}
	}
	return names
}

func emptyValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(t) == 0
	case map[any]any:
		return len(t) == 0
	}
	return false
}

// digest is the first 12 bytes of sha256 over the canonical encoding of v,
// hex. Formatting, comments and map key order do not reach it.
func digest(v any) (string, error) {
	d, _, err := digestSize(v)
	return d, err
}

// digestSize is digest with the size of the encoding.
func digestSize(v any) (string, int, error) {
	b, err := json.Marshal(canonical(v))
	if err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12]), len(b), nil
}

// canonical rewrites a decoded YAML value so that json.Marshal of it is one
// fixed byte string: maps get string keys (json sorts them), and scalars
// become their text, so `80` and `"80"` encode alike, as compose reads them.
// Non-string map keys are tagged with their type, so no two keys collide.
func canonical(v any) any {
	switch t := v.(type) {
	case nil:
		return nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = canonical(x)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[fmt.Sprintf("%T:%v", k, k)] = canonical(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = canonical(x)
		}
		return out
	}
	return fmt.Sprint(v)
}
