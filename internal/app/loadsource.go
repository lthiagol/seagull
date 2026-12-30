package app

import (
	"context"
	"errors"
	"log/slog"
	stdsync "sync"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// fetchLogSource logs clone/fetch failures (source.FetchError) for every
// Load caller (Lifecycle reads the existing checkout: LoadExisting).
type fetchLogSource struct {
	orc.Source
	log *slog.Logger
	// claim gives the app the compose project it loaded, or refuses when
	// another app or draft owns it (see claimProject). nil: no check.
	claim func(app model.App, project string) error
	// revs records the commit each app's last load read (the revision its
	// status and diff come from); the Compose tab reads that git object.
	mu   stdsync.Mutex
	revs map[string]string
}

func (s *fetchLogSource) revision(app string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revs[app]
}

// forget drops the revision an app's last load read, once the app is gone.
func (s *fetchLogSource) forget(app string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.revs, app)
}

func (s *fetchLogSource) Load(ctx context.Context, app model.App) (*model.ComposeProject, string, error) {
	proj, path, err := s.Source.Load(ctx, app)
	return s.loaded(ctx, app, proj, path, err)
}

// fetchedLoader is a source that can load an app from its last fetched commit
// (source.Git). fetched reports that it had to ask git after all.
type fetchedLoader interface {
	LoadFetched(ctx context.Context, app model.App) (proj *model.ComposeProject, path string, fetched bool, err error)
}

// LoadFetched is Load without the network; a source that cannot do that falls
// back to Load.
func (s *fetchLogSource) LoadFetched(ctx context.Context, app model.App) (*model.ComposeProject, string, bool, error) {
	fl, ok := s.Source.(fetchedLoader)
	if !ok {
		proj, path, err := s.Load(ctx, app)
		return proj, path, true, err
	}
	proj, path, fetched, err := fl.LoadFetched(ctx, app)
	proj, path, err = s.loaded(ctx, app, proj, path, err)
	return proj, path, fetched, err
}

// loaded ends a load: it logs a failed fetch, checks the project claim and
// notes the revision.
func (s *fetchLogSource) loaded(ctx context.Context, app model.App, proj *model.ComposeProject, path string, err error) (*model.ComposeProject, string, error) {
	var fe *source.FetchError
	if errors.As(err, &fe) {
		s.log.Error("git fetch failed", "app", app.Name, "repo", fe.Repo, "err", fe.Err)
	}
	if err == nil && s.claim != nil {
		if cerr := s.claim(app, model.ProjectOf(app, proj)); cerr != nil {
			return nil, "", cerr
		}
	}
	if err == nil {
		s.noteRevision(ctx, app)
	}
	return proj, path, err
}

// noteRevision stores the commit a load just read. Loads of one app are
// serialized (controller guard), so HEAD now is that commit.
func (s *fetchLogSource) noteRevision(ctx context.Context, app model.App) {
	g, ok := s.Source.(*source.Git)
	if !ok {
		return
	}
	if rev, rerr := g.Revision(ctx, app); rerr == nil {
		s.mu.Lock()
		if s.revs == nil {
			s.revs = map[string]string{}
		}
		s.revs[app.Name] = rev
		s.mu.Unlock()
	}
}

// passSource is the source of one pass. It fetches, or loads the last fetched
// commit, as the pass decided (see bookFetch), and records what happened.
type passSource struct {
	orc.Source
	fetch   bool // the pass is to fetch
	fetched bool // the load asked git, whether or not it answered
	failed  bool // the load failed
}

func (s *passSource) Load(ctx context.Context, app model.App) (proj *model.ComposeProject, path string, err error) {
	if fl, ok := s.Source.(fetchedLoader); ok && !s.fetch {
		proj, path, s.fetched, err = fl.LoadFetched(ctx, app)
	} else {
		s.fetched = true
		proj, path, err = s.Source.Load(ctx, app)
	}
	s.failed = err != nil
	return proj, path, err
}

// TrackedFiles hands the reconciler's question about bound folders to the git
// source; any other source has no answer (see orc.FolderTracker).
func (s *passSource) TrackedFiles(ctx context.Context, app model.App, folders []string) (map[string][]orc.TrackedFile, error) {
	return trackedFiles(ctx, s.Source, app, folders)
}

func (s *fetchLogSource) TrackedFiles(ctx context.Context, app model.App, folders []string) (map[string][]orc.TrackedFile, error) {
	return trackedFiles(ctx, s.Source, app, folders)
}

func trackedFiles(ctx context.Context, src orc.Source, app model.App, folders []string) (map[string][]orc.TrackedFile, error) {
	if ft, ok := src.(orc.FolderTracker); ok {
		return ft.TrackedFiles(ctx, app, folders)
	}
	return nil, nil
}

// existingLoader is a source that can read the app's current checkout
// without fetching (source.Git).
type existingLoader interface {
	LoadExisting(ctx context.Context, app model.App) (*model.ComposeProject, string, error)
}

// LoadExisting reads the desired state from the checkout already on disk
// (no fetch, no reset) for lifecycle actions; a source without checkouts
// falls back to Load. The project claim is checked as in Load.
func (s *fetchLogSource) LoadExisting(ctx context.Context, app model.App) (*model.ComposeProject, string, error) {
	el, ok := s.Source.(existingLoader)
	if !ok {
		return s.Load(ctx, app)
	}
	proj, path, err := el.LoadExisting(ctx, app)
	if err == nil && s.claim != nil {
		if cerr := s.claim(app, model.ProjectOf(app, proj)); cerr != nil {
			return nil, "", cerr
		}
	}
	// The fallback read the checkout as it is: its HEAD, not the last
	// fetched revision, is what this pass applied.
	if err == nil {
		s.noteRevision(ctx, app)
	}
	return proj, path, err
}

// revisionOf is the git revision the app's last load read ("" when unknown).
func (c *Controller) revisionOf(name string) string {
	if fs, ok := c.source.(*fetchLogSource); ok {
		return fs.revision(name)
	}
	return ""
}
