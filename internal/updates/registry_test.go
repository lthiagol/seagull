package updates

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHub serves the token endpoint and the v2 API of one test repository.
type fakeHub struct {
	mu         sync.Mutex
	tokenCalls int
	tags       []string // served in pages of 2
	digest     string
	rate       bool // answer 429 with Retry-After: 120
	tokenRate  bool // answer the token request with 429 and Retry-After: 60
	missing    int  // the status every registry request gets, 0: none
	// mode is "empty" (every page is empty, with a next link to a new path) or
	// "repeat" (every page has a tag and a next link to the first page).
	mode  string
	pages int // tag pages served
}

func (f *fakeHub) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/token":
			f.tokenCalls++
			if f.tokenRate {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"token":"t0k","expires_in":300}`)
			return
		case r.Header.Get("Authorization") != "Bearer t0k":
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.rate {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if f.missing != 0 {
			w.WriteHeader(f.missing)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/tags/list") && f.mode == "empty":
			f.pages++
			w.Header().Set("Link", fmt.Sprintf(`</v2/library/nginx/tags/list?n=100&last=x%d>; rel="next"`, f.pages))
			fmt.Fprint(w, `{"name":"library/nginx","tags":[]}`)
		case strings.HasSuffix(r.URL.Path, "/tags/list") && f.mode == "repeat":
			f.pages++
			w.Header().Set("Link", `</v2/library/nginx/tags/list?n=100>; rel="next"`)
			fmt.Fprint(w, `{"name":"library/nginx","tags":["1.0.0"]}`)
		case strings.HasSuffix(r.URL.Path, "/tags/list"):
			f.pages++
			last := r.URL.Query().Get("last")
			start := 0
			if last != "" {
				for i, tg := range f.tags {
					if tg == last {
						start = i + 1
					}
				}
			}
			end := min(start+2, len(f.tags))
			if end < len(f.tags) {
				w.Header().Set("Link", fmt.Sprintf(`</v2/library/nginx/tags/list?n=2&last=%s>; rel="next"`, f.tags[end-1]))
			}
			fmt.Fprintf(w, `{"name":"library/nginx","tags":[%s]}`, quoted(f.tags[start:end]))
		case strings.Contains(r.URL.Path, "/manifests/"):
			w.Header().Set("Docker-Content-Digest", f.digest)
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func quoted(tags []string) string {
	parts := make([]string, len(tags))
	for i, tg := range tags {
		parts[i] = fmt.Sprintf("%q", tg)
	}
	return strings.Join(parts, ",")
}

// hubFor serves f and returns a Hub pointed at it.
func hubFor(t *testing.T, f *fakeHub) *Hub {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	h := NewHub(nil)
	h.API = srv.URL
	h.Auth = srv.URL + "/token"
	h.Client = srv.Client()
	return h
}

func TestHubTagsPaginate(t *testing.T) {
	f := &fakeHub{tags: []string{"1.27.1", "1.27.2", "1.28.0", "latest", "1.28.1"}}
	h := hubFor(t, f)
	got, err := h.Tags(context.Background(), "library/nginx")
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}
	if strings.Join(got, " ") != strings.Join(f.tags, " ") {
		t.Errorf("Tags = %v, want %v", got, f.tags)
	}
	if f.tokenCalls != 1 {
		t.Errorf("token calls = %d, want 1 (cached for the repo)", f.tokenCalls)
	}
}

func TestHubTagsCapped(t *testing.T) {
	f := &fakeHub{tags: []string{"1.0.0", "1.0.1", "1.0.2", "1.0.3", "1.0.4"}}
	h := hubFor(t, f)
	h.MaxTags = 3
	got, err := h.Tags(context.Background(), "library/nginx")
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("got %d tags, want the cap of 3", len(got))
	}
}

func TestHubDigest(t *testing.T) {
	f := &fakeHub{digest: "sha256:" + strings.Repeat("ab", 32)}
	h := hubFor(t, f)
	d, err := h.Digest(context.Background(), "library/nginx", "latest")
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}
	if d != f.digest {
		t.Errorf("Digest = %s, want %s", d, f.digest)
	}
}

func TestHubNotFound(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusUnauthorized} {
		h := hubFor(t, &fakeHub{missing: code})
		if _, err := h.Digest(context.Background(), "library/nginx", "nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("HTTP %d: err = %v, want ErrNotFound", code, err)
		}
	}
	// A 403 is a failed lookup: it must not replace a saved answer.
	h := hubFor(t, &fakeHub{missing: http.StatusForbidden})
	if _, err := h.Digest(context.Background(), "library/nginx", "nope"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("HTTP 403: err = %v, want an error other than ErrNotFound", err)
	}
}

func TestHubRateLimitCarriesRetryAfter(t *testing.T) {
	h := hubFor(t, &fakeHub{rate: true})
	_, err := h.Tags(context.Background(), "library/nginx")
	var rl *RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want a RateLimitError", err)
	}
	if rl.RetryAfter != 120*time.Second {
		t.Errorf("RetryAfter = %v, want 2m", rl.RetryAfter)
	}
}

// A 429 from the token endpoint is a rate limit like the registry's own.
func TestHubTokenRateLimit(t *testing.T) {
	h := hubFor(t, &fakeHub{tokenRate: true})
	_, err := h.Tags(context.Background(), "library/nginx")
	var rl *RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want a RateLimitError", err)
	}
	if rl.RetryAfter != time.Minute {
		t.Errorf("RetryAfter = %v, want 1m", rl.RetryAfter)
	}
}

// runTags runs Tags in a goroutine and fails the test when it does not return.
func runTags(t *testing.T, h *Hub, repo string) ([]string, error) {
	t.Helper()
	type result struct {
		tags []string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		tags, err := h.Tags(context.Background(), repo)
		done <- result{tags, err}
	}()
	select {
	case r := <-done:
		return r.tags, r.err
	case <-time.After(5 * time.Second):
		t.Fatal("Tags did not return: the page loop never ends")
		return nil, nil
	}
}

// An empty page with a next link ends the loop (no new tags to read).
func TestHubTagsStopOnEmptyPage(t *testing.T) {
	f := &fakeHub{mode: "empty"}
	h := hubFor(t, f)
	tags, err := runTags(t, h, "library/nginx")
	if err != nil || len(tags) != 0 {
		t.Errorf("Tags = %v, %v; want none and no error", tags, err)
	}
	if f.pages != 1 {
		t.Errorf("pages served = %d, want 1 (the empty page stops the loop)", f.pages)
	}
}

// A next link that repeats an earlier page ends the loop.
func TestHubTagsStopOnRepeatedLink(t *testing.T) {
	f := &fakeHub{mode: "repeat"}
	h := hubFor(t, f)
	tags, err := runTags(t, h, "library/nginx")
	if err != nil || len(tags) != 1 || tags[0] != "1.0.0" {
		t.Errorf("Tags = %v, %v; want [1.0.0]", tags, err)
	}
	if f.pages != 1 {
		t.Errorf("pages served = %d, want 1 (the repeated link is never fetched)", f.pages)
	}
}

// A tag list cut at the cap is logged at debug with the repo and the cap, and
// the tags read so far are returned.
func TestHubTagsCapLogsCutShort(t *testing.T) {
	f := &fakeHub{tags: []string{"1.0.0", "1.0.1", "1.0.2", "1.0.3", "1.0.4"}}
	h := hubFor(t, f)
	var logs bytes.Buffer
	h.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.MaxTags = 3
	tags, err := runTags(t, h, "library/nginx")
	if err != nil || len(tags) != 3 {
		t.Fatalf("Tags = %v, %v; want the 3 read", tags, err)
	}
	out := logs.String()
	if !strings.Contains(out, "tag list cut short") || !strings.Contains(out, "repo=library/nginx") || !strings.Contains(out, "cap=3") {
		t.Errorf("log = %q; want the cut-short note with repo and cap", out)
	}
}

// A complete list is not logged as cut short.
func TestHubTagsCompleteNotLogged(t *testing.T) {
	f := &fakeHub{tags: []string{"1.0.0", "1.0.1"}}
	h := hubFor(t, f)
	var logs bytes.Buffer
	h.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if _, err := runTags(t, h, "library/nginx"); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Errorf("log = %q, want nothing for a complete list", logs.String())
	}
}
