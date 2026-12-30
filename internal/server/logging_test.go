package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoggedOnly5xxAtInfo(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	h := Logged(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/boom":
			writeErr(w, http.StatusInternalServerError, "secret-free failure")
		case "/missing":
			writeErr(w, http.StatusNotFound, "nope")
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}), log)
	for _, p := range []string{"/ok", "/missing", "/boom"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p+"?token=x", nil))
	}
	out := strings.TrimSpace(buf.String())
	if strings.Count(out, "\n") != 0 || !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "path=/boom") || !strings.Contains(out, "status=500") {
		t.Fatalf("got %q", out)
	}
	if strings.Contains(out, "token") {
		t.Fatalf("query leaked: %q", out)
	}
	var _ http.Flusher = &statusWriter{}
}

// TestLoggedBuildsNoAttrsBelowLevel: with debug off, a request costs no more
// than the status wrapper (the attrs of its record are not built).
func TestLoggedBuildsNoAttrsBelowLevel(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest("GET", "/v1/snapshot?token=x", nil)
	rec := httptest.NewRecorder()
	bare := testing.AllocsPerRun(200, func() { ok.ServeHTTP(rec, req) })
	wrapped := Logged(ok, log)
	got := testing.AllocsPerRun(200, func() { wrapped.ServeHTTP(rec, req) })
	if extra := got - bare; extra > 1 {
		t.Fatalf("logging adds %v allocs per request with debug off, want <= 1 (the status wrapper)", extra)
	}
}
