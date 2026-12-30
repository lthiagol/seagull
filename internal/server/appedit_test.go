package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestAppEditEndpoints: check answers 200 OK or not, add 201 or 409 with the
// check, remove 204 or 400 without the typed name.
func TestAppEditEndpoints(t *testing.T) {
	b := newFake()
	h := Handler(b)
	spec := `{"name":"api","repo":"file:///r","host":"h1"}`
	code, body := call(t, h, "POST", "/v1/apps/check", spec)
	var chk model.AppCheck
	if code != http.StatusOK || json.Unmarshal([]byte(body), &chk) != nil || !chk.OK {
		t.Fatalf("check: %d %s", code, body)
	}
	if code, body := call(t, h, "POST", "/v1/apps/check", `{`); code != http.StatusBadRequest {
		t.Fatalf("malformed check: %d %s", code, body)
	}
	if code, body := call(t, h, "POST", "/v1/apps", spec); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	if len(b.Apps) != 3 {
		t.Fatalf("apps after add: %+v", b.Apps)
	}
	if code, body := call(t, h, "DELETE", "/v1/apps/api", `{"confirm":"nope"}`); code != http.StatusBadRequest {
		t.Fatalf("remove with another confirm: %d %s", code, body)
	}
	if code, body := call(t, h, "DELETE", "/v1/apps/api", `{"confirm":"api"}`); code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", code, body)
	}
	if code, _ := call(t, h, "GET", "/v1/apps", ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET apps: %d, want 405", code)
	}
	// check is a path of its own, not the app "check".
	// DELETE is the remove route: an app may be called "check".
	if code, body := call(t, h, "DELETE", "/v1/apps/check", `{"confirm":"check"}`); code == http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /v1/apps/check: %d %s, want it routed to remove", code, body)
	}
	for _, m := range []string{"GET", "PUT"} {
		code, body := call(t, h, m, "/v1/apps/check", `{"confirm":"check"}`)
		if code != http.StatusMethodNotAllowed || !strings.Contains(errText(t, body), "not allowed on /v1/apps/check") {
			t.Fatalf("%s check: %d %s, want 405", m, code, body)
		}
	}

	b.AppCheck = &model.AppCheck{Problems: []string{"clash: port 8080"}}
	code, body = call(t, h, "POST", "/v1/apps/check", spec)
	if code != http.StatusOK || !strings.Contains(body, "port 8080") {
		t.Fatalf("refused check: %d %s", code, body)
	}
	code, body = call(t, h, "POST", "/v1/apps", spec)
	var refused model.AppCheck
	if code != http.StatusConflict || json.Unmarshal([]byte(body), &refused) != nil || refused.OK ||
		len(refused.Problems) != 1 || refused.Problems[0] != "clash: port 8080" {
		t.Fatalf("refused add: %d %s, want 409 with the check", code, body)
	}
	if strings.Contains(body, `"error"`) {
		t.Errorf("refused add: %s, want the check alone", body)
	}
}

// TestAppEditNoConfigFile: a seagull without a config file to edit is a 409.
func TestAppEditNoConfigFile(t *testing.T) {
	b := newFake()
	b.Err = model.ErrNoConfigFile
	code, body := call(t, Handler(b), "DELETE", "/v1/apps/blog", `{"confirm":"blog"}`)
	if code != http.StatusConflict || !strings.Contains(errText(t, body), "no config file") {
		t.Fatalf("remove: %d %s", code, body)
	}
}

// TestSetAppEndpoint: PATCH changes the settings sent (204), a bad body is 400,
// a refused change carries its reason, and the other methods on the app stay 405.
func TestSetAppEndpoint(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, body := call(t, h, "PATCH", "/v1/apps/blog", `{"autoSync":true,"interval":"30s"}`); code != http.StatusNoContent {
		t.Fatalf("patch: %d %s", code, body)
	}
	if got := strings.Join(b.AppCalls, ","); got != "set blog autosync=true interval=30s" {
		t.Errorf("calls = %q", got)
	}
	if code, body := call(t, h, "PATCH", "/v1/apps/blog", `{`); code != http.StatusBadRequest {
		t.Fatalf("malformed patch: %d %s", code, body)
	}
	b.Err = model.ErrNoConfigFile
	if code, body := call(t, h, "PATCH", "/v1/apps/blog", `{"autoSync":false}`); code != http.StatusConflict || !strings.Contains(errText(t, body), "no config file") {
		t.Fatalf("refused patch: %d %s", code, body)
	}
	b.Err = nil
	for _, m := range []string{"GET", "PUT"} {
		if code, body := call(t, h, m, "/v1/apps/blog", ""); code != http.StatusMethodNotAllowed {
			t.Fatalf("%s app: %d %s, want 405", m, code, body)
		}
	}
}

// TestSettingsEndpoint: PATCH /v1/settings is 204 and the snapshot shows the
// new interval; a bad body is 400, no config file 409, other methods 405.
func TestSettingsEndpoint(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, body := call(t, h, "PATCH", "/v1/settings", `{"interval":"15m"}`); code != http.StatusNoContent {
		t.Fatalf("patch: %d %s", code, body)
	}
	if got := strings.Join(b.AppCalls, ","); got != "settings  interval=15m" {
		t.Errorf("calls = %q", got)
	}
	if code, body := call(t, h, "GET", "/v1/snapshot", ""); code != http.StatusOK || !strings.Contains(body, `"gitInterval":"15m"`) {
		t.Errorf("snapshot: %d %s", code, body)
	}
	if code, body := call(t, h, "PATCH", "/v1/settings", `{`); code != http.StatusBadRequest {
		t.Fatalf("malformed patch: %d %s", code, body)
	}
	b.Err = model.ErrNoConfigFile
	if code, body := call(t, h, "PATCH", "/v1/settings", `{"interval":"1h"}`); code != http.StatusConflict || !strings.Contains(errText(t, body), "no config file") {
		t.Fatalf("refused patch: %d %s", code, body)
	}
	b.Err = nil
	for _, m := range []string{"GET", "PUT", "POST", "DELETE"} {
		if code, body := call(t, h, m, "/v1/settings", ""); code != http.StatusMethodNotAllowed {
			t.Fatalf("%s settings: %d %s, want 405", m, code, body)
		}
	}
}
