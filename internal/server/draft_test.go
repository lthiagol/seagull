package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
)

func TestDraftCreateAndDetail(t *testing.T) {
	b := newFake()
	h := Handler(b)
	code, body := call(t, h, http.MethodPost, "/v1/drafts", `{"name":"web","host":"h1","starter":"minimal"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	var info model.DraftInfo
	if err := json.Unmarshal([]byte(body), &info); err != nil || info.Name != "web" {
		t.Fatalf("create body %q: %v", body, err)
	}
	code, body = call(t, h, http.MethodGet, "/v1/drafts/web", "")
	if code != http.StatusOK || !strings.Contains(body, `"pending"`) {
		t.Errorf("detail: %d %s", code, body)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts", `{"name":"web","host":"h1","x":`); code != http.StatusBadRequest {
		t.Errorf("bad JSON: %d", code)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts", strings.Repeat("a", MaxBody+1)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize create body: %d", code)
	}
}

func TestDraftFileEndpoints(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, body := call(t, h, http.MethodPut, "/v1/drafts/web/file", `{"path":"compose.yaml","content":"services: {}\n","version":""}`); code != http.StatusOK {
		t.Fatalf("put: %d %s", code, body)
	} else if !strings.Contains(body, `"version"`) {
		t.Errorf("put body = %s", body)
	}
	if code, body := call(t, h, http.MethodGet, "/v1/drafts/web/file?path=compose.yaml", ""); code != http.StatusOK || !strings.Contains(body, "services") {
		t.Errorf("get: %d %s", code, body)
	}
	if code, body := call(t, h, http.MethodGet, "/v1/drafts/web/file", ""); code != http.StatusBadRequest {
		t.Errorf("get without path: %d %s", code, body)
	}
	if code, _ := call(t, h, http.MethodDelete, "/v1/drafts/web/file?path=compose.yaml", ""); code != http.StatusNoContent {
		t.Errorf("delete: %d", code)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts/web/dirs", `{"path":"conf"}`); code != http.StatusNoContent {
		t.Errorf("mkdir: %d", code)
	}
}

func TestDraftWriteLimitIsOneMiBOfContent(t *testing.T) {
	b := newFake()
	h := Handler(b)
	// A full 1 MiB file, with characters JSON escapes, goes through.
	content := strings.Repeat("\"", draft.MaxFileSize)
	raw, _ := json.Marshal(map[string]string{"path": "big.yml", "content": content})
	if code, body := call(t, h, http.MethodPut, "/v1/drafts/web/file", string(raw)); code != http.StatusOK {
		t.Errorf("1 MiB write: %d %s", code, body)
	}
	over, _ := json.Marshal(map[string]string{"path": "big.yml", "content": strings.Repeat("a", DraftMaxBody)})
	if code, _ := call(t, h, http.MethodPut, "/v1/drafts/web/file", string(over)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("body over the cap: %d", code)
	}
}

func TestDraftErrorMapping(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
	}{
		"invalid":  {draft.Invalid("path %q: .. is not allowed", "../x"), http.StatusBadRequest},
		"conflict": {draft.ErrConflict, http.StatusConflict},
		"nodraft":  {fmt.Errorf("%w %q", draft.ErrNoDraft, "web"), http.StatusNotFound},
		"notfound": {draft.ErrNotFound, http.StatusNotFound},
		"other":    {fmt.Errorf("compose down: boom"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		b := newFake()
		b.Err = c.err
		code, body := call(t, Handler(b), http.MethodPut, "/v1/drafts/web/file", `{"path":"a.yml","content":"x","version":"v"}`)
		if code != c.code {
			t.Errorf("%s: code %d, want %d (%s)", name, code, c.code, body)
		}
		if got := errText(t, body); got != c.err.Error() {
			t.Errorf("%s: message %q, want %q", name, got, c.err.Error())
		}
	}
}

func TestDraftSealAndPreview(t *testing.T) {
	b := newFake()
	b.Preview = model.SealPreview{Token: "tok", Changes: []model.DraftChange{{Path: "compose.yaml", Kind: "added"}}}
	h := Handler(b)
	code, body := call(t, h, http.MethodGet, "/v1/drafts/web/seal-preview", "")
	if code != http.StatusOK || !strings.Contains(body, `"token":"tok"`) {
		t.Fatalf("preview: %d %s", code, body)
	}
	if code, body := call(t, h, http.MethodPost, "/v1/drafts/web/seal", `{"token":"tok","message":"first"}`); code != http.StatusOK {
		t.Errorf("seal: %d %s", code, body)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts/web/rollback", `{"seal":"abc"}`); code != http.StatusBadRequest {
		t.Errorf("rollback without the name as confirm: want 400, got %d", code)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts/web/rollback", `{"seal":"abc","confirm":"web"}`); code != http.StatusNoContent {
		t.Errorf("rollback: %d", code)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts/web/autosync", `{"on":true}`); code != http.StatusNoContent {
		t.Errorf("autosync: %d", code)
	}
	if code, _ := call(t, h, http.MethodGet, "/v1/drafts/web/autosync", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET autosync: want 405, got %d", code)
	}
	if code, _ := call(t, h, http.MethodPost, "/v1/drafts/web/discard", `{"confirm":"web"}`); code != http.StatusNoContent {
		t.Errorf("discard: %d", code)
	}
	if code, _ := call(t, h, http.MethodGet, "/v1/drafts/web/seal", ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET seal: want 405, got %d", code)
	}
}
