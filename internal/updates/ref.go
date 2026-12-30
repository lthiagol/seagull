// Package updates finds newer images for the services of the managed apps.
// It is report only: nothing is pulled, recreated or edited. The first
// version checks Docker Hub images; every other registry is skipped.
package updates

import (
	"errors"
	"regexp"
	"strings"
	"sync"
)

// ErrUnsupported is an image outside Docker Hub, which the checker skips.
var ErrUnsupported = errors.New("image is not on Docker Hub")

// ErrDigestPinned is an image pinned by digest, which the checker skips.
var ErrDigestPinned = errors.New("image is pinned by digest")

// Image is a Docker Hub image reference.
type Image struct {
	Repo string // "library/nginx", "stacks/gitea"
	Tag  string // "latest" when the reference names none
}

// ParseHub reads a compose image reference. Short names (nginx:1.27) and
// docker.io/ names are Docker Hub; a first path element with a dot, a colon
// or "localhost" names another registry.
func ParseHub(ref string) (Image, error) {
	name := strings.TrimPrefix(ref, "docker.io/")
	name = strings.TrimPrefix(name, "index.docker.io/")
	if strings.Contains(name, "@") {
		return Image{}, ErrDigestPinned
	}
	if first, _, ok := strings.Cut(name, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return Image{}, ErrUnsupported
	}
	tag := "latest"
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		tag = name[i+1:]
		name = name[:i]
	}
	if name == "" || tag == "" {
		return Image{}, errors.New("empty image name or tag")
	}
	if !strings.Contains(name, "/") {
		name = "library/" + name
	}
	return Image{Repo: name, Tag: tag}, nil
}

// semverRE is a tag of dotted numbers, an optional v and an optional suffix
// such as -alpine or -bookworm.
var semverRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(v?)([0-9]+(?:\.[0-9]+)*)(-.*)?$`) })

// preTokens mark a pre-release suffix (-rc1, -beta.2, ...).
var preTokens = map[string]bool{"rc": true, "alpha": true, "beta": true, "pre": true, "preview": true, "dev": true}

// version is a parsed semver-like tag.
type version struct {
	prefix string // "v" or ""
	nums   []int
	suffix string // "" or "-alpine" (with the dash)
	pre    bool
}

// parseVersion reads a tag in the semver-like scheme. ok is false for any
// other tag (latest, stable, alpine).
func parseVersion(tag string) (version, bool) {
	m := semverRE().FindStringSubmatch(tag)
	if m == nil {
		return version{}, false
	}
	v := version{prefix: m[1], suffix: m[3]}
	for _, part := range strings.Split(m[2], ".") {
		n, ok := atoi(part)
		if !ok {
			return version{}, false
		}
		v.nums = append(v.nums, n)
	}
	for _, tok := range strings.FieldsFunc(strings.ToLower(v.suffix), func(r rune) bool {
		return r < 'a' || r > 'z'
	}) {
		if preTokens[tok] {
			v.pre = true
		}
	}
	return v, true
}

// pinned reports whether a tag names a patch release (three or more numeric
// parts). Shorter tags (1.27, v2.3, stable) float: the checker compares their
// digest instead.
func pinned(tag string) bool {
	v, ok := parseVersion(tag)
	return ok && len(v.nums) >= 3
}

func atoi(s string) (int, bool) {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		if n > (1<<31-1-9)/10 {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, s != ""
}
