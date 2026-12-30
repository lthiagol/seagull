package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestEventRevisionJSON: the revision is written when known and omitted
// otherwise, and a history line written before the field still decodes.
func TestEventRevisionJSON(t *testing.T) {
	withRev, err := json.Marshal(Event{App: "web", Action: "sync", Revision: "13b390d0a1b2c3d4e5f60718293a4b5c6d7e8f90"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(withRev), `"revision":"13b390d0a1b2c3d4e5f60718293a4b5c6d7e8f90"`) {
		t.Errorf("marshal with revision = %s", withRev)
	}
	var back Event
	if err := json.Unmarshal(withRev, &back); err != nil || back.Revision != "13b390d0a1b2c3d4e5f60718293a4b5c6d7e8f90" {
		t.Errorf("round trip revision = %q, %v", back.Revision, err)
	}

	without, err := json.Marshal(Event{App: "web", Action: "check"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(without), "revision") {
		t.Errorf("marshal without revision = %s, want no revision key", without)
	}

	old := `{"time":"2026-12-01T10:00:00Z","app":"web","action":"sync","result":"Synced","summary":"applied 1 change(s)"}`
	var ev Event
	if err := json.Unmarshal([]byte(old), &ev); err != nil {
		t.Fatalf("old line: %v", err)
	}
	if ev.Revision != "" || ev.Summary != "applied 1 change(s)" {
		t.Errorf("old line decoded to %+v", ev)
	}
}

// TestTimesJSON: the wire form of the times of passes: the exact keys when known, none
// when not, so an older client or daemon sees nothing new, and what an older daemon
// sends decodes to "not known".
func TestTimesJSON(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	keys := func(v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ev := keys(Event{App: "web", TookMs: 14200, By: ByRequest})
	st := keys(AppStatus{App: "web", InFlight: true, InFlightSince: at, InFlightAction: "sync", LastDeploy: at})
	for got, wants := range map[string][]string{
		ev: {`"tookMs":14200`, `"by":"request"`},
		st: {`"inFlightSince":"2026-12-18T10:00:00Z"`, `"inFlightAction":"sync"`, `"lastDeploy":"2026-12-18T10:00:00Z"`},
	} {
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("no %s in %s", want, got)
			}
		}
	}
	for _, got := range []string{keys(Event{App: "web"}), keys(AppStatus{App: "web"})} {
		for _, key := range []string{"tookMs", `"by"`, "inFlight", "lastDeploy"} {
			if strings.Contains(got, key) {
				t.Errorf("%s in %s", key, got)
			}
		}
	}
	if got := keys(AppStatus{App: "web"}); !strings.Contains(got, `"lastSync":"0001-01-01T00:00:00Z"`) {
		t.Errorf("lastSync changed on the wire: %s", got)
	}
	var old AppStatus
	if err := json.Unmarshal([]byte(`{"app":"web","sync":"Synced","inFlight":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if !old.InFlight || !old.InFlightSince.IsZero() || old.InFlightAction != "" || !old.LastDeploy.IsZero() {
		t.Errorf("older daemon: %+v", old)
	}
}

// TestClashAndChangeFieldsJSON: the wire form of a clash's parts, the added keys, a
// create's image and a draft's secret env file: the exact keys when known, none when not.
// An older client reads the message and every key as before; what an older daemon sends
// decodes to "not known".
func TestClashAndChangeFieldsJSON(t *testing.T) {
	type oldClash struct {
		Kind     string `json:"kind"`
		Blocking bool   `json:"blocking"`
		Message  string `json:"message"`
	}
	type oldChange struct {
		Field string   `json:"field"`
		Old   string   `json:"old,omitempty"`
		New   string   `json:"new,omitempty"`
		Keys  []string `json:"keys,omitempty"`
	}
	type oldItem struct {
		Service, Container, Type, Reason string
		Changes                          []oldChange `json:"changes,omitempty"`
	}
	clash := DraftClash{Kind: "port", Blocking: true, Message: "port 1/tcp is taken", Subject: "port 1/tcp", UsedBy: "web", Fix: "move"}
	env := FieldChange{Field: "env", Keys: []string{"A", "B"}, Added: []string{"B"}}
	for _, c := range []struct {
		name       string
		v, old     any
		want       string
		back, keep any
	}{
		{"clash", clash, DraftClash{Kind: "port", Blocking: true, Message: "m"},
			`{"kind":"port","blocking":true,"message":"port 1/tcp is taken","subject":"port 1/tcp","usedBy":"web","fix":"move"}`,
			&oldClash{}, &oldClash{"port", true, "port 1/tcp is taken"}},
		{"change", env, FieldChange{Field: "env", Keys: []string{"A"}}, `{"field":"env","keys":["A","B"],"added":["B"]}`,
			&oldChange{}, &oldChange{Field: "env", Keys: []string{"A", "B"}}},
		{"item", DiffItem{Service: "db", Type: DiffCreate, Reason: "r", Image: "a:1"}, DiffItem{Service: "db", Type: DiffCreate},
			`{"Service":"db","Container":"","Type":"Create","Reason":"r","image":"a:1"}`, &oldItem{}, &oldItem{Service: "db", Type: "Create", Reason: "r"}},
	} {
		b, err := json.Marshal(c.v)
		if err != nil || string(b) != c.want {
			t.Errorf("%s: %s (%v), want %s", c.name, b, err, c.want)
		}
		if err := json.Unmarshal(b, c.back); err != nil || !reflect.DeepEqual(c.back, c.keep) {
			t.Errorf("%s: an older client reads %+v (%v), want %+v", c.name, c.back, err, c.keep)
		}
		b, _ = json.Marshal(c.old)
		for _, key := range []string{"subject", "usedBy", "fix", "added", "image"} {
			if strings.Contains(string(b), `"`+key+`"`) {
				t.Errorf("%s: %s in %s", c.name, key, b)
			}
		}
	}
	b, _ := json.Marshal(DraftInfo{Name: "d", SecretEnv: "~/d.env"})
	none, _ := json.Marshal(DraftInfo{Name: "d"})
	if !strings.Contains(string(b), `"secretEnv":"~/d.env"`) || strings.Contains(string(none), "secretEnv") {
		t.Errorf("draft: %s and %s", b, none)
	}
	var cl DraftClash
	var it DiffItem
	if err := json.Unmarshal([]byte(`{"kind":"port","blocking":true,"message":"m"}`), &cl); err != nil || cl != (DraftClash{Kind: "port", Blocking: true, Message: "m"}) {
		t.Errorf("older clash: %+v, %v", cl, err)
	}
	if err := json.Unmarshal([]byte(`{"Service":"a","Type":"Update","changes":[{"field":"env","keys":["A"]}]}`), &it); err != nil ||
		it.Image != "" || !reflect.DeepEqual(it.Changes, []FieldChange{{Field: "env", Keys: []string{"A"}}}) {
		t.Errorf("older item: %+v, %v", it, err)
	}
}
