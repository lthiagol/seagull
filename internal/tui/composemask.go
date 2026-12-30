package tui

import (
	"path"
	"regexp"
	"strings"
)

// composeMask hides the values in the diff of a compose file, but for those known to be
// harmless: a list of what looks like a secret always misses a form. The names of the
// keys show. A value shows when the key that governs it is on the lists below, and when
// it is plain text on one line. The key is found by indent in the lines above, in the
// same hunk. What the code does not follow (an anchor, a tag, a flow map or list, a
// quoted text over lines, a tab, a CR) is hidden, with all that may belong to it.
//
// Each side of the diff is a text of its own; a line of both shows as both allow.
type composeMask struct{ old, new composeSide }

// composeFile reports whether p is a compose file: the draft's own, or one by its name
// (docker-compose.override.yml), or a copy of one (compose.yaml.old).
func composeFile(p, own string) bool {
	base := strings.ToLower(path.Base(p))
	return p == own || own != "" && strings.HasPrefix(p, own) ||
		strings.Contains(base, "compose") && (strings.Contains(base, ".yaml") || strings.Contains(base, ".yml"))
}

func (d *composeMask) line(ln string) string {
	if ln == "" {
		return ln
	}
	text := ln[1:]
	switch ln[0] {
	case '-':
		return "-" + d.old.line(text)
	case '+':
		return "+" + d.new.line(text)
	case ' ':
		was, is := d.old.line(text), d.new.line(text)
		if was != is {
			is = hiddenLine(text)
		}
		return " " + is
	}
	*d = composeMask{} // a hunk's header, or the note that there is more
	return ln
}

// composeCtx is what a key holds: how its own value, its items and the keys below it show.
type composeCtx int

const (
	ctxNames     composeCtx = iota // names only, at any depth
	ctxUnknown                     // a key whose own place is not in the hunk
	ctxPlain                       // a harmless value, or a list of them
	ctxItems                       // ports: and volumes: of a service: such a list, or one of maps
	ctxItem                        // a map in it
	ctxNumber                      // a number, with a unit
	ctxCommand                     // a command line: its first word
	ctxEnv                         // names, also of NAME=value items
	ctxRoot                        // the file
	ctxServices                    // services: names of services
	ctxService                     // a service
	ctxResources                   // networks: and volumes: of the file
	ctxResource                    // one of those, and logging
	ctxHealth                      // healthcheck
	ctxDepends                     // depends_on: a list, or a map of services
	ctxDepend                      // a service in it
	ctxDeploy                      // deploy, and the blocks in it that hold numbers
	ctxLimits                      // ulimits: numbers under any name
	ctxBuild                       // build
)

// composeKeys are the keys with a known place. A key that is not here shows its name only.
var composeKeys = map[composeCtx]map[string]composeCtx{
	ctxRoot: {"name": ctxPlain, "services": ctxServices, "networks": ctxResources, "volumes": ctxResources},
	ctxService: {
		"image": ctxPlain, "container_name": ctxPlain, "hostname": ctxPlain, "restart": ctxPlain, "ports": ctxItems,
		"expose": ctxPlain, "volumes": ctxItems, "networks": ctxPlain, "network_mode": ctxPlain, "profiles": ctxPlain,
		"platform": ctxPlain, "user": ctxPlain, "working_dir": ctxPlain, "init": ctxPlain, "read_only": ctxPlain,
		"tty": ctxPlain, "stdin_open": ctxPlain, "privileged": ctxPlain, "cap_add": ctxPlain, "cap_drop": ctxPlain,
		"devices": ctxPlain, "extra_hosts": ctxPlain, "dns": ctxPlain, "tmpfs": ctxPlain, "shm_size": ctxPlain,
		"pull_policy": ctxPlain, "stop_grace_period": ctxPlain, "mem_limit": ctxNumber, "cpus": ctxNumber,
		"command": ctxCommand, "entrypoint": ctxCommand, "environment": ctxEnv, "labels": ctxEnv, "build": ctxBuild,
		"healthcheck": ctxHealth, "depends_on": ctxDepends, "deploy": ctxDeploy, "ulimits": ctxLimits, "logging": ctxResource,
	},
	ctxResource: {"name": ctxPlain, "external": ctxPlain, "driver": ctxPlain, "labels": ctxEnv},
	ctxItem: {"type": ctxPlain, "source": ctxPlain, "target": ctxPlain, "read_only": ctxPlain, "published": ctxPlain,
		"protocol": ctxPlain},
	ctxHealth: {"test": ctxCommand, "interval": ctxPlain, "timeout": ctxPlain, "retries": ctxPlain,
		"start_period": ctxPlain},
	ctxDepend: {"condition": ctxPlain, "restart": ctxPlain},
	ctxDeploy: {"replicas": ctxNumber, "cpus": ctxNumber, "memory": ctxNumber, "pids": ctxNumber,
		"parallelism": ctxNumber, "max_attempts": ctxNumber, "delay": ctxNumber, "window": ctxNumber, "monitor": ctxNumber,
		"resources": ctxDeploy, "limits": ctxDeploy, "reservations": ctxDeploy, "update_config": ctxDeploy,
		"rollback_config": ctxDeploy, "restart_policy": ctxDeploy, "labels": ctxEnv},
	ctxBuild: {"args": ctxEnv, "labels": ctxEnv},
}

// composeHidden are keys that hold names of the user's, so a harmless key under one of
// them is none. They are named for a hunk that does not show where they stand.
var composeHidden = []string{"env_file", "secrets", "configs", "driver_opts", "options", "sysctls", "annotations",
	"storage_opt", "ipam", "extends", "develop", "models", "provider", "credential_spec", "additional_contexts", "placement"}

func init() {
	unknown := map[string]composeCtx{}
	for _, ctx := range []composeCtx{ctxDeploy, ctxDepend, ctxHealth, ctxResource, ctxBuild, ctxService} {
		for name, child := range composeKeys[ctx] {
			unknown[name] = child
		}
	}
	for _, name := range composeHidden {
		unknown[name] = ctxNames
	}
	composeKeys[ctxUnknown] = unknown
}

// below is what key name holds under ctx.
func (ctx composeCtx) below(name string) composeCtx {
	if child, ok := composeKeys[ctx][name]; ok {
		return child
	}
	switch ctx {
	case ctxUnknown:
		if !strings.HasPrefix(name, "x-") {
			return ctxUnknown
		}
	case ctxServices:
		return ctxService
	case ctxResources:
		return ctxResource
	case ctxDepends:
		return ctxDepend
	case ctxLimits:
		return ctxLimits
	}
	return ctxNames
}

// composeSide follows the lines of one side of a hunk.
type composeSide struct {
	open []composeOpen // the keys and items that the next line may belong to, outermost first
	lost bool          // a quote or a bracket is open: the rest of the hunk is hidden
	// envCol is 1 + the column of a block of keys that are none of compose's (DB_HOST, or a
	// label's name) and whose own key is not in the hunk, 0 without one.
	envCol int
}

// composeOpen is a key, or an item of a list (dash), at column col.
type composeOpen struct {
	col   int
	ctx   composeCtx
	dash  bool
	items int  // of the list under a key, so far
	shut  bool // it has its value: every deeper line is part of that
	murky bool // and that may have a structure of its own, with quotes and brackets
}

func (s *composeSide) line(text string) string {
	if strings.Trim(text, " ") == "" {
		return text
	}
	if s.lost || strings.ContainsFunc(text, breaksLine) {
		s.lost = true
		return hiddenLine(text)
	}
	bare := strings.TrimLeft(text, " ")
	indent := len(text) - len(bare)
	pad := text[:indent]
	if bare[0] == '#' {
		return pad + "# " + maskedValue
	}
	if text == "---" {
		*s = composeSide{}
		return text
	}
	dash := bare == "-" || strings.HasPrefix(bare, "- ")
	for len(s.open) > 0 {
		// A list may stand at the column of its key.
		if top := s.open[len(s.open)-1]; top.col < indent || top.col == indent && dash && !top.dash {
			break
		}
		s.open = s.open[:len(s.open)-1]
	}
	if len(s.open) == 0 && indent+1 < s.envCol {
		s.envCol = 0
	}
	top := s.top()
	if top != nil && top.shut {
		s.lost = top.murky && !flowCloses(bare)
		return hiddenLine(text)
	}
	if dash {
		return pad + s.item(indent, bare)
	}
	if name, head, value, ok := cutKey(bare); ok {
		ctx := ctxUnknown
		switch {
		case top != nil:
			ctx = top.ctx
		case indent == 0:
			ctx = ctxRoot
		default:
			if value != "" && strings.ContainsFunc(name, func(r rune) bool { return r == '.' || r >= 'A' && r <= 'Z' }) {
				s.envCol = indent + 1
			}
			if s.envCol == indent+1 {
				ctx = ctxNames
			}
		}
		return pad + head + s.value(indent, ctx.below(name), value)
	}
	// The value of the key above, or the middle of one that starts before the hunk.
	if top == nil {
		s.open = append(s.open, composeOpen{col: indent - 1})
		top = s.top()
	}
	s.shut(top, bare)
	return hiddenLine(text)
}

func (s *composeSide) top() *composeOpen {
	if len(s.open) == 0 {
		return nil
	}
	return &s.open[len(s.open)-1]
}

// shut notes that o has the value v: the deeper lines go on with it.
func (s *composeSide) shut(o *composeOpen, v string) {
	o.shut = true
	switch {
	case strings.IndexByte("&!*?@%`-#", v[0]) >= 0, strings.Contains(v, ": "), strings.HasSuffix(v, ":"):
		o.murky = true
		s.lost = !flowCloses(v)
	case strings.IndexByte("\"'[{", v[0]) >= 0:
		s.lost = !flowCloses(v)
	}
}

// value is the value of a key at column col, as it may show, and the key is open from here on.
func (s *composeSide) value(col int, ctx composeCtx, value string) string {
	s.open = append(s.open, composeOpen{col: col, ctx: ctx})
	v := strings.TrimLeft(value, " ")
	gap := value[:len(value)-len(v)]
	switch {
	case v == "":
		return value
	case v[0] == '#':
		return gap + "# " + maskedValue
	}
	s.shut(s.top(), v)
	switch ctx {
	case ctxPlain, ctxItems, ctxDepends:
		if v[0] == '[' {
			return gap + flowList(v)
		}
		if ctx != ctxDepends {
			return gap + showText(v, plainText)
		}
	case ctxNumber, ctxLimits:
		return gap + showText(v, func(t string) string { return showIf(numberRE, t) })
	case ctxCommand:
		return gap + showText(v, firstWord)
	}
	return gap + maskedValue
}

// item is an item of a list, with its dash at column indent.
func (s *composeSide) item(indent int, bare string) string {
	v := strings.TrimLeft(bare[1:], " ")
	head := bare[:len(bare)-len(v)]
	of := s.top()
	list := composeOpen{}
	if of != nil {
		of.items++
		list = *of
	}
	in := ctxNames
	if list.ctx == ctxItems {
		in = ctxItem
	}
	s.open = append(s.open, composeOpen{col: indent, ctx: in, dash: true})
	if of == nil {
		// Whose item it is stands before the hunk.
		s.top().shut, s.top().murky = true, true
		s.lost = !flowCloses(v)
		return head + maskedValue
	}
	if v == "" {
		return bare
	}
	if name, key, value, ok := cutKey(v); ok {
		return head + key + s.value(indent+len(head), in.below(name), value)
	}
	s.shut(s.top(), v)
	switch {
	case list.ctx == ctxPlain || list.ctx == ctxItems || list.ctx == ctxDepends:
		return head + showText(v, plainText)
	case list.ctx == ctxEnv:
		return head + showText(v, envName)
	case list.ctx == ctxCommand && list.items == 1:
		return head + showText(v, func(t string) string { return showIf(wordRE, t) })
	}
	return head + maskedValue
}

// hiddenLine is a line of which only the indent shows.
func hiddenLine(text string) string {
	return text[:len(text)-len(strings.TrimLeft(text, " "))] + maskedValue
}

// breaksLine reports the characters that end a line for YAML, or that the indent cannot be
// counted with: a tab, a CR and the other control characters, and the Unicode line ends.
func breaksLine(r rune) bool {
	return r < 0x20 || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 || r == 0xfeff
}

// cutKey splits "name: value". head is the name with its quotes and the colon. A name of
// other characters than these is not one it knows.
func cutKey(s string) (name, head, value string, ok bool) {
	m := keyRE.FindStringSubmatch(s)
	if m == nil {
		return "", "", "", false
	}
	return strings.Trim(m[1], `"'`), m[0][:len(m[1])+1], s[len(m[1])+1:], true
}

// flowItem is an item of a list on one line: no brackets, no space and no comma in it.
const flowItem = `(?:[A-Za-z0-9_./~$:+*-]+|"[A-Za-z0-9_./~$:+=@*-]+"|'[A-Za-z0-9_./~$:+=@*-]+')`

const keyName = `[A-Za-z0-9_./][A-Za-z0-9_./-]*`

var (
	keyRE    = regexp.MustCompile(`^(` + keyName + `|"` + keyName + `"|'` + keyName + `'|<<):(?: |$)`)
	numberRE = regexp.MustCompile(`^(?:[0-9.]+[A-Za-z]{0,2}){1,3}$`)
	wordRE   = regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9_./-]*$`)
	bareRE   = regexp.MustCompile(`^[A-Za-z0-9_./]+$`)
	plainRE  = regexp.MustCompile(`^[A-Za-z0-9_./~$:+-][A-Za-z0-9_./~$:+=,@{}*-]*$`)
	envRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	flowRE   = regexp.MustCompile(`^\[ *` + flowItem + `(?: *, *` + flowItem + `)* *\]$`)
	digestRE = regexp.MustCompile(`^[^@]*@sha(?:256|512):[0-9a-f]+$`)
)

// showText shows the scalar v with its quotes as show allows, and hides a comment after it.
func showText(v string, show func(string) string) string {
	quote, text, rest := "", v, ""
	if v[0] == '"' || v[0] == '\'' {
		quote = v[:1]
		end := strings.Index(v[1:], quote)
		if end < 0 {
			return maskedValue
		}
		text, rest = v[1:1+end], v[2+end:]
	} else if i := strings.Index(v, " #"); i >= 0 {
		text, rest = strings.TrimRight(v[:i], " "), v[i:]
	}
	note := ""
	if t := strings.TrimLeft(rest, " "); t != "" {
		if t[0] != '#' || len(t) == len(rest) {
			return maskedValue
		}
		note = " # " + maskedValue
	}
	if strings.Contains(text, `\`) {
		return maskedValue + note
	}
	return quote + show(strings.TrimRight(text, " ")) + quote + note
}

// flowList is a list on one line under a harmless key (["80:80", "81:81"]), when it closes
// there and each item is what a list of lines would show.
func flowList(v string) string {
	if !flowRE.MatchString(v) {
		return maskedValue
	}
	for _, item := range strings.Split(strings.Trim(v, "[] "), ",") {
		if item = strings.Trim(item, " "); showText(item, plainText) != item {
			return maskedValue
		}
	}
	return v
}

func showIf(re *regexp.Regexp, text string) string {
	if re.MatchString(text) {
		return text
	}
	return maskedValue
}

// plainText is the value of a harmless key. A secret can still be in it: as the user info
// of a URL, as an option (password=x), or as what a variable falls back to (${TOKEN:-x}).
func plainText(text string) string {
	text = maskUserInfo(text)
	switch {
	case text == "":
		return ""
	case strings.Contains(text, "@") && !strings.Contains(text, "://"+maskedValue+"@") && !digestRE.MatchString(text),
		hasSecretWord(text) && strings.ContainsAny(text, "=$"):
		return maskedValue
	}
	return showIf(plainRE, text)
}

// firstWord is a command line with its first word, and one more when that is all and it is
// a plain word ("serve").
func firstWord(text string) string {
	words := strings.Fields(text)
	switch {
	case len(words) == 0:
		return ""
	case !wordRE.MatchString(words[0]):
		return maskedValue
	case len(words) == 1, len(words) == 2 && bareRE.MatchString(words[1]):
		return strings.Join(words, " ")
	}
	return words[0] + " " + maskedValue
}

// envName is NAME of NAME=value.
func envName(text string) string {
	if name, _, ok := strings.Cut(text, "="); ok && envRE.MatchString(name) {
		return name + "=" + maskedValue
	}
	return maskedValue
}

// flowCloses reports whether every quote and bracket of s closes in it. A quote in the
// middle of a word is none for YAML, so what comes after it is not known: false.
func flowCloses(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		start := i == 0 || strings.IndexByte(" [{,:", s[i-1]) >= 0
		switch s[i] {
		case '"', '\'':
			if !start {
				return false
			}
			q := s[i]
			for i++; i < len(s); i++ {
				if q == '"' && s[i] == '\\' {
					i++
				} else if q == '\'' && s[i] == q && i+1 < len(s) && s[i+1] == q {
					i++
				} else if s[i] == q {
					break
				}
			}
			if i >= len(s) {
				return false
			}
		case '[', '{':
			depth++
		case ']', '}':
			if depth--; depth < 0 {
				return false
			}
		case '#':
			if start {
				return depth == 0
			}
		}
	}
	return depth == 0
}
