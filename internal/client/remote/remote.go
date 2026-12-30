// Package remote is the client.Backend that talks to `seagull serve` over its
// unix socket (internal/server). Every read carries a timeout so a hung
// server never freezes the TUI; transport failures and timeouts wrap
// client.ErrUnreachable.
package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	osuser "os/user"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

// Tunables; vars so tests can shrink them.
var (
	// ReadTimeout bounds every read request.
	ReadTimeout = 5 * time.Second
	// InventoryTimeout bounds an inventory read. It is above the server's own
	// bound (the controller reads a host for at most 10 s), so a read the
	// server finishes still reaches the client.
	InventoryTimeout = 15 * time.Second
	// ScanTimeout bounds an orphan report or an image read: above the 30 s the
	// server gives a host for either.
	ScanTimeout = 35 * time.Second
	// HostContainerTimeout bounds a log or stats read of a container:
	// above the server's own bounds (10s for logs, 5s plus an inspect for
	// stats), so the server's error or partial lines arrive instead of a bare
	// client timeout.
	HostContainerTimeout = 15 * time.Second
	// BackoffMin and BackoffMax bound the watch reconnect delay (doubling).
	BackoffMin = 200 * time.Millisecond
	BackoffMax = 5 * time.Second
	// StallAfter drops a watch stream that sent nothing (not even a
	// heartbeat) for this long.
	StallAfter = 3 * server.Heartbeat
	// SSHIdleTimeout closes an ssh connection no request used for this long:
	// each one holds an ssh here and a dial-stdio on the server host.
	SSHIdleTimeout = 90 * time.Second
)

// sshMaxIdle is how many idle ssh connections are kept: above the reads the
// TUI runs side by side (snapshot, events and what the open page reads). Go's
// default of 2 would log in again on every tick.
const sshMaxIdle = 6

// Backend is the remote client.
type Backend struct {
	socket string // what errors name: the socket path, or the ssh:// target
	hc     *http.Client
	ssh    *sshDialer // nil for a unix socket
	// snaps and events hold the last answer of the reads that send If-None-Match.
	snaps  etagCache[client.Snapshot]
	events etagCache[server.EventsResponse]
	// api is the API number of the last snapshot, nil before the first one.
	api atomic.Pointer[int]
}

// newBackend returns a client over hc with the read caches sized: one
// snapshot, and a few event queries (the TUI's and the filtered ones).
func newBackend(socket string, hc *http.Client, ssh *sshDialer) *Backend {
	return &Backend{socket: socket, hc: hc, ssh: ssh,
		snaps:  etagCache[client.Snapshot]{max: 1},
		events: etagCache[server.EventsResponse]{max: 4}}
}

// New returns a client for the server on the unix socket at path.
func New(path string) *Backend {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}
	return newBackend(path, &http.Client{Transport: tr}, nil)
}

// NewSSH returns a client for the server behind an ssh:// target: each
// connection runs `ssh ... dial-stdio` on the remote host (see SSHTarget).
func NewSSH(t SSHTarget) *Backend {
	d := newSSHDialer(t)
	tr := &http.Transport{DialContext: d.DialContext, MaxIdleConnsPerHost: sshMaxIdle, IdleConnTimeout: SSHIdleTimeout}
	return newBackend(t.String(), &http.Client{Transport: tr}, d)
}

// Close drops idle connections and kills the ssh processes of an ssh://
// backend. Calls after Close fail as unreachable.
func (b *Backend) Close() error {
	b.hc.CloseIdleConnections()
	if b.ssh != nil {
		b.ssh.close()
	}
	return nil
}

const base = "http://seagull"

// do sends one request and decodes a 2xx JSON answer into out (nil = none).
// timeout > 0 bounds the request. Anything but a read is refused when the
// server is on another API (see checkAPI).
func (b *Backend) do(ctx context.Context, method, path string, body, out any, timeout time.Duration) error {
	if method != http.MethodGet {
		if err := b.checkAPI(ctx); err != nil {
			return err
		}
	}
	_, _, err := b.doTagged(ctx, method, path, body, "", out, timeout)
	return err
}

// checkAPI refuses a server on another API than this client's. It goes by the
// last snapshot, and reads one when there is none yet: a CLI command may be the
// first request. A server that answers that read with an error is not refused:
// the command gets its own answer.
func (b *Backend) checkAPI(ctx context.Context) error {
	if b.api.Load() == nil {
		var se *statusError
		if _, err := b.Snapshot(ctx); err != nil && !errors.As(err, &se) {
			return err
		}
	}
	if api := b.api.Load(); api != nil && *api != client.APIVersion {
		return fmt.Errorf("the seagull daemon runs API %d, this client API %d: action refused", *api, client.APIVersion)
	}
	return nil
}

// doTagged is do for a read that may already hold an answer with ETag etag
// ("" for none). It returns the answer's ETag, and notModified when the server
// answered 304: out is then not decoded, and the caller keeps what it held.
func (b *Backend) doTagged(ctx context.Context, method, path string, body any, etag string, out any, timeout time.Duration) (string, bool, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return "", false, err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return "", false, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		// A link that died in silence took every idle connection with it: without
		// this, each next read would wait out its time on another one.
		if b.ssh != nil && errors.Is(err, context.DeadlineExceeded) {
			b.hc.CloseIdleConnections()
		}
		if hint := accessHint(b.socket, err); hint != nil {
			return "", false, fmt.Errorf("%w: %w", client.ErrUnreachable, hint)
		}
		return "", false, fmt.Errorf("%w: %s: %v", client.ErrUnreachable, b.socket, unwrapURL(err))
	}
	defer resp.Body.Close()
	if etag != "" && resp.StatusCode == http.StatusNotModified {
		return etag, true, nil
	}
	if resp.StatusCode/100 != 2 {
		var e server.ErrorResponse
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		if resp.StatusCode == http.StatusNotImplemented && e.Error == model.ErrImageUnsupported.Error() {
			return "", false, model.ErrImageUnsupported
		}
		if resp.StatusCode == http.StatusNotImplemented && e.Error == model.ErrInventoryUnsupported.Error() {
			return "", false, model.ErrInventoryUnsupported
		}
		return "", false, &statusError{code: resp.StatusCode, msg: e.Error, body: data}
	}
	tag := resp.Header.Get("ETag")
	if out == nil {
		return tag, false, nil
	}
	// The cap is one byte past maxResponse, so a body of exactly the cap decodes.
	lr := &io.LimitedReader{R: resp.Body, N: maxResponse + 1}
	err = json.NewDecoder(lr).Decode(out)
	if lr.N <= 0 {
		return "", false, fmt.Errorf("response from %s larger than 64 MiB", b.socket)
	}
	if err != nil {
		return "", false, fmt.Errorf("%w: decode %s: %v", client.ErrUnreachable, path, err)
	}
	return tag, false, nil
}

// answer is one decoded read and the ETag the server sent with it.
type answer[T any] struct {
	etag string
	val  T
}

// etagCache keeps the last answer of each read path, at most max paths: a
// path read with new parameters pushes out the oldest. Backend is shared by
// goroutines, so the cache locks itself.
type etagCache[T any] struct {
	mu    sync.Mutex
	max   int
	order []string // paths, oldest first
	items map[string]answer[T]
}

// get returns the path's answer (zero when it has none: no etag to send).
func (c *etagCache[T]) get(path string) answer[T] {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.items[path]
}

func (c *etagCache[T]) put(path string, a answer[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]answer[T]{}
	}
	if _, ok := c.items[path]; !ok {
		c.order = append(c.order, path)
		if len(c.order) > c.max {
			delete(c.items, c.order[0])
			c.order = c.order[1:]
		}
	}
	c.items[path] = a
}

// maxResponse caps a decoded answer: a snapshot of a large fleet is a few
// MiB, and a server or proxy that sends more than this is not one to decode
// unbounded. A var so tests can shrink it.
var maxResponse int64 = 64 << 20

// statusError is a non-2xx answer: its text is the server's error, and the
// body is kept for answers that carry more (a refused credential's check).
type statusError struct {
	code int
	msg  string
	body []byte
}

func (e *statusError) Error() string { return e.msg }

// accessHint is the error for a socket the user may not open (a permission
// error, e.g. the service's socket for a user outside its group). It says how to get
// access (the seagull group, or root). nil when the dial error needs no hint.
func accessHint(path string, err error) error {
	// Only a permission error: a missing socket (service stopped) is not a
	// group problem.
	if !errors.Is(err, fs.ErrPermission) {
		return nil
	}
	user := strconv.Itoa(os.Getuid())
	if u, err := osuser.Current(); err == nil && u.Username != "" {
		user = u.Username
	}
	return &accessErr{msg: fmt.Sprintf("the seagull service socket %s is not accessible to %s: add %s to the seagull group (sudo usermod -aG seagull %s, then log in again) or run as root", path, user, user, user), err: err}
}

// accessErr is accessHint's error: its text says how to get access, and it
// still unwraps to the dial error, so errors.Is(err, fs.ErrPermission) holds.
type accessErr struct {
	msg string
	err error
}

func (e *accessErr) Error() string { return e.msg }
func (e *accessErr) Unwrap() error { return e.err }

// unwrapURL drops url.Error's "Get \"http://seagull/...\":" prefix.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// snapPath is the snapshot read's path, its key in the cache.
const snapPath = "/v1/snapshot"

// Snapshot reads the server's snapshot. A read the server answers "not
// modified" returns the value the last read decoded: its Tag is the one the
// caller sends back to know it is the same state.
func (b *Backend) Snapshot(ctx context.Context) (client.Snapshot, error) {
	held := b.snaps.get(snapPath)
	var snap client.Snapshot
	etag, notModified, err := b.doTagged(ctx, http.MethodGet, snapPath, nil, held.etag, &snap, ReadTimeout)
	if err != nil {
		return snap, err
	}
	if notModified {
		return held.val, nil
	}
	api := snap.API
	b.api.Store(&api)
	snap.Tag = etag
	if etag != "" {
		b.snaps.put(snapPath, answer[client.Snapshot]{etag: etag, val: snap})
	}
	return snap, nil
}

func (b *Backend) Events(ctx context.Context, q client.EventQuery) ([]model.Event, int, error) {
	v := url.Values{}
	if q.App != "" {
		v.Set("app", q.App)
	}
	if q.Host != "" {
		v.Set("host", q.Host)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	path := "/v1/events?" + v.Encode()
	held := b.events.get(path)
	var resp server.EventsResponse
	etag, notModified, err := b.doTagged(ctx, http.MethodGet, path, nil, held.etag, &resp, ReadTimeout)
	if err != nil {
		return resp.Events, resp.Total, err
	}
	if notModified {
		return held.val.Events, held.val.Total, nil
	}
	if etag != "" {
		b.events.put(path, answer[server.EventsResponse]{etag: etag, val: resp})
	}
	return resp.Events, resp.Total, nil
}

func (b *Backend) Orphans(ctx context.Context) ([]model.Orphan, bool, error) {
	var resp server.OrphansResponse
	err := b.do(ctx, http.MethodGet, "/v1/orphans", nil, &resp, ScanTimeout)
	return resp.Orphans, resp.Incomplete, err
}

func appPath(app, verb string) string {
	return "/v1/apps/" + url.PathEscape(app) + "/" + verb
}

// Commands carry no timeout of their own: a sync may pull images for minutes.
// The caller's ctx bounds them.

func (b *Backend) Sync(ctx context.Context, app string) error {
	return b.do(ctx, http.MethodPost, appPath(app, "sync"), nil, nil, 0)
}

func (b *Backend) Refresh(ctx context.Context, app string) error {
	return b.do(ctx, http.MethodPost, appPath(app, "refresh"), nil, nil, 0)
}

func (b *Backend) Lifecycle(ctx context.Context, app, action string) error {
	return b.do(ctx, http.MethodPost, appPath(app, "lifecycle"), server.LifecycleRequest{Action: action}, nil, 0)
}

func (b *Backend) SetPaused(ctx context.Context, app string, paused bool) error {
	return b.do(ctx, http.MethodPost, appPath(app, "paused"), server.PausedRequest{Paused: paused}, nil, 0)
}

// CheckUpdates asks the server for an update check now. It carries no timeout
// of its own: the check makes registry requests, bounded by the caller's ctx.
func (b *Backend) CheckUpdates(ctx context.Context) error {
	return b.do(ctx, http.MethodPost, "/v1/updates/check", nil, nil, 0)
}

func (b *Backend) Logs(ctx context.Context, app, container string, tail int) ([]model.LogLine, error) {
	v := url.Values{"app": {app}, "container": {container}}
	if tail > 0 {
		v.Set("tail", strconv.Itoa(tail))
	}
	var lines []model.LogLine
	err := b.do(ctx, http.MethodGet, "/v1/logs?"+v.Encode(), nil, &lines, HostContainerTimeout)
	return lines, err
}

func (b *Backend) Image(ctx context.Context, app, container string) (model.ImageInfo, error) {
	var info model.ImageInfo
	err := b.do(ctx, http.MethodGet, appPath(app, "containers/"+url.PathEscape(container)+"/image"), nil, &info, ScanTimeout)
	return info, err
}

// Inventory reads one host's inventory from the server. An unknown host is
// model.ErrNoHost (the server answers 404 with its text).
func (b *Backend) Inventory(ctx context.Context, host string) (model.HostInventory, error) {
	var inv model.HostInventory
	err := b.do(ctx, http.MethodGet, "/v1/inventory?"+url.Values{"host": {host}}.Encode(), nil, &inv, InventoryTimeout)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusNotFound && strings.HasPrefix(se.msg, model.ErrNoHost.Error()) {
		return model.HostInventory{}, fmt.Errorf("%w: %q", model.ErrNoHost, host)
	}
	return inv, err
}

// HostContainerLogs reads a container's log lines of any project on a host.
// The server's errors map back to the model sentinels (hostContainerErr).
func (b *Backend) HostContainerLogs(ctx context.Context, host, id string, tail int) ([]model.LogLine, error) {
	v := url.Values{}
	if tail > 0 {
		v.Set("tail", strconv.Itoa(tail))
	}
	var lines []model.LogLine
	if err := b.do(ctx, http.MethodGet, hostContainerPath(host, id, "logs")+"?"+v.Encode(), nil, &lines, HostContainerTimeout); err != nil {
		return nil, hostContainerErr(err, host, id)
	}
	return lines, nil
}

// HostContainerStats reads one stats sample of a container of any project on a
// host. A stopped container is model.ErrNotRunning.
func (b *Backend) HostContainerStats(ctx context.Context, host, id string) (model.ContainerStats, error) {
	var st model.ContainerStats
	if err := b.do(ctx, http.MethodGet, hostContainerPath(host, id, "stats"), nil, &st, HostContainerTimeout); err != nil {
		return model.ContainerStats{}, hostContainerErr(err, host, id)
	}
	return st, nil
}

func hostContainerPath(host, id, verb string) string {
	return "/v1/hosts/" + url.PathEscape(host) + "/containers/" + url.PathEscape(id) + "/" + verb
}

// hostContainerErr maps the server's answer to a container read to the model
// sentinels, so errors.Is tells the same story as on a local backend. A 501
// is mapped by do already.
func hostContainerErr(err error, host, id string) error {
	var se *statusError
	if !errors.As(err, &se) {
		return err
	}
	switch {
	case se.code == http.StatusNotFound && strings.HasPrefix(se.msg, model.ErrNoHost.Error()):
		return fmt.Errorf("%w: %q", model.ErrNoHost, host)
	case se.code == http.StatusNotFound && strings.HasPrefix(se.msg, model.ErrNoContainer.Error()):
		return fmt.Errorf("%w: %q", model.ErrNoContainer, id)
	case se.code == http.StatusConflict && strings.HasPrefix(se.msg, model.ErrNotRunning.Error()):
		return fmt.Errorf("%w: %q", model.ErrNotRunning, id)
	}
	return err
}

func (b *Backend) Compose(ctx context.Context, app string) (model.ComposeView, error) {
	var v model.ComposeView
	err := b.do(ctx, http.MethodGet, appPath(app, "compose"), nil, &v, ReadTimeout)
	return v, err
}

// Watch follows the server's change stream, reconnecting with backoff until
// ctx is done. Each (re)connect and each disconnect also send a value, so the
// TUI re-reads at once: the snapshot after a reconnect, the failed read (the
// disconnected state) after a drop.
func (b *Backend) Watch(ctx context.Context) (<-chan struct{}, error) {
	out := make(chan struct{}, 1)
	notify := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(out)
		delay := BackoffMin
		for ctx.Err() == nil {
			if b.stream(ctx, notify) {
				delay = BackoffMin
			}
			notify()
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, BackoffMax)
		}
	}()
	return out, nil
}

// stream runs one watch connection until it ends; it reports whether the
// connection was established.
func (b *Backend) stream(ctx context.Context, notify func()) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/watch", nil)
	if err != nil {
		return false
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	notify()
	stall := time.AfterFunc(StallAfter, cancel)
	defer stall.Stop()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		stall.Reset(StallAfter)
		if line := sc.Text(); strings.HasPrefix(line, "event:") && strings.TrimSpace(line[len("event:"):]) == "change" {
			notify()
		}
	}
	return true
}

var _ client.Backend = (*Backend)(nil)

// draftPath is /v1/drafts/{name}/{verb} (the draft itself for an empty verb).
func draftPath(draft, verb string) string {
	if verb == "" {
		return "/v1/drafts/" + url.PathEscape(draft)
	}
	return "/v1/drafts/" + url.PathEscape(draft) + "/" + verb
}

// CreateDraft posts a draft spec.
func (b *Backend) CreateDraft(ctx context.Context, spec model.DraftSpec) (model.DraftInfo, error) {
	var info model.DraftInfo
	err := b.do(ctx, http.MethodPost, "/v1/drafts", spec, &info, 0)
	return info, err
}

// DraftDetail reads a draft's detail.
func (b *Backend) DraftDetail(ctx context.Context, draft string) (model.DraftDetail, error) {
	var det model.DraftDetail
	err := b.do(ctx, http.MethodGet, draftPath(draft, ""), nil, &det, ReadTimeout)
	return det, err
}

// DraftRead reads one file of a draft.
func (b *Backend) DraftRead(ctx context.Context, draft, path string) (model.DraftFile, error) {
	var f model.DraftFile
	err := b.do(ctx, http.MethodGet, draftPath(draft, "file")+"?path="+url.QueryEscape(path), nil, &f, ReadTimeout)
	return f, err
}

// DraftWrite replaces a file of a draft and returns its new version. Content
// that is not UTF-8 is refused here, in the server's words: JSON would replace
// the bad bytes, and the server would save the changed text.
func (b *Backend) DraftWrite(ctx context.Context, draft, path, content, version string) (string, error) {
	if !utf8.ValidString(content) {
		return "", fmt.Errorf("path %q: text files only", path)
	}
	var resp server.DraftWriteResponse
	err := b.do(ctx, http.MethodPut, draftPath(draft, "file"), server.DraftWriteRequest{Path: path, Content: content, Version: version}, &resp, ReadTimeout)
	return resp.Version, err
}

// DraftRemove deletes a file or an empty folder of a draft.
func (b *Backend) DraftRemove(ctx context.Context, draft, path string) error {
	return b.do(ctx, http.MethodDelete, draftPath(draft, "file")+"?path="+url.QueryEscape(path), nil, nil, ReadTimeout)
}

// DraftMkdir creates a folder in a draft.
func (b *Backend) DraftMkdir(ctx context.Context, draft, path string) error {
	return b.do(ctx, http.MethodPost, draftPath(draft, "dirs"), server.DraftPathRequest{Path: path}, nil, ReadTimeout)
}

// SealPreview previews a seal of a draft: it reads the folder only.
func (b *Backend) SealPreview(ctx context.Context, draft string) (model.SealPreview, error) {
	var pv model.SealPreview
	err := b.do(ctx, http.MethodGet, draftPath(draft, "seal-preview"), nil, &pv, ReadTimeout)
	return pv, err
}

// SealDraft commits a draft's seal.
func (b *Backend) SealDraft(ctx context.Context, draft, token, message string) (model.DraftSeal, error) {
	var seal model.DraftSeal
	err := b.do(ctx, http.MethodPost, draftPath(draft, "seal"), server.DraftSealRequest{Token: token, Message: message}, &seal, 0)
	return seal, err
}

// RollbackDraft restores a draft's folder to a seal; confirm must be its name.
func (b *Backend) RollbackDraft(ctx context.Context, draft, seal, confirm string) error {
	return b.do(ctx, http.MethodPost, draftPath(draft, "rollback"), server.DraftRollbackRequest{Seal: seal, Confirm: confirm}, nil, ReadTimeout)
}

// SetDraftAutoSync turns a draft's autoSync on or off.
func (b *Backend) SetDraftAutoSync(ctx context.Context, draft string, on bool) error {
	return b.do(ctx, http.MethodPost, draftPath(draft, "autosync"), server.DraftAutoSyncRequest{On: on}, nil, ReadTimeout)
}

// PublishDraft pushes a draft's sealed history to a repo; the push can take a
// while, so it has no client timeout.
func (b *Backend) PublishDraft(ctx context.Context, draft string, spec model.PublishSpec) (model.PublishResult, error) {
	var res model.PublishResult
	err := b.do(ctx, http.MethodPost, draftPath(draft, "publish"), spec, &res, 0)
	return res, err
}

// DiscardDraft removes a draft; confirm must be its name.
func (b *Backend) DiscardDraft(ctx context.Context, draft, confirm string) error {
	return b.do(ctx, http.MethodPost, draftPath(draft, "discard"), server.DraftDiscardRequest{Confirm: confirm}, nil, 0)
}

// CreatePreview posts a preview spec.
func (b *Backend) CreatePreview(ctx context.Context, spec model.PreviewSpec) (model.PreviewInfo, error) {
	var info model.PreviewInfo
	err := b.do(ctx, http.MethodPost, "/v1/previews", spec, &info, 0)
	return info, err
}

// SetPreviewExpiry sets a preview's expiry ("" for none).
func (b *Backend) SetPreviewExpiry(ctx context.Context, preview, expire string) error {
	return b.do(ctx, http.MethodPost, previewPath(preview, "expiry"), server.PreviewExpiryRequest{Expire: expire}, nil, ReadTimeout)
}

// DiscardPreview takes a preview down; confirm must be its name.
func (b *Backend) DiscardPreview(ctx context.Context, preview, confirm string) error {
	return b.do(ctx, http.MethodPost, previewPath(preview, "discard"), server.PreviewDiscardRequest{Confirm: confirm}, nil, 0)
}

// CheckApp runs a new app's pre-check on the server.
func (b *Backend) CheckApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	var chk model.AppCheck
	err := b.do(ctx, http.MethodPost, "/v1/apps/check", spec, &chk, 0)
	return chk, err
}

// AddApp adds a config app. A refused check (409 with the check as the body)
// returns the check and an error wrapping model.ErrAppRefused.
func (b *Backend) AddApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	var chk model.AppCheck
	err := b.do(ctx, http.MethodPost, "/v1/apps", spec, &chk, 0)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusConflict {
		var refused model.AppCheck
		if json.Unmarshal(se.body, &refused) == nil && len(refused.Problems) > 0 {
			return refused, fmt.Errorf("%w: %s", model.ErrAppRefused, strings.Join(refused.Problems, "; "))
		}
	}
	return chk, err
}

// RemoveApp removes a config app; confirm must be its name.
func (b *Backend) RemoveApp(ctx context.Context, name, confirm string) error {
	return b.do(ctx, http.MethodDelete, "/v1/apps/"+url.PathEscape(name), model.RemoveAppRequest{Confirm: confirm}, nil, 0)
}

// SetApp changes a config app's autoSync and interval.
func (b *Backend) SetApp(ctx context.Context, name string, s model.AppSettings) error {
	return b.do(ctx, http.MethodPatch, "/v1/apps/"+url.PathEscape(name), s, nil, 0)
}

// SetSettings changes the server's own settings. A server from before them has
// no such endpoint and answers 404.
func (b *Backend) SetSettings(ctx context.Context, _ string, s model.Settings) error {
	err := b.do(ctx, http.MethodPatch, "/v1/settings", s, nil, 0)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusNotFound {
		return client.ErrOldDaemon
	}
	return err
}

// Credentials lists the server's git credentials.
func (b *Backend) Credentials(ctx context.Context) ([]model.Credential, error) {
	var out []model.Credential
	err := b.do(ctx, http.MethodGet, "/v1/credentials", nil, &out, ReadTimeout)
	return out, err
}

// CheckCredential checks a credential on the server.
func (b *Backend) CheckCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	var chk model.CredCheck
	err := b.do(ctx, http.MethodPost, "/v1/credentials/check", spec, &chk, 0)
	return chk, err
}

// SaveCredential saves a credential. A refused check (409 with the check as
// the body) returns the check and an error wrapping model.ErrCredRefused.
func (b *Backend) SaveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	var chk model.CredCheck
	err := b.do(ctx, http.MethodPost, "/v1/credentials", spec, &chk, 0)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusConflict {
		var refused model.CredCheck
		if json.Unmarshal(se.body, &refused) == nil && len(refused.Problems) > 0 {
			return refused, fmt.Errorf("%w: %s", model.ErrCredRefused, strings.Join(refused.Problems, "; "))
		}
	}
	return chk, err
}

// RemoveCredential removes a credential; confirm must be its host.
func (b *Backend) RemoveCredential(ctx context.Context, host, confirm string) error {
	return b.do(ctx, http.MethodDelete, "/v1/credentials/"+url.PathEscape(host), model.RemoveCredRequest{Confirm: confirm}, nil, 0)
}

func previewPath(preview, verb string) string {
	return "/v1/previews/" + url.PathEscape(preview) + "/" + verb
}
