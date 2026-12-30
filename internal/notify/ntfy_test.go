package notify

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lthiagol/seagull/internal/config"
)

const testToken = "tk-very-secret-123"

// secret is testToken as the config carries it.
var secret = config.Secret(testToken)

// request is one POST as the test server saw it.
type request struct {
	method, path, title, priority, tags, auth, body string
}

// recorder is a test ntfy server. status picks the reply for the i-th
// request (0-based); nil means 200.
type recorder struct {
	mu     sync.Mutex
	reqs   []request
	status func(i int) int
	gate   chan struct{} // when set, a request waits here before replying
}

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rec.mu.Lock()
	i := len(rec.reqs)
	rec.reqs = append(rec.reqs, request{
		method:   r.Method,
		path:     r.URL.Path,
		title:    r.Header.Get("Title"),
		priority: r.Header.Get("Priority"),
		tags:     r.Header.Get("Tags"),
		auth:     r.Header.Get("Authorization"),
		body:     string(body),
	})
	gate, status := rec.gate, rec.status
	rec.mu.Unlock()
	if gate != nil {
		<-gate
	}
	code := http.StatusOK
	if status != nil {
		code = status(i)
	}
	w.WriteHeader(code)
}

func (rec *recorder) got() []request {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]request(nil), rec.reqs...)
}

// newTest starts a server with rec and an Ntfy for it. The backoff is short
// so retries do not slow the tests.
func newTest(t *testing.T, rec *recorder, events []string, serious bool) (*Ntfy, *bytes.Buffer) {
	t.Helper()
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	var buf bytes.Buffer
	cfg := config.Ntfy{Server: srv.URL + "/base/", Topic: "seagull", Events: events, Token: secret}
	n := NewNtfy(cfg, serious, slog.New(slog.NewTextHandler(&buf, nil)))
	n.backoff = time.Millisecond
	n.drain = 5 * time.Second
	return n, &buf
}

var sample = Event{Kind: Drift, App: "web-app", Host: "seashore", Summary: "1 pending change(s)", Changes: []string{"web · image"}}

// TestNtfyPostsMessages: the request carries the method, the topic path, the
// headers per kind and the body; the token goes in the Authorization header.
func TestNtfyPostsMessages(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ev       Event
		serious  bool
		title    string
		priority string
		tags     string
	}{
		{"drift", sample, false, "web-app drifted from git", "3", "eyes"},
		{"drift serious", sample, true, "web-app drifted from git", "3", "eyes"},
		{"failed sync", Event{Kind: Failed, App: "web-app", Host: "seashore", Summary: "boom"}, false,
			"SQUAWK! web-app sync failed", "4", "rotating_light,warning"},
		{"failed sync serious", Event{Kind: Failed, App: "web-app", Summary: "boom"}, true,
			"web-app sync failed", "4", "rotating_light,warning"},
		{"degraded", Event{Kind: Failed, App: "web-app", Degraded: true, Summary: "containers degraded"}, false,
			"SQUAWK! web-app degraded", "4", "rotating_light,warning"},
		{"degraded serious", Event{Kind: Failed, App: "web-app", Degraded: true}, true,
			"web-app degraded", "4", "rotating_light,warning"},
		{"healed", Event{Kind: Healed, App: "web-app", Summary: "applied 1 change(s)"}, false,
			"MINE! web-app is back in line", "2", "white_check_mark"},
		{"healed serious", Event{Kind: Healed, App: "web-app"}, true,
			"web-app drift healed", "2", "white_check_mark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recorder{}
			n, _ := newTest(t, rec, nil, tc.serious)
			n.Notify(tc.ev)
			n.Close()
			reqs := rec.got()
			if len(reqs) != 1 {
				t.Fatalf("%d requests, want 1", len(reqs))
			}
			r := reqs[0]
			if r.method != http.MethodPost || r.path != "/base/seagull" {
				t.Errorf("request = %s %s, want POST /base/seagull", r.method, r.path)
			}
			if r.title != tc.title || r.priority != tc.priority || r.tags != tc.tags {
				t.Errorf("headers = %q / %q / %q, want %q / %q / %q", r.title, r.priority, r.tags, tc.title, tc.priority, tc.tags)
			}
			if r.auth != "Bearer "+testToken {
				t.Errorf("Authorization = %q", r.auth)
			}
			if !strings.HasPrefix(r.body, "host: "+tc.ev.Host+"\napp: web-app") {
				t.Errorf("body = %q, want host and app lines first", r.body)
			}
		})
	}
}

// TestNtfyBodyLists: a drift body names the changes as service · field and
// no values.
func TestNtfyBodyLists(t *testing.T) {
	rec := &recorder{}
	n, _ := newTest(t, rec, nil, false)
	n.Notify(Event{Kind: Drift, App: "a", Host: "h", Summary: "2 pending change(s)", Changes: []string{"web · image", "db · env"}})
	n.Close()
	want := "host: h\napp: a\n2 pending change(s)\nweb · image\ndb · env"
	if got := rec.got()[0].body; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// TestNtfyBodyCap: the body is at most 1 KiB, lists five changes and counts
// the rest, and never cuts a rune.
func TestNtfyBodyCap(t *testing.T) {
	long := strings.Repeat("é", 300) // 600 bytes per change
	var changes []string
	for i := range 8 {
		changes = append(changes, "svc"+string(rune('a'+i))+" · "+long)
	}
	rec := &recorder{}
	n, _ := newTest(t, rec, nil, false)
	n.Notify(Event{Kind: Healed, App: "a", Host: "h", Summary: "applied 8 change(s)", Changes: changes})
	n.Close()
	body := rec.got()[0].body
	if len(body) > maxBody {
		t.Errorf("body is %d bytes, want at most %d", len(body), maxBody)
	}
	if !utf8.ValidString(body) {
		t.Error("body cut inside a rune")
	}
	if !strings.HasPrefix(body, "host: h\napp: a\napplied 8 change(s)\n") {
		t.Errorf("body head = %q", body[:min(len(body), 60)])
	}
}

// TestNtfyEventFilter: only the enabled kinds are posted.
func TestNtfyEventFilter(t *testing.T) {
	rec := &recorder{}
	n, _ := newTest(t, rec, []string{"failed"}, false)
	n.Notify(sample)
	n.Notify(Event{Kind: Healed, App: "a"})
	n.Notify(Event{Kind: Failed, App: "a", Summary: "boom"})
	n.Close()
	reqs := rec.got()
	if len(reqs) != 1 || !strings.Contains(reqs[0].title, "sync failed") {
		t.Fatalf("requests = %+v, want only the failed event", reqs)
	}
}

// TestNtfyRetriesTransient: 5xx and 429 are retried; the third try lands.
func TestNtfyRetriesTransient(t *testing.T) {
	rec := &recorder{status: func(i int) int {
		if i < 2 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	}}
	n, buf := newTest(t, rec, nil, false)
	n.Notify(sample)
	n.Close()
	if got := len(rec.got()); got != 3 {
		t.Fatalf("%d requests, want 3", got)
	}
	if strings.Contains(buf.String(), "not delivered") {
		t.Errorf("logged a failure for a delivered event: %s", buf.String())
	}
}

// TestNtfyGivesUp: after three tries a persistent 500 is logged once and the
// event dropped; a 4xx is final at one try.
func TestNtfyGivesUp(t *testing.T) {
	rec := &recorder{status: func(int) int { return http.StatusInternalServerError }}
	n, buf := newTest(t, rec, nil, false)
	n.Notify(sample)
	n.Close()
	if got := len(rec.got()); got != attempts {
		t.Fatalf("%d requests, want %d", got, attempts)
	}
	if c := strings.Count(buf.String(), "not delivered"); c != 1 {
		t.Errorf("%d failure logs, want 1: %s", c, buf.String())
	}

	rec = &recorder{status: func(int) int { return http.StatusBadRequest }}
	n, buf = newTest(t, rec, nil, false)
	n.Notify(sample)
	n.Close()
	if got := len(rec.got()); got != 1 {
		t.Fatalf("4xx: %d requests, want 1", got)
	}
	if !strings.Contains(buf.String(), "HTTP 400") {
		t.Errorf("4xx log = %s", buf.String())
	}
}

// TestNtfyQueueDropsOldest: with the worker held on the first event and the
// queue full, new events push out the oldest queued ones. One WARN covers
// the run of drops.
func TestNtfyQueueDropsOldest(t *testing.T) {
	gate := make(chan struct{})
	rec := &recorder{gate: gate}
	n, buf := newTest(t, rec, nil, false)
	ev := func(i int) Event { return Event{Kind: Drift, App: "a", Host: "h", Summary: fmt.Sprintf("e%03d", i)} }

	n.Notify(ev(0))
	waitFor(t, "first request in flight", func() bool { return len(rec.got()) == 1 })
	for i := 1; i <= queueSize+2; i++ {
		n.Notify(ev(i))
	}
	close(gate)
	n.Close()

	// e0 was in flight; e1 and e2 were dropped; e3..e102 were queued.
	var lines []string
	for _, r := range rec.got() {
		lines = append(lines, r.body[strings.LastIndex(r.body, "\n")+1:])
	}
	if len(lines) != 1+queueSize {
		t.Fatalf("%d posted, want %d", len(lines), 1+queueSize)
	}
	if lines[0] != "e000" || lines[1] != "e003" || lines[len(lines)-1] != "e102" {
		t.Errorf("posted %s ... %s, want e000, e003 ... e102", lines[0], lines[len(lines)-1])
	}
	if c := strings.Count(buf.String(), "dropping the oldest"); c != 1 {
		t.Errorf("%d drop WARNs, want 1: %s", c, buf.String())
	}
}

// TestNtfyEnqueueWithConcurrentDrain: a worker empties the queue while enqueue
// runs. enqueue must not block, and what the worker takes plus what is left
// queued is an increasing run that ends with the newest message.
func TestNtfyEnqueueWithConcurrentDrain(t *testing.T) {
	var buf bytes.Buffer
	n := &Ntfy{queue: make(chan message, 1), log: slog.New(slog.NewTextHandler(&buf, nil))}
	const total = 5000
	stop := make(chan struct{})
	taken := make(chan []string, 1)
	go func() {
		var out []string
		for {
			select {
			case m := <-n.queue:
				out = append(out, m.body)
			case <-stop:
				taken <- out
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < total; i++ {
			n.enqueue(message{body: fmt.Sprintf("%05d", i)})
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("enqueue blocked")
	}
	close(stop)
	seq := <-taken
	for drained := false; !drained; {
		select {
		case m := <-n.queue:
			seq = append(seq, m.body)
		default:
			drained = true
		}
	}
	for i := 1; i < len(seq); i++ {
		if seq[i-1] >= seq[i] {
			t.Fatalf("out of order: %s before %s", seq[i-1], seq[i])
		}
	}
	if len(seq) == 0 || seq[len(seq)-1] != fmt.Sprintf("%05d", total-1) {
		t.Fatalf("last message %v, want %05d", seq, total-1)
	}
}

// waitFor polls ok for up to 5 s.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestNtfyShutdownDrains: Close posts what is queued before it returns.
func TestNtfyShutdownDrains(t *testing.T) {
	gate := make(chan struct{})
	rec := &recorder{gate: gate}
	n, buf := newTest(t, rec, nil, false)
	n.Notify(sample)
	waitFor(t, "first request in flight", func() bool { return len(rec.got()) == 1 })
	n.Notify(sample)
	n.Notify(sample)
	close(gate)
	n.Close()
	if got := len(rec.got()); got != 3 {
		t.Fatalf("%d posted at shutdown, want 3", got)
	}
	if strings.Contains(buf.String(), "not sent at shutdown") {
		t.Errorf("unexpected shutdown WARN: %s", buf.String())
	}
}

// TestNtfyShutdownTimesOut: a server that never answers does not hold Close
// past the drain budget; what is left is skipped with one WARN.
func TestNtfyShutdownTimesOut(t *testing.T) {
	gate := make(chan struct{})
	rec := &recorder{gate: gate}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(gate) }) // runs first: releases the handler before srv.Close
	var buf bytes.Buffer
	n := NewNtfy(config.Ntfy{Server: srv.URL, Topic: "seagull", Token: secret}, false, slog.New(slog.NewTextHandler(&buf, nil)))
	n.backoff = time.Millisecond
	n.drain = 200 * time.Millisecond

	n.Notify(sample)
	waitFor(t, "first request in flight", func() bool { return len(rec.got()) == 1 })
	n.Notify(sample)
	n.Notify(sample)
	start := time.Now()
	n.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Close took %v, want about the drain budget", d)
	}
	if !strings.Contains(buf.String(), "not sent at shutdown") {
		t.Errorf("no shutdown WARN: %s", buf.String())
	}
}

// TestNtfyNoSecretsInLogs: the token and the server URL stay out of the
// delivery logs, also for transport errors.
func TestNtfyNoSecretsInLogs(t *testing.T) {
	var buf bytes.Buffer
	n := NewNtfy(config.Ntfy{Server: "http://127.0.0.1:1", Topic: "seagull", Token: secret}, false, slog.New(slog.NewTextHandler(&buf, nil)))
	n.backoff = time.Millisecond
	n.drain = 5 * time.Second
	n.Notify(sample)
	n.Close()
	logs := buf.String()
	if !strings.Contains(logs, "not delivered") {
		t.Fatalf("no delivery failure logged: %s", logs)
	}
	for _, leak := range []string{testToken, "http://", "127.0.0.1:1/"} {
		if strings.Contains(logs, leak) {
			t.Errorf("log leaks %q: %s", leak, logs)
		}
	}
}

// TestNtfyTest: the test notification is one plain request whose status is
// returned, token included, no retry.
func TestNtfyTest(t *testing.T) {
	rec := &recorder{status: func(int) int { return http.StatusUnauthorized }}
	n, _ := newTest(t, rec, nil, false)
	defer n.Close()
	status, err := n.Test(context.Background())
	if err != nil || status != http.StatusUnauthorized {
		t.Fatalf("Test = %d, %v; want 401, nil", status, err)
	}
	reqs := rec.got()
	if len(reqs) != 1 || reqs[0].title != "seagull notify-test" || reqs[0].auth != "Bearer "+testToken {
		t.Fatalf("requests = %+v", reqs)
	}
}

// TestNtfyNilAndClosed: a nil Ntfy is inert, and nothing is posted after Close.
func TestNtfyNilAndClosed(t *testing.T) {
	var none *Ntfy
	none.Notify(sample)
	none.Close()

	rec := &recorder{}
	n, _ := newTest(t, rec, nil, false)
	n.Close()
	n.Close()
	n.Notify(sample)
	if got := len(rec.got()); got != 0 {
		t.Fatalf("%d posted after Close, want 0", got)
	}
}

// TestNtfyRedirectKeepsToken: a redirect is not followed, so the target never
// gets the token, and the redirect status is the final, non-retried status.
func TestNtfyRedirectKeepsToken(t *testing.T) {
	target := &recorder{}
	tsrv := httptest.NewServer(target)
	t.Cleanup(tsrv.Close)
	// Redirects to another port, keeping the path, with a 308 that resends the body.
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, tsrv.URL+r.URL.Path, http.StatusPermanentRedirect)
	}))
	t.Cleanup(front.Close)
	var buf bytes.Buffer
	n := NewNtfy(config.Ntfy{Server: front.URL, Topic: "seagull", Token: secret}, false, slog.New(slog.NewTextHandler(&buf, nil)))
	n.backoff = time.Millisecond
	n.drain = 5 * time.Second

	status, err := n.Test(context.Background())
	if err != nil || status != http.StatusPermanentRedirect {
		t.Fatalf("Test = %d, %v; want 308, nil", status, err)
	}
	n.Notify(sample)
	n.Close()
	if got := len(target.got()); got != 0 {
		t.Fatalf("redirect target received %d requests, want 0", got)
	}
	if !strings.Contains(buf.String(), "HTTP 308") || strings.Contains(buf.String(), testToken) {
		t.Errorf("log = %s, want HTTP 308 and no token", buf.String())
	}
}

// TestNtfyPrintsRedacted: the notifier, printed whole, never shows the token.
func TestNtfyPrintsRedacted(t *testing.T) {
	n := NewNtfy(config.Ntfy{Server: "https://ntfy.example.com", Topic: "seagull", Token: secret}, false, slog.New(slog.DiscardHandler))
	defer n.Close()
	for name, out := range map[string]string{
		"%v":  fmt.Sprintf("%v", n),
		"%+v": fmt.Sprintf("%+v", n),
		"%#v": fmt.Sprintf("%#v", n),
		"%s":  fmt.Sprintf("%s", n),
	} {
		if strings.Contains(out, testToken) {
			t.Errorf("%s leaks the token: %s", name, out)
		}
	}
	if !strings.Contains(fmt.Sprintf("%+v", n), "[redacted]") {
		t.Error("no redaction marker in the printed notifier")
	}
}

// TestNtfyGitEvents: git-down and git-back ride the failed filter and name
// the repo host, not an app.
func TestNtfyGitEvents(t *testing.T) {
	rec := &recorder{}
	n, _ := newTest(t, rec, []string{"failed"}, true)
	n.Notify(Event{Kind: GitDown, Host: "git.example.com", Summary: "git fetch failed"})
	n.Notify(Event{Kind: GitBack, Host: "git.example.com", Summary: "git fetch works again"})
	n.Close()
	reqs := rec.got()
	if len(reqs) != 2 || reqs[0].title != "git unreachable: git.example.com" || reqs[1].title != "git reachable again: git.example.com" {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].body != "repo host: git.example.com\ngit fetch failed" {
		t.Errorf("body = %q", reqs[0].body)
	}
}

// TestNtfyBodyKeepsTheCause: a long error keeps its start and its end, where
// the cause is, and never cuts a rune.
func TestNtfyBodyKeepsTheCause(t *testing.T) {
	rec := &recorder{}
	n, _ := newTest(t, rec, nil, false)
	n.Notify(Event{Kind: Failed, App: "a", Host: "h",
		Summary: "compose pull: exit status 1: " + strings.Repeat("é", 2000) + "\nno such image"})
	n.Close()
	body := rec.got()[0].body
	if len(body) > maxBody || !utf8.ValidString(body) {
		t.Errorf("body is %d bytes, valid %v; want at most %d, valid", len(body), utf8.ValidString(body), maxBody)
	}
	if !strings.HasPrefix(body, "host: h\napp: a\ncompose pull: exit status 1: é") ||
		!strings.Contains(body, "é\n...\né") || !strings.HasSuffix(body, "é\nno such image") {
		t.Errorf("body = %q, want the start and the end of the error", body)
	}
}

// TestNtfyBodyKeepsTheCauseBesideWarnings: long warnings are cut, not the cause
// of the error before them.
func TestNtfyBodyKeepsTheCauseBesideWarnings(t *testing.T) {
	rec := &recorder{}
	n, _ := newTest(t, rec, nil, false)
	long := strings.Repeat("w", 700)
	short := "compose up: exit status 1: " + strings.Repeat("x", 300) + " port is already allocated"
	n.Notify(Event{Kind: Failed, App: "a", Host: "h", Summary: short, Warnings: []string{"moved", long}})
	n.Notify(Event{Kind: Failed, App: "a", Host: "h", Summary: strings.Repeat("x", 4000) + " port is already allocated", Warnings: []string{long}})
	n.Close()
	want := "host: h\napp: a\n" + short + "; moved; " + long
	if got := rec.got()[0].body; got != want[:maxBody] {
		t.Errorf("body = %q, want %q", got, want[:maxBody])
	}
	if got := rec.got()[1].body; !strings.Contains(got, " port is already allocated; www") || len(got) != maxBody {
		t.Errorf("body of %d bytes = %q, want the cause and then the warning, cut at %d", len(got), got, maxBody)
	}
}

// TestNtfyBodyKeepsRoomForChanges: field changes still fit after a long summary.
func TestNtfyBodyKeepsRoomForChanges(t *testing.T) {
	rec := &recorder{}
	n, _ := newTest(t, rec, nil, false)
	n.Notify(Event{Kind: Healed, App: "a", Host: "h", Summary: strings.Repeat("x", 2000), Changes: []string{"web · image", "db · env"}})
	n.Close()
	if got := rec.got()[0].body; !strings.HasSuffix(got, "x\nweb · image\ndb · env") {
		t.Errorf("body = %q, want it to end with the changes", got)
	}
}
