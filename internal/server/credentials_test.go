package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestCredentialEndpoints: list 200, check 200, save 201 or 409 with the
// check as the body, remove 204 or 400 without the typed host.
func TestCredentialEndpoints(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, body := call(t, h, "GET", "/v1/credentials", ""); code != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("empty list: %d %s", code, body)
	}
	spec := `{"host":"git.example","username":"bot","token":"tok_secret"}`
	code, body := call(t, h, "POST", "/v1/credentials/check", spec)
	var chk model.CredCheck
	if code != http.StatusOK || json.Unmarshal([]byte(body), &chk) != nil || !chk.OK {
		t.Fatalf("check: %d %s", code, body)
	}
	if code, body := call(t, h, "POST", "/v1/credentials", spec); code != http.StatusCreated {
		t.Fatalf("save: %d %s", code, body)
	}
	code, body = call(t, h, "GET", "/v1/credentials", "")
	var list []model.Credential
	if code != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list) != 1 || list[0].Host != "git.example" || list[0].Username != "bot" {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body := call(t, h, "DELETE", "/v1/credentials/git.example", `{"confirm":"nope"}`); code != http.StatusBadRequest {
		t.Fatalf("remove with another confirm: %d %s", code, body)
	}
	if code, body := call(t, h, "DELETE", "/v1/credentials/git.example", `{"confirm":"git.example"}`); code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", code, body)
	}
	for _, m := range []string{"GET", "PUT"} {
		if code, body := call(t, h, m, "/v1/credentials/check", "{}"); code != http.StatusMethodNotAllowed {
			t.Fatalf("%s check: %d %s, want 405", m, code, body)
		}
	}
	if code, _ := call(t, h, "PUT", "/v1/credentials", "{}"); code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT credentials: %d, want 405", code)
	}

	b.CredCheck = &model.CredCheck{TestedRepo: "https://git.example/o/r.git", Problems: []string{"authentication failed for git.example as bot"}}
	code, body = call(t, h, "POST", "/v1/credentials", spec)
	var refused model.CredCheck
	if code != http.StatusConflict || json.Unmarshal([]byte(body), &refused) != nil || refused.OK ||
		refused.TestedRepo != "https://git.example/o/r.git" || len(refused.Problems) != 1 {
		t.Fatalf("refused save: %d %s", code, body)
	}
	if strings.Contains(body, "tok_secret") {
		t.Errorf("the token is in a response: %s", body)
	}
	if strings.Contains(body, `"error"`) {
		t.Errorf("refused save: %s, want the check alone", body)
	}

	// A refusal that is no problem of the check (a token file in the way) keeps
	// its reason: the check alone would not tell it.
	b.CredCheck = &model.CredCheck{}
	code, body = call(t, h, "POST", "/v1/credentials", spec)
	if code != http.StatusConflict || !strings.Contains(errText(t, body), model.ErrCredRefused.Error()) {
		t.Errorf("save refused without a problem: %d %s, want 409 with the reason", code, body)
	}
}

// A request carrying a token logs no body, at any level.
func TestLoggedNoCredentialToken(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := Logged(Handler(newFake()), log)
	for _, p := range []string{"/v1/credentials", "/v1/credentials/check"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", p, strings.NewReader(`{"host":"git.example","username":"bot","token":"tok_Canary42"}`)))
	}
	if !strings.Contains(buf.String(), "path=/v1/credentials") {
		t.Fatalf("no request logged: %q", buf.String())
	}
	if strings.Contains(buf.String(), "tok_Canary42") {
		t.Fatalf("token logged: %q", buf.String())
	}
}
