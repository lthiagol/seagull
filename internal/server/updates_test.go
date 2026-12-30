package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestUpdateCheckEndpoint: POST runs a check (204), a disabled block answers
// 409, and the route is POST only.
func TestUpdateCheckEndpoint(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, body := call(t, h, "POST", "/v1/updates/check", ""); code != http.StatusNoContent {
		t.Fatalf("POST = %d %s, want 204", code, body)
	}
	if b.UpdateChecks != 1 {
		t.Errorf("checks = %d, want 1", b.UpdateChecks)
	}

	b.Err = model.ErrUpdatesDisabled
	code, body := call(t, h, "POST", "/v1/updates/check", "")
	if code != http.StatusConflict || !strings.Contains(errText(t, body), "disabled") {
		t.Errorf("disabled POST = %d %s, want 409 with the reason", code, body)
	}
	b.Err = model.ErrUpdatesBackoff
	code, body = call(t, h, "POST", "/v1/updates/check", "")
	if code != http.StatusTooManyRequests || !strings.Contains(errText(t, body), "rate limited") {
		t.Errorf("back-off POST = %d %s, want 429 with the reason", code, body)
	}
	b.Err = nil

	if code, _ := call(t, h, "GET", "/v1/updates/check", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d, want 405", code)
	}
}

// TestSnapshotCarriesUpdates: the snapshot route serves each app's updates.
func TestSnapshotCarriesUpdates(t *testing.T) {
	b := newFake()
	b.Apps[0].Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27.1", Kind: "tag",
		Current: "1.27.1", Latest: "1.27.3"}}
	code, body := call(t, Handler(b), "GET", "/v1/snapshot", "")
	if code != http.StatusOK {
		t.Fatalf("snapshot = %d", code)
	}
	for _, want := range []string{`"updates":[{"service":"web"`, `"latest":"1.27.3"`} {
		if !strings.Contains(body, want) {
			t.Errorf("snapshot lacks %s: %s", want, body)
		}
	}
}
