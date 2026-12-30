// Package server serves a client.Backend as the seagull local API: HTTP/1.1 +
// JSON under /v1, over a unix socket only (no TCP listener: there is no auth
// layer, the socket's 0600 mode is the access control). `seagull serve` wraps
// client/local, so commands reach the controller through the same adapter
// (and Controller.Reconcile) as the in-process TUI.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
)

// MaxBody caps a POST body (they are tiny JSON objects).
const MaxBody = 4 << 10

// DraftMaxBody caps a draft file write: a file is at most 1 MiB, and JSON
// escaping can grow it several times over.
const DraftMaxBody = 8 << 20

// Heartbeat is the interval of the watch stream's keep-alive comment. A var
// so tests can shrink it.
var Heartbeat = 15 * time.Second

// Wire bodies shared with internal/client/remote.
type (
	// EventsResponse is GET /v1/events.
	EventsResponse struct {
		Events []model.Event `json:"events"`
		Total  int           `json:"total"`
	}
	// OrphansResponse is GET /v1/orphans.
	OrphansResponse struct {
		Orphans    []model.Orphan `json:"orphans"`
		Incomplete bool           `json:"incomplete"`
	}
	// LifecycleRequest is POST /v1/apps/{app}/lifecycle.
	LifecycleRequest struct {
		Action string `json:"action"`
	}
	// PausedRequest is POST /v1/apps/{app}/paused.
	PausedRequest struct {
		Paused bool `json:"paused"`
	}
	// ErrorResponse is every non-2xx body, but for a refused check (addApp,
	// saveCredential).
	ErrorResponse struct {
		Error string `json:"error"`
	}
	// DraftWriteRequest is PUT /v1/drafts/{name}/file. Version is the one the
	// client read ("" to create).
	DraftWriteRequest struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Version string `json:"version"`
	}
	// DraftWriteResponse is the new version of a written draft file.
	DraftWriteResponse struct {
		Version string `json:"version"`
	}
	// DraftPathRequest is a body naming one path of a draft (POST dirs).
	DraftPathRequest struct {
		Path string `json:"path"`
	}
	// DraftSealRequest is POST /v1/drafts/{name}/seal.
	DraftSealRequest struct {
		Token   string `json:"token"`
		Message string `json:"message"`
	}
	// DraftRollbackRequest is POST /v1/drafts/{name}/rollback: the seal to
	// restore, and the draft's name as confirm.
	DraftRollbackRequest struct {
		Seal    string `json:"seal"`
		Confirm string `json:"confirm"`
	}
	// DraftAutoSyncRequest is POST /v1/drafts/{name}/autosync.
	DraftAutoSyncRequest struct {
		On bool `json:"on"`
	}
	// DraftDiscardRequest is POST /v1/drafts/{name}/discard.
	DraftDiscardRequest struct {
		Confirm string `json:"confirm"`
	}
	// PreviewExpiryRequest is POST /v1/previews/{name}/expiry: "" for none.
	PreviewExpiryRequest struct {
		Expire string `json:"expire"`
	}
	// PreviewDiscardRequest is POST /v1/previews/{name}/discard.
	PreviewDiscardRequest struct {
		Confirm string `json:"confirm"`
	}
)

// LifecycleActions are the actions POST lifecycle accepts.
var LifecycleActions = []string{"stop", "start", "pause", "unpause", "restart"}

// Backend is what the API serves: a client.Backend that also knows its app names.
type Backend interface {
	client.Backend
	appNames
}

// appNames is the name check of the per-app endpoints.
type appNames interface {
	// HasApp reports whether an app called name is configured or has a status.
	// One that was just added is not in the snapshot's Apps until its first pass
	// ends. Cheaper than a Snapshot for a single name.
	HasApp(ctx context.Context, name string) (bool, error)
}

// Handler serves the /v1 API over b.
func Handler(b Backend) http.Handler {
	return detachMutations(newRoutes(&handler{b: b}).mux)
}

// route is one method and path the API serves.
type route struct{ method, path string }

// verbs are the methods a 405 is answered for on a path that cannot take a
// method-less pattern (see fallbacks).
var verbs = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}

// routes is the /v1 route table: each route is registered once, here, and the
// 405 answers are derived from the same list, so a new endpoint cannot miss
// its 405.
type routes struct {
	mux  *http.ServeMux
	list []route
}

func newRoutes(h *handler) *routes {
	rt := &routes{mux: http.NewServeMux()}
	rt.add("GET", "/v1/snapshot", h.snapshot)
	rt.add("GET", "/v1/events", h.events)
	rt.add("GET", "/v1/orphans", h.orphans)
	rt.add("GET", "/v1/inventory", h.inventory)
	rt.add("GET", "/v1/logs", h.logs)
	rt.add("GET", "/v1/watch", h.watch)
	rt.add("GET", "/v1/apps/{app}/compose", h.compose)
	rt.add("GET", "/v1/apps/{app}/containers/{name}/image", h.image)
	rt.add("GET", "/v1/hosts/{host}/containers/{id}/logs", h.hostContainerLogs)
	rt.add("GET", "/v1/hosts/{host}/containers/{id}/stats", h.hostContainerStats)
	rt.add("POST", "/v1/apps/{app}/sync", h.sync)
	rt.add("POST", "/v1/apps/{app}/refresh", h.refresh)
	rt.add("POST", "/v1/apps/{app}/lifecycle", h.lifecycle)
	rt.add("POST", "/v1/apps/{app}/paused", h.paused)
	rt.add("POST", "/v1/updates/check", h.checkUpdates)
	rt.add("POST", "/v1/apps/check", answerJSON(http.StatusOK, h.checkApp))
	rt.add("POST", "/v1/apps", h.addApp)
	rt.add("DELETE", "/v1/apps/{app}", noContent(h.removeApp))
	rt.add("PATCH", "/v1/apps/{app}", noContent(h.setApp))
	rt.add("PATCH", "/v1/settings", noContent(h.setSettings))
	rt.add("GET", "/v1/credentials", h.credentials)
	rt.add("POST", "/v1/credentials/check", answerJSON(http.StatusOK, h.checkCredential))
	rt.add("POST", "/v1/credentials", h.saveCredential)
	rt.add("DELETE", "/v1/credentials/{host}", noContent(h.removeCredential))
	rt.add("POST", "/v1/drafts", answerJSON(http.StatusCreated, h.createDraft))
	rt.add("GET", "/v1/drafts/{name}", h.draftDetail)
	rt.add("GET", "/v1/drafts/{name}/file", h.draftRead)
	rt.add("PUT", "/v1/drafts/{name}/file", h.draftWrite)
	rt.add("DELETE", "/v1/drafts/{name}/file", h.draftRemove)
	rt.add("POST", "/v1/drafts/{name}/dirs", noContent(h.draftMkdir))
	rt.add("GET", "/v1/drafts/{name}/seal-preview", h.sealPreview)
	rt.add("POST", "/v1/drafts/{name}/seal", answerJSON(http.StatusOK, h.draftSeal))
	rt.add("POST", "/v1/drafts/{name}/rollback", noContent(h.draftRollback))
	rt.add("POST", "/v1/drafts/{name}/discard", noContent(h.draftDiscard))
	rt.add("POST", "/v1/drafts/{name}/autosync", noContent(h.draftAutoSync))
	rt.add("POST", "/v1/drafts/{name}/publish", answerJSON(http.StatusOK, h.draftPublish))
	rt.add("POST", "/v1/previews", answerJSON(http.StatusCreated, h.createPreview))
	rt.add("POST", "/v1/previews/{name}/expiry", noContent(h.previewExpiry))
	rt.add("POST", "/v1/previews/{name}/discard", noContent(h.previewDiscard))
	rt.fallbacks()
	// Anything else answers 404, as a JSON error like the 405s.
	rt.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
	})
	return rt
}

// add registers one route.
func (rt *routes) add(method, path string, fn http.HandlerFunc) {
	rt.mux.HandleFunc(method+" "+path, fn)
	rt.list = append(rt.list, route{method, path})
}

// fallbacks answers 405 for a known path with any other method. A path
// that a method-less pattern can take gets one. A literal path that a
// wildcard route of another method also matches (DELETE /v1/apps/{app} takes
// an app named "check") cannot: the pattern would clash with that route. It
// gets a 405 per verb instead, except DELETE, which stays with the wildcard:
// removing an app or host named "check" must work.
func (rt *routes) fallbacks() {
	done := map[string]bool{}
	for _, r := range rt.list {
		if done[r.path] {
			continue
		}
		done[r.path] = true
		if !rt.blocked("", r.path) {
			rt.mux.HandleFunc(r.path, methodNotAllowed)
			continue
		}
		for _, m := range verbs {
			if rt.routed(m, r.path) || (m == "DELETE" && rt.blocked(m, r.path)) {
				continue
			}
			rt.mux.HandleFunc(m+" "+r.path, methodNotAllowed)
		}
	}
}

// routed reports whether method and path are a registered route.
func (rt *routes) routed(method, path string) bool {
	for _, r := range rt.list {
		if r.method == method && r.path == path {
			return true
		}
	}
	return false
}

// blocked reports whether a 405 for method ("" = any) on path would take
// requests that a registered route of a broader path serves: a route
// matching some of them that is not narrower than path.
func (rt *routes) blocked(method, path string) bool {
	for _, r := range rt.list {
		if method != "" && r.method != method {
			continue
		}
		if overlaps(r.path, path) && !narrower(r.path, path) {
			return true
		}
	}
	return false
}

// overlaps reports whether some request path matches both patterns.
func overlaps(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if !isWild(as[i]) && !isWild(bs[i]) && as[i] != bs[i] {
			return false
		}
	}
	return true
}

// narrower reports whether every request path matching a also matches b.
func narrower(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if !isWild(bs[i]) && (isWild(as[i]) || as[i] != bs[i]) {
			return false
		}
	}
	return true
}

// isWild is a {name} segment of a pattern.
func isWild(seg string) bool { return strings.HasPrefix(seg, "{") }

// methodNotAllowed is the answer for a known path with another method.
func methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusMethodNotAllowed, "method "+r.Method+" not allowed on "+r.URL.Path)
}

// serveCtxKey holds serve's lifetime context in each request's context
// (set by ServeOn).
type serveCtxKey struct{}

// detachMutations lets a mutating request (any method but GET/HEAD) outlive
// its client: a TUI quit or dropped ssh link must not kill a deploy mid-way.
// Such a request is cancelled only when serve shuts down. Without ServeOn's
// serve context (e.g. httptest) the request context is left as is.
func detachMutations(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveCtx, ok := r.Context().Value(serveCtxKey{}).(context.Context)
		if !ok || r.Method == http.MethodGet || r.Method == http.MethodHead {
			h.ServeHTTP(w, r)
			return
		}
		d, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		defer cancel()
		stop := context.AfterFunc(serveCtx, cancel)
		defer stop()
		h.ServeHTTP(w, r.WithContext(d))
	})
}

type handler struct {
	b Backend
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeTagged answers 200 with v as JSON and an ETag: a hash of tag's JSON.
// tag is v itself, or a copy with the fields that change on every read
// cleared, so an unchanged state still answers 304 (the request's If-None-Match
// names the tag) and the client keeps its value.
func writeTagged(w http.ResponseWriter, r *http.Request, v, tag any) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(tag); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	etag := `"` + hex.EncodeToString(h.Sum(nil)[:8]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, ErrorResponse{Error: msg})
}

// backendErr maps a backend failure: a cancelled request is 503, anything
// else 500 (the command ran and failed).
func backendErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		code = http.StatusServiceUnavailable
	}
	if errors.Is(err, model.ErrImageUnsupported) || errors.Is(err, model.ErrInventoryUnsupported) {
		code = http.StatusNotImplemented
	}
	if errors.Is(err, model.ErrUpdatesDisabled) {
		code = http.StatusConflict
	}
	if errors.Is(err, model.ErrUpdatesBackoff) {
		code = http.StatusTooManyRequests
	}
	if errors.Is(err, draft.ErrInvalid) || errors.Is(err, model.ErrBadContainer) {
		code = http.StatusBadRequest
	}
	if errors.Is(err, model.ErrNotRunning) {
		code = http.StatusConflict
	}
	if errors.Is(err, model.ErrAppRefused) || errors.Is(err, model.ErrCredRefused) || errors.Is(err, model.ErrNoConfigFile) {
		code = http.StatusConflict
	}
	if errors.Is(err, draft.ErrConflict) {
		code = http.StatusConflict
	}
	if errors.Is(err, draft.ErrNoDraft) || errors.Is(err, draft.ErrNotFound) || errors.Is(err, preview.ErrNoPreview) || errors.Is(err, model.ErrNoHost) || errors.Is(err, model.ErrNoContainer) {
		code = http.StatusNotFound
	}
	writeErr(w, code, err.Error())
}

func (h *handler) snapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := h.b.Snapshot(r.Context())
	if err != nil {
		backendErr(w, err)
		return
	}
	snap.API = client.APIVersion
	snap.Version = Version
	// At is this read's own clock: left out of the tag, or no read would match.
	tag := snap
	tag.At = time.Time{}
	writeTagged(w, r, snap, tag)
}

// Version is the seagull version the snapshot reports (set by the command
// that serves it; empty in tests).
var Version string

// intParam reads an optional integer query parameter (0 when absent).
func intParam(r *http.Request, name string) (int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("bad %s %q: want an integer", name, s)
	}
	return n, nil
}

func (h *handler) events(w http.ResponseWriter, r *http.Request) {
	q := client.EventQuery{App: r.URL.Query().Get("app"), Host: r.URL.Query().Get("host")}
	var err error
	if q.Limit, err = intParam(r, "limit"); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	evs, total, err := h.b.Events(r.Context(), q)
	if err != nil {
		backendErr(w, err)
		return
	}
	resp := EventsResponse{Events: evs, Total: total}
	writeTagged(w, r, resp, resp)
}

func (h *handler) orphans(w http.ResponseWriter, r *http.Request) {
	items, incomplete, err := h.b.Orphans(r.Context())
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, OrphansResponse{Orphans: items, Incomplete: incomplete})
}

// inventory answers one host's inventory: every container, image, volume and
// network on it, classified by owner (the backend never sends env or labels).
func (h *handler) inventory(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Query().Get("host")
	if host == "" {
		writeErr(w, http.StatusBadRequest, "missing host")
		return
	}
	inv, err := h.b.Inventory(r.Context(), host)
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// knownApp answers 404 (and false) when no app has that name.
func (h *handler) knownApp(w http.ResponseWriter, r *http.Request, app string) bool {
	if app == "" {
		writeErr(w, http.StatusBadRequest, "missing app")
		return false
	}
	ok, err := h.b.HasApp(r.Context(), app)
	if err != nil {
		backendErr(w, err)
		return false
	}
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("unknown app %q", app))
	}
	return ok
}

func (h *handler) logs(w http.ResponseWriter, r *http.Request) {
	app, ctr := r.URL.Query().Get("app"), r.URL.Query().Get("container")
	if ctr == "" {
		writeErr(w, http.StatusBadRequest, "missing container")
		return
	}
	tail, err := intParam(r, "tail")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.knownApp(w, r, app) {
		return
	}
	lines, err := h.b.Logs(r.Context(), app, ctr, tail)
	if err != nil {
		backendErr(w, err)
		return
	}
	if lines == nil {
		lines = []model.LogLine{}
	}
	writeJSON(w, http.StatusOK, lines)
}

// image answers the metadata of a container's image (redacted by the backend).
func (h *handler) image(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	if !h.knownApp(w, r, app) {
		return
	}
	info, err := h.b.Image(r.Context(), app, r.PathValue("name"))
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// hostContainerLogs answers the newest log lines of one container of a host,
// whatever project it belongs to (tail as /v1/logs reads it).
func (h *handler) hostContainerLogs(w http.ResponseWriter, r *http.Request) {
	tail, err := intParam(r, "tail")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	lines, err := h.b.HostContainerLogs(r.Context(), r.PathValue("host"), r.PathValue("id"), tail)
	if err != nil {
		backendErr(w, err)
		return
	}
	if lines == nil {
		lines = []model.LogLine{}
	}
	writeJSON(w, http.StatusOK, lines)
}

// hostContainerStats answers one CPU and memory sample of a running container
// of a host, whatever project it belongs to.
func (h *handler) hostContainerStats(w http.ResponseWriter, r *http.Request) {
	st, err := h.b.HostContainerStats(r.Context(), r.PathValue("host"), r.PathValue("id"))
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// compose answers the app's compose file view (the .env is never served).
func (h *handler) compose(w http.ResponseWriter, r *http.Request) {
	app := r.PathValue("app")
	if !h.knownApp(w, r, app) {
		return
	}
	v, err := h.b.Compose(r.Context(), app)
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// command runs one app command and answers 204, or the error.
func (h *handler) command(w http.ResponseWriter, r *http.Request, run func(ctx context.Context, app string) error) {
	app := r.PathValue("app")
	if !h.knownApp(w, r, app) {
		return
	}
	if err := run(r.Context(), app); err != nil {
		backendErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// decode reads a size-limited JSON body into v, answering 413 or 400.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeLimit(w, r, v, MaxBody)
}

// decodeLimit is decode with its own size cap.
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("body over %d bytes", limit))
		} else {
			writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		}
		return false
	}
	if err := json.Unmarshal(data, v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad JSON body: "+err.Error())
		return false
	}
	return true
}

// noContent is the endpoint of a command: it decodes the body, runs fn and
// answers 204, or the error.
func noContent[T any](fn func(*http.Request, T) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req T
		if !decode(w, r, &req) {
			return
		}
		if err := fn(r, req); err != nil {
			backendErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// answerJSON is noContent for a call with a result: it answers code with it.
func answerJSON[T, R any](code int, fn func(*http.Request, T) (R, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req T
		if !decode(w, r, &req) {
			return
		}
		res, err := fn(r, req)
		if err != nil {
			backendErr(w, err)
			return
		}
		writeJSON(w, code, res)
	}
}

// drain reads (and size-limits) a body the endpoint ignores.
func drain(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("body over %d bytes", MaxBody))
		return false
	}
	return true
}

func (h *handler) sync(w http.ResponseWriter, r *http.Request) {
	if drain(w, r) {
		h.command(w, r, h.b.Sync)
	}
}

func (h *handler) refresh(w http.ResponseWriter, r *http.Request) {
	if drain(w, r) {
		h.command(w, r, h.b.Refresh)
	}
}

func (h *handler) lifecycle(w http.ResponseWriter, r *http.Request) {
	var req LifecycleRequest
	if !decode(w, r, &req) {
		return
	}
	if !slices.Contains(LifecycleActions, req.Action) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unknown lifecycle action %q", req.Action))
		return
	}
	h.command(w, r, func(ctx context.Context, app string) error { return h.b.Lifecycle(ctx, app, req.Action) })
}

// checkUpdates runs an image update check now and answers 204, or 409 when
// the updates block is off.
func (h *handler) checkUpdates(w http.ResponseWriter, r *http.Request) {
	if !drain(w, r) {
		return
	}
	if err := h.b.CheckUpdates(r.Context()); err != nil {
		backendErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) paused(w http.ResponseWriter, r *http.Request) {
	var req PausedRequest
	if !decode(w, r, &req) {
		return
	}
	h.command(w, r, func(ctx context.Context, app string) error { return h.b.SetPaused(ctx, app, req.Paused) })
}

// watch streams Server-Sent Events: one `change` event per coalesced change
// and a heartbeat comment every Heartbeat, until the client goes away.
func (h *handler) watch(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	changes, err := h.b.Watch(r.Context())
	if err != nil {
		backendErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ": connected\n\n")
	fl.Flush()
	beat := time.NewTicker(Heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-changes:
			if !ok {
				return
			}
			if _, err := io.WriteString(w, "event: change\ndata: {}\n\n"); err != nil {
				return
			}
		case <-beat.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return
			}
		}
		fl.Flush()
	}
}

// createDraft makes a draft from a spec (201 with the draft).
func (h *handler) createDraft(r *http.Request, spec model.DraftSpec) (model.DraftInfo, error) {
	return h.b.CreateDraft(r.Context(), spec)
}

// draftDetail answers a draft's files, seals and pending changes.
func (h *handler) draftDetail(w http.ResponseWriter, r *http.Request) {
	det, err := h.b.DraftDetail(r.Context(), r.PathValue("name"))
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, det)
}

// draftPathParam is the required path query parameter of a draft file call.
func draftPathParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	p := r.URL.Query().Get("path")
	if p == "" {
		writeErr(w, http.StatusBadRequest, "missing path")
		return "", false
	}
	return p, true
}

// draftRead answers one file of a draft, with its version.
func (h *handler) draftRead(w http.ResponseWriter, r *http.Request) {
	p, ok := draftPathParam(w, r)
	if !ok {
		return
	}
	f, err := h.b.DraftRead(r.Context(), r.PathValue("name"), p)
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// draftWrite replaces a file of a draft and answers its new version.
func (h *handler) draftWrite(w http.ResponseWriter, r *http.Request) {
	var req DraftWriteRequest
	if !decodeLimit(w, r, &req, DraftMaxBody) {
		return
	}
	ver, err := h.b.DraftWrite(r.Context(), r.PathValue("name"), req.Path, req.Content, req.Version)
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, DraftWriteResponse{Version: ver})
}

// draftRemove deletes a file or an empty folder of a draft.
func (h *handler) draftRemove(w http.ResponseWriter, r *http.Request) {
	p, ok := draftPathParam(w, r)
	if !ok {
		return
	}
	if err := h.b.DraftRemove(r.Context(), r.PathValue("name"), p); err != nil {
		backendErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// draftMkdir creates a folder in a draft.
func (h *handler) draftMkdir(r *http.Request, req DraftPathRequest) error {
	return h.b.DraftMkdir(r.Context(), r.PathValue("name"), req.Path)
}

// sealPreview answers the first step of a seal.
func (h *handler) sealPreview(w http.ResponseWriter, r *http.Request) {
	pv, err := h.b.SealPreview(r.Context(), r.PathValue("name"))
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

// draftSeal commits a seal named by its preview token.
func (h *handler) draftSeal(r *http.Request, req DraftSealRequest) (model.DraftSeal, error) {
	return h.b.SealDraft(r.Context(), r.PathValue("name"), req.Token, req.Message)
}

// draftAutoSync turns a draft's autoSync on or off.
func (h *handler) draftAutoSync(r *http.Request, req DraftAutoSyncRequest) error {
	return h.b.SetDraftAutoSync(r.Context(), r.PathValue("name"), req.On)
}

// draftRollback restores a draft's folder to a seal; the body's confirm must
// name the draft (the restore overwrites unsealed edits).
func (h *handler) draftRollback(r *http.Request, req DraftRollbackRequest) error {
	return h.b.RollbackDraft(r.Context(), r.PathValue("name"), req.Seal, req.Confirm)
}

// draftPublish pushes a draft's sealed history to a repo; the body's confirm
// must name the draft. It answers the result, with the apps: entry to paste.
func (h *handler) draftPublish(r *http.Request, spec model.PublishSpec) (model.PublishResult, error) {
	return h.b.PublishDraft(r.Context(), r.PathValue("name"), spec)
}

// createPreview makes a branch preview from a spec (201 with the preview).
func (h *handler) createPreview(r *http.Request, spec model.PreviewSpec) (model.PreviewInfo, error) {
	return h.b.CreatePreview(r.Context(), spec)
}

// previewExpiry sets a preview's expiry ("" for none).
func (h *handler) previewExpiry(r *http.Request, req PreviewExpiryRequest) error {
	return h.b.SetPreviewExpiry(r.Context(), r.PathValue("name"), req.Expire)
}

// previewDiscard takes a preview down; the body's confirm must name it.
func (h *handler) previewDiscard(r *http.Request, req PreviewDiscardRequest) error {
	return h.b.DiscardPreview(r.Context(), r.PathValue("name"), req.Confirm)
}

// draftDiscard removes a draft; the body's confirm must name it.
func (h *handler) draftDiscard(r *http.Request, req DraftDiscardRequest) error {
	return h.b.DiscardDraft(r.Context(), r.PathValue("name"), req.Confirm)
}

// checkApp runs a new app's pre-check: 200 with the result, OK or not.
func (h *handler) checkApp(r *http.Request, spec model.AppSpec) (model.AppCheck, error) {
	return h.b.CheckApp(r.Context(), spec)
}

// addApp adds a config app: 201 with its check. A refused check is 409 with
// the check itself as the body, so a client can show every problem.
func (h *handler) addApp(w http.ResponseWriter, r *http.Request) {
	var spec model.AppSpec
	if !decode(w, r, &spec) {
		return
	}
	chk, err := h.b.AddApp(r.Context(), spec)
	if errors.Is(err, model.ErrAppRefused) && len(chk.Problems) > 0 {
		writeJSON(w, http.StatusConflict, chk)
		return
	}
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, chk)
}

// removeApp removes a config app; the body's confirm must name it. Its
// containers keep running.
func (h *handler) removeApp(r *http.Request, req model.RemoveAppRequest) error {
	return h.b.RemoveApp(r.Context(), r.PathValue("app"), req.Confirm)
}

// setApp changes a config app's autoSync and interval: 204. A refused change
// is 400 (a bad value) or 409 (no config file to edit), with the reason.
func (h *handler) setApp(r *http.Request, s model.AppSettings) error {
	return h.b.SetApp(r.Context(), r.PathValue("app"), s)
}

// setSettings changes the daemon's own settings: 204. Refused as setApp is.
func (h *handler) setSettings(r *http.Request, s model.Settings) error {
	return h.b.SetSettings(r.Context(), "", s)
}

// credentials lists the git credentials (never a token).
func (h *handler) credentials(w http.ResponseWriter, r *http.Request) {
	creds, err := h.b.Credentials(r.Context())
	if err != nil {
		backendErr(w, err)
		return
	}
	if creds == nil {
		creds = []model.Credential{}
	}
	writeJSON(w, http.StatusOK, creds)
}

// checkCredential checks a credential: 200 with the result, OK or not.
func (h *handler) checkCredential(r *http.Request, spec model.CredSpec) (model.CredCheck, error) {
	return h.b.CheckCredential(r.Context(), spec)
}

// saveCredential saves a credential: 201 with its check. A refused check is
// 409 with the check itself as the body, so a client can show its problems; one
// for another reason (a token file in the way) is an error like any other.
func (h *handler) saveCredential(w http.ResponseWriter, r *http.Request) {
	var spec model.CredSpec
	if !decode(w, r, &spec) {
		return
	}
	chk, err := h.b.SaveCredential(r.Context(), spec)
	if errors.Is(err, model.ErrCredRefused) && len(chk.Problems) > 0 {
		writeJSON(w, http.StatusConflict, chk)
		return
	}
	if err != nil {
		backendErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, chk)
}

// removeCredential removes a credential; the body's confirm must be the host.
func (h *handler) removeCredential(r *http.Request, req model.RemoveCredRequest) error {
	return h.b.RemoveCredential(r.Context(), r.PathValue("host"), req.Confirm)
}
