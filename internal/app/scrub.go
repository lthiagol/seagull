package app

import (
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	stdsync "sync"

	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// minSecretLen is the shortest secretEnv value masked. A shorter value (a
// flag such as ON=yes, a port) occurs in ordinary text, and masking it would
// wreck the text the operator reads.
const minSecretLen = 4

// secretValues are the values of the app's secretEnv file, read on each call:
// the file can change between passes and is small. A missing or unparsable
// file gives none, so it never fails a pass.
func secretValues(app model.App) []string {
	if app.SecretEnv == "" {
		return nil
	}
	data, err := os.ReadFile(source.ExpandPath(app.SecretEnv))
	if err != nil {
		return nil
	}
	env := manifest.ParseDotEnv(data)
	out := make([]string, 0, len(env))
	for _, v := range env {
		out = append(out, v)
	}
	return out
}

// scrubSecrets replaces every occurrence of each secret in text with redacted.
// Longest first, so a value that contains another is masked whole rather than
// leaving the tail of the longer one in view. Blank and short values are
// skipped (see minSecretLen). A value that spans lines is also masked line by
// line: an error may show one line of it, or print its line breaks as \n. The
// form %q prints is masked too, as errors quote the values they refuse.
func scrubSecrets(text string, secrets []string) string {
	sorted := make([]string, 0, len(secrets))
	add := func(s string) {
		if len(s) >= minSecretLen {
			sorted = append(sorted, s)
			if q := quotedForm(s); q != s {
				sorted = append(sorted, q)
			}
		}
	}
	for _, s := range secrets {
		add(s)
		if strings.Contains(s, "\n") {
			for _, line := range strings.Split(s, "\n") {
				add(strings.TrimSpace(line))
			}
		}
	}
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, s := range sorted {
		text = strings.ReplaceAll(text, s, redacted)
	}
	return text
}

// quotedForm is s as %q prints it, without the quotes around it. Most values
// have nothing to escape and are returned as they are, at no cost.
func quotedForm(s string) string {
	for i := range len(s) {
		if c := s[i]; c < ' ' || c > '~' || c == '"' || c == '\\' {
			q := strconv.Quote(s)
			return q[1 : len(q)-1]
		}
	}
	return s
}

// secretMemory is every value that secretEnv files were seen with, by file and by app. A
// container still runs with the value from before a change of its file, or of the app's
// secretEnv, until it is made again, and that value may be in no file any more. It is kept
// in memory only; see maskUnknown for a value that changed while the daemon was down.
type secretMemory struct {
	mu   stdsync.Mutex
	seen map[string]map[string]bool // "file:"path or "app:"name -> values
}

// of returns the app's secretEnv values, the ones of now and the earlier ones.
func (s *secretMemory) of(app model.App) []string {
	return s.keep(app, "app:"+app.Name)
}

// ofSpec is of for an app that a client describes: it learns nothing for that name.
func (s *secretMemory) ofSpec(app model.App) []string {
	return s.keep(app)
}

func (s *secretMemory) keep(app model.App, keys ...string) []string {
	if app.SecretEnv != "" {
		keys = append(keys, "file:"+source.ExpandPath(app.SecretEnv))
	}
	now := secretValues(app)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]map[string]bool{}
	}
	all := map[string]bool{}
	for _, key := range keys {
		for _, v := range now {
			if len(v) < minSecretLen {
				continue
			}
			if s.seen[key] == nil {
				s.seen[key] = map[string]bool{}
			}
			s.seen[key][v] = true
		}
		maps.Copy(all, s.seen[key])
	}
	// A value with a marker inside (Host=db;Password=x) shows cut in an argv.
	for _, v := range slices.Collect(maps.Keys(all)) {
		if cut := orc.RedactArgv([]string{v})[0]; len(strings.TrimSuffix(cut, redacted)) >= minSecretLen {
			all[cut] = true
		}
	}
	return slices.Collect(maps.Keys(all))
}

// scrubStatus masks secrets in the error and warnings of a pass, in the images it would
// create, and in the commands and entrypoints it would change or changed. Compose and
// docker echo the values they were given in their output, so this runs before anything
// reads the status: the store, the history, the notifications and the log all see the
// masked text. Other changes keep their text: secretEnv is the app's whole .env, and
// the version in an image tag is what the reader looks for.
func scrubStatus(stat *model.AppStatus, secrets []string) {
	if len(secrets) == 0 {
		return
	}
	stat.Error = scrubSecrets(stat.Error, secrets)
	for i, w := range stat.Warnings {
		stat.Warnings[i] = scrubSecrets(w, secrets)
	}
	if stat.Diff != nil {
		for i := range stat.Diff.Items {
			it := &stat.Diff.Items[i]
			it.Image = scrubSecrets(it.Image, secrets)
			for j := range it.Changes {
				scrubArgvChange(&it.Changes[j], secrets)
			}
		}
	}
	for i := range stat.Applied {
		scrubArgvChange(&stat.Applied[i].FieldChange, secrets)
	}
}

// scrubArgvChange masks secrets in a change of command or entrypoint. When only a secret
// differs both sides mask to the same text, so the new one says it, as the diff does for
// what it masks itself.
func scrubArgvChange(ch *model.FieldChange, secrets []string) {
	if ch.Field != "command" && ch.Field != "entrypoint" {
		return
	}
	differ := ch.Old != ch.New
	ch.New = scrubSecrets(ch.New, secrets)
	ch.Old = strings.Join(maskUnknown(strings.Split(scrubSecrets(ch.Old, secrets), " "), strings.Split(ch.New, " ")), " ")
	if differ && ch.Old == ch.New {
		ch.New += " (secret changed)"
	}
}

// maskUnknown masks, in the live words, a secret whose value is not known: one that changed
// while the daemon was down. Both lists are masked with the known values. A masked word of
// desired that live does not have means that live has such a value in its place, whole or
// in part; which word it is is not known, so each one that desired lacks is masked.
func maskUnknown(live, desired []string) []string {
	left := slices.Clone(live)
	known := true
	for _, w := range desired {
		if !strings.Contains(w, redacted) {
			continue
		}
		i := slices.Index(left, w)
		if i < 0 {
			known = false
			break
		}
		left = slices.Delete(left, i, i+1)
	}
	if known {
		return live
	}
	out := slices.Clone(live)
	for i, w := range out {
		if !slices.Contains(desired, w) {
			out[i] = redacted
		}
	}
	return out
}

// scrubArgv masks secrets in the argv a container runs; desired is what the compose file
// has in its place, nil when that comes from the image.
func scrubArgv(live, desired, secrets []string) []string {
	mask := func(argv []string) []string {
		out := make([]string, 0, len(argv))
		for _, arg := range argv {
			out = append(out, scrubSecrets(arg, secrets))
		}
		return out
	}
	return maskUnknown(mask(live), mask(desired))
}
