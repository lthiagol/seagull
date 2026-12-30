package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lthiagol/seagull/internal/config"
)

const (
	queueSize      = 100
	attempts       = 3
	requestTimeout = 10 * time.Second
	maxBody        = 1024 // bytes
	maxSummary     = 800  // bytes of the summary in a body
	maxChanges     = 5    // field changes listed in a body
)

// Ntfy posts events to one ntfy topic. Notify only queues: a worker posts in
// the background, so a slow or down server never slows a reconcile.
type Ntfy struct {
	url     string
	token   config.Secret
	serious bool
	kinds   map[Kind]bool
	log     *slog.Logger
	client  *http.Client

	backoff time.Duration // wait before the first retry, doubled per retry
	drain   time.Duration // how long Close waits for the queue to post

	queue  chan message
	cancel context.CancelFunc
	done   chan struct{}

	mu         sync.Mutex // guards sends on queue and closed
	closed     bool
	dropWarned bool // a WARN is out for the current run of drops
}

// message is one request: its headers and body.
type message struct {
	title, priority, tags, body string
}

// NewNtfy starts the worker for cfg, which must have passed config.Load. With
// serious set the titles carry no mood. log gets delivery problems, which
// never name the token or the server URL.
func NewNtfy(cfg config.Ntfy, serious bool, log *slog.Logger) *Ntfy {
	kinds := map[Kind]bool{}
	events := cfg.Events
	if len(events) == 0 {
		events = config.NtfyEvents
	}
	for _, e := range events {
		kinds[Kind(e)] = true
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &Ntfy{
		url:     strings.TrimSuffix(cfg.Server, "/") + "/" + url.PathEscape(cfg.Topic),
		token:   cfg.Token,
		serious: serious,
		kinds:   kinds,
		log:     log,
		client:  &http.Client{CheckRedirect: noRedirect},
		backoff: time.Second,
		drain:   5 * time.Second,
		queue:   make(chan message, queueSize),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go n.run(ctx)
	return n
}

// String and GoString print the endpoint and a redacted token. fmt does not
// call the Secret's methods on the unexported token field, so the struct
// needs its own.
func (n *Ntfy) String() string {
	return "ntfy " + n.url + " token " + n.token.String()
}

func (n *Ntfy) GoString() string { return n.String() }

// Notify queues ev when its kind is enabled. It never blocks. A nil Ntfy
// ignores it.
func (n *Ntfy) Notify(ev Event) {
	if n == nil || !n.kinds[filterKind(ev.Kind)] {
		return
	}
	n.enqueue(render(ev, n.serious))
}

// enqueue adds m. A full queue drops its oldest message to make room, with
// one WARN for the run of drops.
func (n *Ntfy) enqueue(m message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	select {
	case n.queue <- m:
		n.dropWarned = false
		return
	default:
	}
	// Full: drop the oldest to make room. The worker can empty the queue at any
	// moment, so neither step may block while the mutex is held. A message
	// that still finds no room is a drop of the same run, under the same WARN.
	select {
	case <-n.queue:
	default:
	}
	if !n.dropWarned {
		n.log.Warn("ntfy: queue full, dropping the oldest notification", "queue", queueSize)
		n.dropWarned = true
	}
	select {
	case n.queue <- m:
	default:
	}
}

// Close stops the intake and waits up to drain for the queue to post. What
// is still queued after that is dropped. A nil Ntfy is a no-op.
func (n *Ntfy) Close() {
	if n == nil {
		return
	}
	n.mu.Lock()
	if !n.closed {
		n.closed = true
		close(n.queue)
	}
	n.mu.Unlock()
	t := time.NewTimer(n.drain)
	defer t.Stop()
	select {
	case <-n.done:
	case <-t.C:
		n.cancel()
		<-n.done
	}
	n.cancel()
}

// run posts the queue in order until it is closed. Once ctx is cancelled the
// rest is skipped, with one WARN.
func (n *Ntfy) run(ctx context.Context) {
	defer close(n.done)
	skipped := 0
	for m := range n.queue {
		if ctx.Err() != nil {
			skipped++
			continue
		}
		n.deliver(ctx, m)
	}
	if skipped > 0 {
		n.log.Warn("ntfy: notifications not sent at shutdown", "count", skipped)
	}
}

// deliver posts m. Transport errors, 429 and 5xx are retried with doubling
// backoff, up to attempts tries; other statuses are final.
func (n *Ntfy) deliver(ctx context.Context, m message) {
	wait := n.backoff
	for try := 1; ; try++ {
		status, err := n.post(ctx, m)
		if err == nil && status/100 == 2 {
			return
		}
		reason := err
		if err == nil {
			reason = fmt.Errorf("HTTP %d", status)
		}
		retry := err != nil || status == http.StatusTooManyRequests || status >= 500
		if !retry || try == attempts || ctx.Err() != nil {
			n.log.Warn("ntfy: notification not delivered", "attempts", try, "err", reason)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// Test posts one test notification at once, without retry, and returns the
// HTTP status. It is the notify-test command.
func (n *Ntfy) Test(ctx context.Context) (int, error) {
	return n.post(ctx, message{
		title:    "seagull notify-test",
		priority: "3",
		tags:     "bell",
		body:     "test notification from seagull",
	})
}

// post sends m once. The error never carries the URL or the token.
func (n *Ntfy) post(ctx context.Context, m message) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, strings.NewReader(m.body))
	if err != nil {
		return 0, unwrapURL(err)
	}
	req.Header.Set("Title", m.title)
	req.Header.Set("Priority", m.priority)
	req.Header.Set("Tags", m.tags)
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token.Reveal())
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return 0, unwrapURL(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode, nil
}

// noRedirect stops at the first reply. The token must never follow a
// redirect: Go copies Authorization to a redirect target on the same host
// whatever its scheme or port. A redirect status is then a final HTTP status.
func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// unwrapURL drops the request URL that a client error carries.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// render is the message of ev. The title carries the gull's mood unless the
// output is serious.
func render(ev Event, serious bool) message {
	var m message
	switch ev.Kind {
	case Healed:
		m.title = "MINE! " + ev.App + " is back in line"
		if serious {
			m.title = ev.App + " drift healed"
		}
		m.priority, m.tags = "2", "white_check_mark"
	case Failed:
		word := "sync failed"
		if ev.Degraded {
			word = "degraded"
		}
		m.title = "SQUAWK! " + ev.App + " " + word
		if serious {
			m.title = ev.App + " " + word
		}
		m.priority, m.tags = "4", "rotating_light,warning"
	case GitDown:
		m.title = "SQUAWK! git unreachable on " + ev.Host
		if serious {
			m.title = "git unreachable: " + ev.Host
		}
		m.priority, m.tags = "4", "rotating_light,warning"
	case GitBack:
		m.title = "MINE! git is back on " + ev.Host
		if serious {
			m.title = "git reachable again: " + ev.Host
		}
		m.priority, m.tags = "2", "white_check_mark"
	case Update:
		m.title = "Update available"
		m.priority, m.tags = "3", "arrow_up"
	default:
		m.title = ev.App + " drifted from git"
		m.priority, m.tags = "3", "eyes"
	}
	m.body = body(ev)
	return m
}

// body is host, app, the summary, the warnings and the first field changes,
// capped at maxBody bytes. The summary is cut before the warnings follow it, so
// that the cause of an error, at its end, stays.
func body(ev Event) string {
	var b strings.Builder
	ev.Summary = strings.Join(append([]string{cutMiddle(ev.Summary, maxSummary)}, ev.Warnings...), "; ")
	if ev.App == "" {
		// A git event is per repo host, not per app.
		fmt.Fprintf(&b, "repo host: %s\n%s\n", ev.Host, ev.Summary)
	} else {
		fmt.Fprintf(&b, "host: %s\napp: %s\n%s\n", ev.Host, ev.App, ev.Summary)
	}
	for i, c := range ev.Changes {
		if i == maxChanges {
			fmt.Fprintf(&b, "+%d more\n", len(ev.Changes)-maxChanges)
			break
		}
		b.WriteString(c + "\n")
	}
	return truncate(strings.TrimRight(b.String(), "\n"), maxBody)
}

// cutMiddle cuts s to at most n bytes, on rune boundaries: a quarter from its
// start (what failed) and the rest from its end (the cause of an error).
func cutMiddle(s string, n int) string {
	const mark = "\n...\n"
	if len(s) <= n {
		return s
	}
	head := truncate(s, n/4)
	cut := len(s) - (n - n/4 - len(mark))
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return head + mark + s[cut:]
}

// truncate cuts s to at most n bytes, on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
