package sync

import (
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestDiffNoContainersYet: a service with no containers yet is a create whose
// reason says so; the check prints it as a state, not a failure.
func TestDiffNoContainersYet(t *testing.T) {
	proj := &model.ComposeProject{Services: map[string]model.Service{"api": {Image: "nginx"}}}
	d := Diff("hq", proj, nil, "/var/lib/seagull/repos/abc")
	if len(d.Items) != 1 || d.Items[0].Type != model.DiffCreate || d.Items[0].Service != "api" {
		t.Fatalf("items %+v, want one create of api", d.Items)
	}
	if got, want := d.Items[0].Reason, "no containers yet"; got != want {
		t.Errorf("reason %q, want %q", got, want)
	}
}
