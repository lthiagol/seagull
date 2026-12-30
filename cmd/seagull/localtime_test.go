package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// timesBackend is a server in UTC with one sealed draft and one preview.
type timesBackend struct{ *fake.Backend }

func (timesBackend) Snapshot(context.Context) (client.Snapshot, error) {
	at := time.Date(2026, 5, 2, 1, 0, 0, 0, time.UTC)
	return client.Snapshot{
		Drafts:   []model.DraftInfo{{Name: "web", LastSeal: at}},
		Previews: []model.PreviewInfo{{Name: "web-main", ExpiresAt: at}},
	}, nil
}

// TestLsTimesAreLocal: draft ls and preview ls show this machine's time
// (TestMain pins it three hours behind UTC).
func TestLsTimesAreLocal(t *testing.T) {
	sock := fakeSocket(t, timesBackend{&fake.Backend{}})

	drafts, _, err := draftCmd(t, sock, "", "ls")
	if err != nil {
		t.Fatal(err)
	}
	var previews bytes.Buffer
	if err := previewRun([]string{"ls", "-socket", sock}, &previews); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"draft ls": drafts, "preview ls": previews.String()} {
		if !strings.Contains(out, "2026-05-01 22:00") {
			t.Errorf("%s: want the local time 2026-05-01 22:00:\n%s", name, out)
		}
	}
}
