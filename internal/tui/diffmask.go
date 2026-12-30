package tui

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/lthiagol/seagull/internal/model"
)

// A draft's page stands open, so the diffs on it hide what may be a secret. Of a compose
// file only the values known to be harmless show (composeMask), and a file with a secret
// word in its path shows nothing (secretFile). In the others diffMask goes by names, line
// by line: a secret under a name that says nothing still shows.

// maskedValue replaces a secret, as in the rendered compose file.
const maskedValue = "***"

// secretWords are the parts of a name that usually carries a credential, the
// backend's own list.
var secretWords = []string{"pass", "secret", "token", "key", "pwd", "credential", "auth"}

func hasSecretWord(name string) bool {
	name = strings.ToLower(name)
	for _, w := range secretWords {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}

// keyFiles are the names and the extensions of files that are keys.
var (
	keyFiles = []string{"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"}
	keyExts  = []string{".env", ".key", ".pem", ".p12", ".pfx", ".ppk", ".jks", ".kdbx"}
)

// secretFile reports whether the file at p is likely to hold little but secrets: its path
// has a secret word, or it is an env file (.env, .env.prod, app.env, anything in a folder
// of that name) or a key.
func secretFile(p string) bool {
	p = strings.ToLower(p)
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".env") {
			return true
		}
	}
	for _, name := range keyFiles {
		if strings.HasPrefix(path.Base(p), name) {
			return true
		}
	}
	return hasSecretWord(p) || slices.Contains(keyExts, path.Ext(p))
}

// quotedValue is what an error about a file quotes of it: a variable with its default
// (${NAME:-x), or the value that YAML could not read, in backquotes.
var quotedValue = regexp.MustCompile("(\\$\\{(?:[A-Za-z0-9_]+[:?+-])?).*|`[^`]*`?")

// maskError is an error about a draft's files without the values that it quotes. The
// errors of a daemon of this version quote none; those of an older one may.
func maskError(text string) string {
	return quotedValue.ReplaceAllStringFunc(text, func(s string) string {
		if m := quotedValue.FindStringSubmatch(s); m[1] != "" {
			return m[1] + maskedValue
		}
		return "`" + maskedValue + "`"
	})
}

// maskEvents masks the failed events of drafts and previews, which may quote their files,
// and those of an app the snapshot no longer has, which may have been one. It changes evs.
func (m Model) maskEvents(evs []model.Event) []model.Event {
	for i := range evs {
		ev := &evs[i]
		if ev.App == "" || eventSync(ev.Result) != model.SyncError {
			continue
		}
		if _, known := m.statusOf(ev.App); !known || m.isDraft(ev.App) || m.isPreview(ev.App) {
			ev.Summary = maskError(ev.Summary)
		}
	}
	return evs
}

// diffMask hides the secret values of a diff's lines, given in order. Each side of
// the diff remembers whether the lines before are a secret's value that goes on.
type diffMask struct{ old, new maskSide }

// maskSide is what a secret name above leaves for the lines below it.
type maskSide struct {
	next  bool   // nothing stood beside the name or the flag: the next line is its value
	on    bool   // the name was a key: the deeper lines belong to it
	all   bool   // it has a value: they are part of that, and have no names of their own
	col   int    // the column of the key
	quote string // the value's quote, which is still open
}

// line is a line of the diff, with its marker, as the page may show it.
func (d *diffMask) line(ln string) string {
	if ln == "" {
		return ln
	}
	mark, text := ln[:1], ln[1:]
	var sides []*maskSide
	switch mark {
	case "-":
		sides = []*maskSide{&d.old}
	case "+":
		sides = []*maskSide{&d.new}
	case " ":
		sides = []*maskSide{&d.old, &d.new}
	default: // a hunk's header, or the note that there is more
		*d = diffMask{}
		return ln
	}
	text, cr := strings.CutSuffix(text, "\r")
	end := ""
	if cr {
		end = "\r"
	}
	bare := strings.TrimLeft(text, " \t")
	if strings.TrimSpace(bare) == "" {
		return ln
	}
	indent, hide, names := len(text)-len(bare), false, false
	for _, s := range sides {
		h, n := s.goesOn(indent, bare)
		hide, names = hide || h, names || n
	}
	if hide {
		return mark + text[:indent] + maskedValue + end
	}
	if names {
		if head := keyHead(bare); head != bare {
			return mark + text[:indent] + head + maskedValue + end
		}
		return mark + text + end
	}
	masked, after := maskText(text)
	if after != (maskSide{}) {
		after.col = indent
		if strings.HasPrefix(bare, "- ") {
			after.col += 2
		}
		for _, s := range sides {
			*s = after
		}
	}
	return mark + masked + end
}

// goesOn reports whether a line belongs to the secret above it: hide when all of it is
// the value, names when it is a key of its own under a secret's name.
func (s *maskSide) goesOn(indent int, bare string) (hide, names bool) {
	if s.quote != "" {
		if strings.Contains(bare, s.quote) {
			s.quote = ""
		}
		return true, false
	}
	deeper := s.on && indent > s.col
	if bare[0] == '#' {
		return s.next || deeper, false // a comment does not end the wait for the value
	}
	key := keyHead(bare) != ""
	if s.next {
		s.next = false
		if !key {
			return true, false
		}
	}
	if deeper || s.on && indent == s.col && strings.HasPrefix(bare, "- ") {
		return s.all || !key, key && !s.all
	}
	s.on = false
	return false, false
}

var (
	keyHeadRE = regexp.MustCompile(`^(?:- +)?(?:"[^"]*"|'[^']*'|[A-Za-z0-9_./-]+):(?:[ \t]+|$)`)
	// Short flags that take a password: -pX, -u user:X, and redis-cli's -a X.
	packedFlagRE = regexp.MustCompile(`((?:^|[\s"'\[,])-p)[^\s"',\]]+`)
	userFlagRE   = regexp.MustCompile(`((?:^|[\s"'\[,])(?:-u|--user)["']?[\s=,]*["']?[^\s"':,]+:).+`)
	redisFlagRE  = regexp.MustCompile(`((?:redis|valkey)-cli\b.*[\s"'\[,]-a["']?[\s,]+["']?).+`)
	// One of them as a line of its own, an item of a list.
	loneFlagRE = regexp.MustCompile(`^\s*(?:- +)?["']?(?:-a|-p|-u|--user)["']?,?\s*$`)
)

// keyHead is the "name: " that bare starts with, "" when it is no key.
func keyHead(bare string) string { return keyHeadRE.FindString(bare) }

// maskText is text with "***" for what follows the first secret name in it (KEY=x,
// key: x, "key": "x", --flag x, Bearer x), for the passwords of short flags and for the
// user info of a URL. after is what the name leaves for the next lines, without its column.
func maskText(text string) (masked string, after maskSide) {
	text = maskUserInfo(text)
	text = packedFlagRE.ReplaceAllString(text, "${1}"+maskedValue)
	text = userFlagRE.ReplaceAllString(text, "${1}"+maskedValue)
	text = redisFlagRE.ReplaceAllString(text, "${1}"+maskedValue)
	if loneFlagRE.MatchString(text) {
		return text, maskSide{next: true}
	}
	for i := 0; i < len(text); {
		if !nameByte(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && nameByte(text[i]) {
			i++
		}
		name := text[start:i]
		if strings.EqualFold(name, "bearer") {
			if cut := skipBytes(text, i, " \t"); cut > i && cut < len(text) {
				return text[:cut] + maskedValue, maskSide{}
			}
		}
		if !hasSecretWord(name) {
			continue
		}
		end := skipBytes(text, i, `"'`)
		at := skipBytes(text, end, " \t")
		switch {
		case at < len(text) && (text[at] == '=' ||
			text[at] == ':' && (at+1 == len(text) || strings.IndexByte(" \t\"'[{", text[at+1]) >= 0)):
			cut := skipBytes(text, at+1, " \t")
			switch value := text[cut:]; value {
			case "":
				return text, maskSide{next: true, on: true}
			case "{", "[":
				return text, maskSide{on: true} // what is in it has names of its own, or is hidden
			default:
				return text[:cut] + maskedValue, maskSide{on: true, all: true, quote: openQuote(value)}
			}
		case strings.HasPrefix(name, "-"):
			// The flag's value is the next word, or the next item of a list.
			cut := skipBytes(text, i, " \t\"',")
			if cut == len(text) {
				return text, maskSide{next: true}
			}
			if cut > i {
				return text[:cut] + maskedValue, maskSide{}
			}
		}
	}
	return text, maskSide{}
}

// openQuote is the quote that value starts with, if it does not close in it.
func openQuote(value string) string {
	for _, q := range []string{`"""`, `'''`, `"`, `'`} {
		if rest, ok := strings.CutPrefix(value, q); ok {
			if strings.Contains(rest, q) {
				return ""
			}
			return q
		}
	}
	return ""
}

// maskUserInfo hides user:password in the URLs of s. A password may hold a "/", so all up
// to the last "@" of the word goes.
func maskUserInfo(s string) string {
	const sep = "://"
	var b strings.Builder
	for {
		i := strings.Index(s, sep)
		if i < 0 {
			return b.String() + s
		}
		i += len(sep)
		b.WriteString(s[:i])
		s = s[i:]
		end := strings.IndexAny(s, " \t\"'")
		if end < 0 {
			end = len(s)
		}
		if at := strings.LastIndexByte(s[:end], '@'); at >= 0 {
			b.WriteString(maskedValue)
			s = s[at:]
		}
	}
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-'
}

// skipBytes is the first index of s from i on whose byte is not one of set.
func skipBytes(s string, i int, set string) int {
	for i < len(s) && strings.IndexByte(set, s[i]) >= 0 {
		i++
	}
	return i
}
