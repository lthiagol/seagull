package sync

import (
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestReplaced(t *testing.T) {
	c := func(svc, id string) model.Container { return model.Container{Service: svc, ID: id} }
	old := []model.Container{c("kept", "1"), c("new", "2"), c("half", "3"), c("half", "4"), c("gone", "5")}
	cur := []model.Container{c("kept", "1"), c("new", "20"), c("half", "3"), c("half", "40"), c("first", "6")}
	for svc, want := range map[string]bool{"kept": false, "new": true, "half": false, "gone": false, "first": true} {
		if got := replaced(svc, old, cur); got != want {
			t.Errorf("replaced(%s) = %v, want %v", svc, got, want)
		}
	}
}
