package notify

import "testing"

// TestRenderUpdate: an update message is titled "Update available" in both
// modes, at priority 3, with the image in the body.
func TestRenderUpdate(t *testing.T) {
	for _, serious := range []bool{false, true} {
		m := render(Event{Kind: Update, App: "blog", Host: "demo", Summary: "svc web 1.27.1 → 1.27.3",
			Changes: []string{"nginx:1.27.1"}}, serious)
		if m.title != "Update available" || m.priority != "3" {
			t.Errorf("serious %v: title %q priority %q", serious, m.title, m.priority)
		}
		if want := "host: demo\napp: blog\nsvc web 1.27.1 → 1.27.3\nnginx:1.27.1"; m.body != want {
			t.Errorf("serious %v: body %q, want %q", serious, m.body, want)
		}
	}
}
