package sync

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
)

// maskedValue replaces a secret in the rendered compose file.
const maskedValue = "***"

// MaskedEnv is the interpolation environment for the rendered Compose view,
// with the diff's precedence (process env over the .env / secret file).
// Every non-empty value from fileEnv is masked; a process-env value is masked
// when its name holds a secret word. Empty values stay empty so ${VAR:-x}
// resolves as it does for the diff.
func MaskedEnv(fileEnv map[string]string, environ []string) map[string]string {
	env := map[string]string{}
	for k, v := range fileEnv {
		env[k] = maskIfSet(v)
	}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if hasSecretWord(asciiLower(k)) {
			v = maskIfSet(v)
		}
		env[k] = v
	}
	return env
}

func maskIfSet(v string) string {
	if v == "" {
		return ""
	}
	return maskedValue
}

// RenderCompose interpolates raw with the masked environment of fileEnv
// (see MaskedEnv, over the process environment), redacts every scalar and
// comment with the argv cut-off (displayArgv), masks mapping values whose key
// holds a secret word, and re-serializes the YAML. Marks are the rendered
// lines of the services and changed fields of items.
func RenderCompose(raw []byte, fileEnv map[string]string, items []model.DiffItem) (string, []model.ComposeMark, error) {
	root, err := manifest.InterpolateDocument(raw, MaskedEnv(fileEnv, os.Environ()))
	if err != nil {
		return "", nil, err
	}
	ex := &expander{origin: map[*yaml.Node]*yaml.Node{}}
	root, err = ex.expand(root, 0)
	if err != nil {
		return "", nil, err
	}
	redactNode(root)
	ex.unifyMasks()
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return "", nil, err
	}
	_ = enc.Close()
	out := buf.String()
	var again yaml.Node
	if err := yaml.Unmarshal(buf.Bytes(), &again); err != nil {
		return out, nil, nil
	}
	return out, composeMarks(&again, items), nil
}

// redactNode masks credentials in place: every string scalar is cut like
// one argv token, argv-shaped lists (argvKeys) also follow displayArgv's
// next-token rule, and a mapping value whose key holds a secret word is
// masked whole.
func redactNode(n *yaml.Node) {
	if n == nil {
		return
	}
	redactComments(n)
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			redactNode(c)
		}
	case yaml.ScalarNode:
		if n.Tag == "!!str" {
			n.Value, _ = redactArgvToken(n.Value)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			redactNode(c)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			redactComments(k)
			if v.Kind == yaml.ScalarNode && v.Value != "" && hasSecretWord(asciiLower(k.Value)) {
				redactComments(v)
				v.Value, v.Tag, v.Style = maskedValue, "!!str", 0
				continue
			}
			if v.Kind == yaml.SequenceNode && argvKeys[k.Value] {
				redactArgvSeq(v)
				continue
			}
			redactNode(v)
		}
	}
}

// argvKeys are the keys whose list value is one argv (service command,
// entrypoint, healthcheck test): a secret flag item masks the next item.
var argvKeys = map[string]bool{"command": true, "entrypoint": true, "test": true}

// Expansion limits: an alias bomb fails fast instead of rendering.
const (
	expandMaxNodes = 100000
	expandMaxDepth = 64
)

var errTooLarge = errors.New("compose file too large to render")

// expander expands a document (see expand). origin maps each scalar copy
// to the source node it came from, so copies of one anchored value can be
// masked alike (unifyMasks).
type expander struct {
	count  int
	origin map[*yaml.Node]*yaml.Node
}

// unifyMasks runs after redaction: when any copy of a source scalar was
// masked, every copy of it takes that masked form, so an anchor's
// definition (or another use) never shows what one use site hides.
func (x *expander) unifyMasks() {
	masked := map[*yaml.Node]string{}
	for cp, src := range x.origin {
		if cp.Value != src.Value {
			if prev, ok := masked[src]; ok && prev != cp.Value {
				masked[src] = maskedValue // two cuts differ: hide it all
			} else {
				masked[src] = cp.Value
			}
		}
	}
	for cp, src := range x.origin {
		if v, ok := masked[src]; ok && cp.Value == src.Value {
			cp.Value, cp.Tag, cp.Style = v, "!!str", 0
		}
	}
}

// expand returns a deep copy of n with every alias replaced by a copy of
// its target, merge keys (<<) applied — explicit keys win, earlier merge
// sources win over later — and anchors dropped, so every value is a literal
// at its use site. Past the node or depth limit it fails (no partial render).
func (x *expander) expand(n *yaml.Node, depth int) (*yaml.Node, error) {
	x.count++
	if x.count > expandMaxNodes || depth > expandMaxDepth {
		return nil, errTooLarge
	}
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return nil, fmt.Errorf("compose: dangling alias *%s", n.Value)
		}
		return x.expand(n.Alias, depth+1)
	}
	c := *n
	c.Anchor, c.Alias, c.Content = "", nil, nil
	if n.Kind == yaml.ScalarNode {
		x.origin[&c] = n
	}
	if n.Kind != yaml.MappingNode {
		for _, child := range n.Content {
			e, err := x.expand(child, depth+1)
			if err != nil {
				return nil, err
			}
			c.Content = append(c.Content, e)
		}
		return &c, nil
	}
	has := map[string]bool{}
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.ScalarNode && (k.Tag == "!!merge" || k.Value == "<<") {
			merges = append(merges, v)
			continue
		}
		ek, err := x.expand(k, depth+1)
		if err != nil {
			return nil, err
		}
		ev, err := x.expand(v, depth+1)
		if err != nil {
			return nil, err
		}
		has[ek.Value] = true
		c.Content = append(c.Content, ek, ev)
	}
	for _, m := range merges {
		src, err := x.expand(m, depth+1)
		if err != nil {
			return nil, err
		}
		sources := []*yaml.Node{src}
		if src.Kind == yaml.SequenceNode {
			sources = src.Content
		}
		for _, sm := range sources {
			if sm.Kind != yaml.MappingNode {
				return nil, errors.New("compose: merge key needs a mapping")
			}
			for i := 0; i+1 < len(sm.Content); i += 2 {
				if has[sm.Content[i].Value] {
					continue
				}
				has[sm.Content[i].Value] = true
				c.Content = append(c.Content, sm.Content[i], sm.Content[i+1])
			}
		}
	}
	return &c, nil
}

// redactArgvSeq redacts an argv list with displayArgv's rules (RedactArgv).
func redactArgvSeq(n *yaml.Node) {
	redactComments(n)
	vals := make([]string, len(n.Content))
	for i, c := range n.Content {
		if c.Kind == yaml.ScalarNode && c.Tag == "!!str" {
			vals[i] = c.Value
		}
	}
	next := maskNone
	var tools argvTools
	for i := 0; i < len(n.Content); i++ {
		c := n.Content[i]
		if c.Kind != yaml.ScalarNode || c.Tag != "!!str" {
			redactNode(c)
			next = maskNone
			continue
		}
		redactComments(c)
		if next == maskIfColon {
			if end, colon := quotedSpan(vals, i); colon {
				for ; i <= end; i++ {
					tools = toolsIn(vals[i], tools)
					redactComments(n.Content[i])
					n.Content[i].Value, n.Content[i].Tag, n.Content[i].Style = maskedValue, "!!str", 0
				}
				i = end
				next = maskNone
				continue
			}
		}
		if next == maskAll || next == maskScheme {
			tools = toolsIn(c.Value, tools)
			next = afterMasked(c.Value, next)
			c.Value = maskedValue
			continue
		}
		c.Value, next, tools = redactArgvTokenIn(c.Value, tools)
	}
}

func redactComments(n *yaml.Node) {
	for _, c := range []*string{&n.HeadComment, &n.LineComment, &n.FootComment} {
		if *c != "" {
			*c, _ = redactArgvToken(*c)
		}
	}
}

// composeFieldKeys maps a FieldChange.Field to its compose key.
var composeFieldKeys = map[string]string{
	"image":          "image",
	"command":        "command",
	"entrypoint":     "entrypoint",
	"env":            "environment",
	"labels":         "labels",
	"ports":          "ports",
	"container name": "container_name",
	"restart policy": "restart",
	"volumes":        "volumes",
	"networks":       "networks",
}

// composeMarks finds, in a parsed rendered document, the key line of each
// changed service and of each changed field; a field the file does not hold
// marks the service line. A service to be created has its key line alone.
// Services absent from the file get no mark.
func composeMarks(root *yaml.Node, items []model.DiffItem) []model.ComposeMark {
	services := mappingValue(root, "services")
	if services == nil {
		return nil
	}
	var marks []model.ComposeMark
	seen := map[model.ComposeMark]bool{}
	add := func(m model.ComposeMark) {
		if !seen[m] {
			seen[m] = true
			marks = append(marks, m)
		}
	}
	for _, it := range items {
		if len(it.Changes) == 0 && it.Type != model.DiffCreate {
			continue
		}
		key, svc := mappingEntry(services, it.Service)
		if key == nil {
			continue
		}
		add(model.ComposeMark{Line: key.Line, Service: it.Service})
		for _, ch := range it.Changes {
			fk, _ := mappingEntry(svc, composeFieldKeys[ch.Field])
			if fk == nil {
				continue // absent field: the service line is marked
			}
			add(model.ComposeMark{Line: fk.Line, Service: it.Service, Field: ch.Field})
		}
	}
	return marks
}

// mappingValue returns the value of key in the document's top mapping.
func mappingValue(root *yaml.Node, key string) *yaml.Node {
	n := root
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	_, v := mappingEntry(n, key)
	return v
}

// mappingEntry returns the key and value nodes of key in mapping m.
func mappingEntry(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode || key == "" {
		return nil, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}
