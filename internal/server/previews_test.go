package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/preview"
)

// TestPreviewEndpoints: create, expiry and discard over the API; discard
// needs the typed name, and an unknown preview is a 404.
func TestPreviewEndpoints(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, body := call(t, h, "POST", "/v1/previews", `{"app":"blog","branch":"feature/x","expire":"24h"}`); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	snap, _ := b.Snapshot(context.Background())
	if len(snap.Previews) != 1 || snap.Previews[0].Branch != "feature/x" {
		t.Fatalf("snapshot previews = %+v", snap.Previews)
	}
	if code, body := call(t, h, "POST", "/v1/previews/blog-feature-x/expiry", `{"expire":""}`); code != http.StatusNoContent {
		t.Fatalf("expiry: %d %s", code, body)
	}
	code, body := call(t, h, "POST", "/v1/previews/blog-feature-x/discard", `{"confirm":"nope"}`)
	if code != http.StatusInternalServerError && code != http.StatusBadRequest {
		t.Fatalf("discard with another confirm: %d %s", code, body)
	}
	if code, body := call(t, h, "POST", "/v1/previews/blog-feature-x/discard", `{"confirm":"blog-feature-x"}`); code != http.StatusNoContent {
		t.Fatalf("discard: %d %s", code, body)
	}
	if code, _ := call(t, h, "GET", "/v1/previews", ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET previews: %d, want 405", code)
	}
}

// TestPreviewUnknown: a preview the backend does not know is a 404.
func TestPreviewUnknown(t *testing.T) {
	b := newFake()
	b.Err = fmt.Errorf("%w %q", preview.ErrNoPreview, "ghost")
	h := Handler(b)
	code, body := call(t, h, "POST", "/v1/previews/ghost/expiry", `{"expire":"1h"}`)
	if code != http.StatusNotFound || !strings.Contains(errText(t, body), "unknown preview") {
		t.Fatalf("unknown preview: %d %s", code, body)
	}
}
