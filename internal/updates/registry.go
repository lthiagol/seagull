package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Registry reads the tags and digests of Docker Hub repositories. The checker
// depends on this interface only; tests use a fake.
type Registry interface {
	// Tags lists the repository's tags (every page, up to the registry's cap).
	Tags(ctx context.Context, repo string) ([]string, error)
	// Digest is the digest a tag resolves to: the index digest for a
	// multi-arch image, which is what docker records as a repo digest.
	Digest(ctx context.Context, repo, tag string) (string, error)
}

// ErrNotFound is a repository or tag the registry does not have, or does not
// show without a login.
var ErrNotFound = errors.New("not found")

// RateLimitError is a 429 from the registry. RetryAfter is 0 when the reply
// named no delay.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return "registry rate limit"
}

// Hub is the Docker Hub registry over the standard library's HTTP client,
// with anonymous pull tokens. The URLs are fields so tests can point them at
// a local server.
type Hub struct {
	API     string // registry base, default https://registry-1.docker.io
	Auth    string // token endpoint, default https://auth.docker.io/token
	Client  *http.Client
	MaxTags int          // tags read per repository, default DefaultMaxTags
	Log     *slog.Logger // debug notes (a tag list cut short); nil logs nothing

	mu     sync.Mutex
	tokens map[string]tokenEntry // repo -> pull token
}

// DefaultMaxTags caps the tags read for one repository in one check.
const DefaultMaxTags = 5000

// requestTimeout bounds each request to the registry.
const requestTimeout = 10 * time.Second

// maxBody bounds a registry reply that is read whole (tag pages, tokens).
const maxBody = 1 << 20

type tokenEntry struct {
	token string
	until time.Time
}

// NewHub returns the Docker Hub registry with the default endpoints. log gets
// the debug notes; nil logs nothing.
func NewHub(log *slog.Logger) *Hub {
	return &Hub{
		API:     "https://registry-1.docker.io",
		Auth:    "https://auth.docker.io/token",
		Client:  &http.Client{Timeout: requestTimeout, CheckRedirect: noRedirect},
		MaxTags: DefaultMaxTags,
		Log:     log,
	}
}

// noRedirect keeps the bearer token from following a redirect.
func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// token returns a pull token for repo, fetched when none is cached.
func (h *Hub) token(ctx context.Context, repo string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if e, ok := h.tokens[repo]; ok && time.Now().Before(e.until) {
		return e.token, nil
	}
	u := h.Auth + "?service=registry.docker.io&scope=" + url.QueryEscape("repository:"+repo+":pull")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		return "", errors.New("token request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", &RateLimitError{RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token request: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body); err != nil || body.Token == "" {
		return "", errors.New("token reply unreadable")
	}
	ttl := time.Duration(body.ExpiresIn) * time.Second
	if ttl <= 0 || ttl > time.Minute {
		ttl = time.Minute
	}
	if h.tokens == nil {
		h.tokens = map[string]tokenEntry{}
	}
	h.tokens[repo] = tokenEntry{token: body.Token, until: time.Now().Add(ttl / 2)}
	return body.Token, nil
}

// do sends one request to the registry for repo with a pull token.
func (h *Hub) do(ctx context.Context, method, repo, path string, accept []string) (*http.Response, error) {
	tok, err := h.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, h.API+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	for _, a := range accept {
		req.Header.Add("Accept", a)
	}
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, errors.New("registry request failed")
	}
	switch {
	// Docker Hub says 401 to a good token for a repository that does not exist,
	// such as a locally built image, or is private.
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusUnauthorized:
		resp.Body.Close()
		return nil, ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		resp.Body.Close()
		return nil, &RateLimitError{RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	case resp.StatusCode != http.StatusOK:
		resp.Body.Close()
		return nil, fmt.Errorf("registry: HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

// retryAfter reads a Retry-After value in seconds (the HTTP-date form is not
// used by the registry and reads as no delay).
func retryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// linkNext is the next-page target of a Link header.
var linkNext = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`<([^>]+)>;\s*rel="?next"?`) })

// Tags pages through tags/list until the last page, the cap, or a stop: a page
// with no tags, a next link already followed, or maxTagPages pages. A list cut
// short is logged at debug with the repo and the cap; the tags read so far are
// returned, so the best candidate among them is still reported.
func (h *Hub) Tags(ctx context.Context, repo string) ([]string, error) {
	limit := h.MaxTags
	if limit <= 0 {
		limit = DefaultMaxTags
	}
	var out []string
	path := "/v2/" + repo + "/tags/list?n=100"
	seen := map[string]bool{}
	complete := false // the last page read had no next link
	for pages := 0; len(out) < limit; pages++ {
		if pages == maxTagPages || seen[path] {
			break
		}
		seen[path] = true
		tags, next, err := h.page(ctx, repo, path)
		if err != nil {
			return nil, err
		}
		if len(tags) == 0 {
			complete = next == ""
			break
		}
		out = append(out, tags...)
		if next == "" {
			complete = true
			break
		}
		path = next
	}
	if len(out) > limit {
		out = out[:limit]
	}
	if !complete {
		h.logger().Debug("update check: tag list cut short", "repo", repo, "cap", limit, "tags", len(out))
	}
	return out, nil
}

// maxTagPages bounds the page loop of one repository. The tag cap normally
// ends it first; this ends a registry that keeps paging with no new tags.
const maxTagPages = 60

// page reads one tag page: its tags and the path of the next page ("" when
// it is the last).
func (h *Hub) page(ctx context.Context, repo, path string) ([]string, string, error) {
	resp, err := h.do(ctx, http.MethodGet, repo, path, []string{"application/json"})
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	var body struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body); err != nil {
		return nil, "", errors.New("tag list unreadable")
	}
	next := ""
	if m := linkNext().FindStringSubmatch(resp.Header.Get("Link")); m != nil {
		next = m[1]
	}
	return body.Tags, next, nil
}

// logger is the Hub's logger; a Hub without one logs nothing.
func (h *Hub) logger() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// manifestAccept asks for the index and the single-image manifest types, so
// the digest is the one docker records.
var manifestAccept = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// Digest is the Docker-Content-Digest of the tag's manifest (HEAD: no body).
func (h *Hub) Digest(ctx context.Context, repo, tag string) (string, error) {
	resp, err := h.do(ctx, http.MethodHead, repo, "/v2/"+repo+"/manifests/"+url.PathEscape(tag), manifestAccept)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	d := resp.Header.Get("Docker-Content-Digest")
	if !strings.HasPrefix(d, "sha256:") {
		return "", errors.New("manifest reply has no digest")
	}
	return d, nil
}
