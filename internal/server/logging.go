package server

import (
	"log/slog"
	"net/http"
	"time"
)

// Logged wraps h: 5xx responses are logged at error level, every request at
// debug (no access log at info). Bodies and query values are never logged.
func Logged(h http.Handler, log *slog.Logger) http.Handler {
	if log == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		h.ServeHTTP(sw, r)
		// The attrs are built only when a record will be written: a request
		// at debug with debug off must not cost an allocation per field.
		if sw.code >= 500 {
			log.Error("request failed", requestAttrs(r, sw.code, start)...)
		} else if log.Enabled(r.Context(), slog.LevelDebug) {
			log.Debug("request", requestAttrs(r, sw.code, start)...)
		}
	})
}

// requestAttrs are the fields of one request's log record (no query, no body).
func requestAttrs(r *http.Request, code int, start time.Time) []any {
	return []any{"method", r.Method, "path", r.URL.Path, "status", code, "dur", time.Since(start)}
}

type statusWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.code, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

// Flush keeps the watch stream (SSE) working through the wrapper.
func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
