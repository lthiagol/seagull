package sync

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
)

// ParseProject parses a draft's compose file the way reconcile will, with the
// interpolation env from envData (the secretEnv file's bytes, nil for none),
// and returns the desired project, named by the file's name:, else project. An
// error may quote a value of envData: the caller masks it before anyone sees it.
func ParseProject(raw, envData []byte, project string) (*model.ComposeProject, error) {
	env, err := manifest.ReadDotEnv(envData)
	if err != nil {
		return nil, fmt.Errorf("read the env file: %w", err)
	}
	return manifest.ParseComposeWithEnv(raw, env, project)
}

// nameKey matches the top-level name: key (column 0) and the rest of its line.
var nameKey = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^name:[^\r\n]*`) })

// nameValue matches what follows a name: key on a line: the anchors and tags
// before the value (kept, group 1), the value (plain, single- or double-quoted,
// group 2) and an optional comment (kept, group 3).
var nameValue = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^([ \t]*(?:(?:&\S+|!\S+)[ \t]+)*)('(?:[^']|'')*'|"(?:[^"\\]|\\.)*"|[^ \t#&!\r\n][^#\r\n]*?)([ \t]*(?:#.*)?)$`)
})

// nameProps matches the rest of a name: line when only anchors, tags and a
// comment follow the key: the value is then on the next line.
var nameProps = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[ \t]*(?:(?:&\S+|!\S+)[ \t]*)*(?:#.*)?$`) })

// SetProjectName sets the top-level name: key of a compose file to name. Only
// the value's bytes change: an anchor, a tag or a comment on the line stays,
// and so does a value on the next line. Anything else is refused (an error),
// as is a rewrite whose result does not parse to the same document with the
// new name. A file without the key is returned as it is: the project then
// takes the draft's name.
func SetProjectName(raw []byte, name string) ([]byte, error) {
	if err := manifest.CheckLimits(raw); err != nil {
		return nil, err
	}
	locs := nameKey().FindAllIndex(raw, -1)
	if len(locs) == 0 {
		// No column-0 name: line. A document that still has a top-level name
		// (a quoted key, name :, a byte order mark) cannot be rewritten here.
		var doc map[string]any
		if yaml.Unmarshal(raw, &doc) == nil {
			if _, has := doc["name"]; has {
				return nil, errNameRewrite(name)
			}
		}
		return raw, nil
	}
	if len(locs) > 1 {
		return nil, errNameRewrite(name)
	}
	start, end := locs[0][0], locs[0][1]
	line := string(raw[start:end])
	rest := line[len("name:"):]
	var out []byte
	if m := nameValue().FindStringSubmatch(rest); m != nil {
		out = append(out, raw[:start]...)
		out = append(out, line[:len("name:")]+m[1]+name+m[3]...)
		out = append(out, raw[end:]...)
	} else if nameProps().MatchString(rest) {
		eol := 0
		if end < len(raw) && raw[end] == '\r' {
			eol++
		}
		if end+eol < len(raw) && raw[end+eol] == '\n' {
			eol++
		} else {
			return nil, errNameRewrite(name)
		}
		nextStart := end + eol
		nextEnd := bytes.IndexByte(raw[nextStart:], '\n')
		if nextEnd < 0 {
			nextEnd = len(raw)
		} else {
			nextEnd += nextStart
		}
		next := string(raw[nextStart:nextEnd])
		cr := ""
		if strings.HasSuffix(next, "\r") {
			next, cr = strings.TrimSuffix(next, "\r"), "\r"
		}
		m := nameValue().FindStringSubmatch(next)
		if m == nil {
			return nil, errNameRewrite(name)
		}
		out = append(out, raw[:start]...)
		out = append(out, line...)
		out = append(out, raw[end:nextStart]...)
		out = append(out, m[1]+name+m[3]+cr...)
		out = append(out, raw[nextEnd:]...)
	} else {
		return nil, errNameRewrite(name)
	}
	if err := sameDocument(raw, out, name); err != nil {
		return nil, errNameRewrite(name)
	}
	return out, nil
}

// errNameRewrite is the refusal of a compose name: key this rewrite cannot make safely.
func errNameRewrite(name string) error {
	return fmt.Errorf("compose name: cannot set it to %s in this form; set name: %s by hand", name, name)
}

// sameDocument checks the rewritten file parses, its name is name, and the
// rest of the document is unchanged. A top-level key whose value was the old
// name (an alias of it) follows the name.
func sameDocument(before, after []byte, name string) error {
	var a, b map[string]any
	if err := yaml.Unmarshal(before, &a); err != nil {
		return err
	}
	if err := yaml.Unmarshal(after, &b); err != nil {
		return err
	}
	if b["name"] != name || len(a) != len(b) {
		return errors.New("name rewrite changed the document")
	}
	old := a["name"]
	for k, v := range a {
		if k == "name" || reflect.DeepEqual(v, old) {
			continue
		}
		if !reflect.DeepEqual(v, b[k]) {
			return errors.New("name rewrite changed the document")
		}
	}
	return nil
}
