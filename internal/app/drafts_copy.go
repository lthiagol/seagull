package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// A draft made from an app copies the app's folder (the compose file's
// directory) at the revision the app last loaded, from the git object store.
// Every .env* file is left out (the generated .env is never copied); the
// rest goes through the draft file rules. The copy's compose file gets the
// draft's name as its top-level name:, when it had one.

// fromCopy is what a draft takes from an app: the folder files, the compose
// file's name in the folder, and the secretEnv path it references.
type fromCopy struct {
	app     model.App
	rev     string
	files   []source.RepoFile
	compose string
	secret  string
}

// readAppFolder reads the app spec.From copies, at its deployed revision.
// Only a config app that is not a draft can be copied.
func (c *Controller) readAppFolder(ctx context.Context, spec model.DraftSpec) (*fromCopy, error) {
	c.mu.Lock()
	app, ok := c.appLocked(spec.From)
	isDraft := c.draftNames[spec.From]
	c.mu.Unlock()
	if !ok || isDraft {
		return nil, draft.Invalid("app %q: no such app to copy (drafts cannot be copied this way)", spec.From)
	}
	rev := c.revisionOf(app.Name)
	if rev == "" {
		return nil, draft.Invalid("app %s has no deployed revision yet: sync it first", app.Name)
	}
	all, err := c.git.FolderAt(ctx, app, rev)
	if err != nil {
		return nil, err
	}
	cp := &fromCopy{app: app, rev: rev, compose: path.Base(app.Path)}
	var raw []byte
	for _, f := range all {
		if draft.IsEnvPath(f.Path) {
			continue
		}
		cp.files = append(cp.files, f)
		if f.Path == cp.compose {
			raw = f.Data
		}
	}
	if raw == nil {
		return nil, draft.Invalid("app %s: compose file %s is not in its folder at %s", app.Name, cp.compose, shortHash(rev))
	}
	if spec.UseAppSecret {
		cp.secret = app.SecretEnv
	}
	return cp, nil
}

// composeOf is the copy's compose file as the draft gets it: its top-level
// name: is the draft's name. A name in a form that cannot be rewritten safely
// refuses the copy.
func (cp *fromCopy) composeOf(name string) ([]byte, error) {
	for _, f := range cp.files {
		if f.Path == cp.compose {
			data, err := orc.SetProjectName(f.Data, name)
			if err != nil {
				return nil, draft.Invalid("%s", err)
			}
			return data, nil
		}
	}
	return nil, draft.Invalid("app %s: compose file %s is not in the copy", cp.app.Name, cp.compose)
}

// draftProject parses the compose file of draft e from files (the folder as
// a seal reads it) with its secretEnv, and checks it deploys as the draft's
// own project. The secretEnv values are masked in its errors: the human and
// agents see them.
func (c *Controller) draftProject(e draft.Entry, files []draft.FileState) (*model.ComposeProject, error) {
	var raw []byte
	for _, f := range files {
		if f.Path == e.Path {
			raw = f.Content()
		}
	}
	if raw == nil {
		return nil, fmt.Errorf("%s not found: a draft needs its compose file", e.Path)
	}
	var envData []byte
	if e.SecretEnv != "" {
		var err error
		if envData, err = os.ReadFile(source.ExpandPath(e.SecretEnv)); err != nil {
			return nil, fmt.Errorf("read secretEnv: %w", err)
		}
	}
	secrets := c.secrets.of(model.App{Name: e.Name, SecretEnv: e.SecretEnv})
	proj, err := orc.ParseProject(raw, envData, e.Name)
	if err != nil {
		return nil, errors.New(scrubSecrets(err.Error(), secrets))
	}
	if proj.Name != e.Name {
		return nil, fmt.Errorf("compose name %q: a draft deploys as its own project %q; remove the name: key or set it to %q",
			scrubSecrets(proj.Name, secrets), e.Name, e.Name)
	}
	return proj, nil
}

// draftClashes is what draft e collides with on its host (see clashesOf).
func (c *Controller) draftClashes(ctx context.Context, e draft.Entry, proj *model.ComposeProject) ([]model.DraftClash, error) {
	return c.clashesOf(ctx, orc.Deploy{Name: e.Name, Host: e.Host, Project: proj})
}

// clashesOf is what subject collides with on its host (see sync.Clashes):
// every other app, draft and preview is compared, and the live containers of
// the projects on subject's host are read from the runtime, all within
// scanBound. Callers hold no lock: a host that hangs must not hold up others.
func (c *Controller) clashesOf(ctx context.Context, subject orc.Deploy) ([]model.DraftClash, error) {
	ctx, cancel := context.WithTimeout(ctx, c.scanBound())
	defer cancel()
	var others []orc.Deploy
	var live []model.Container
	observed := map[string]bool{}
	for _, a := range c.appList() {
		if a.Name == subject.Name {
			continue
		}
		var desired *model.ComposeProject
		if st, ok := c.Store.Get(a.Name); ok {
			desired = st.Desired
		}
		others = append(others, orc.Deploy{Name: a.Name, Host: a.Host, Project: desired, Override: a.Project})
		project := model.ProjectOf(a, desired)
		if a.Host != subject.Host || observed[project] {
			continue
		}
		observed[project] = true
		rt, ok := c.runtimeFor(a.Host)
		if !ok {
			return nil, errUnknownHost(a.Name, a.Host)
		}
		cs, err := rt.ListContainers(ctx, project)
		if err != nil {
			return nil, fmt.Errorf("observe host %s: %w", subject.Host, err)
		}
		live = append(live, cs...)
	}
	return orc.Clashes(subject, others, live), nil
}

// clashNotRun is the note a create result carries when its clash check could
// not run: the draft is kept, and nothing is said about its clashes.
func clashNotRun(err error) string {
	return "clash check not run: " + err.Error()
}

// blockingCount is the number of clashes in cl that block a seal.
func blockingCount(cl []model.DraftClash) int {
	n := 0
	for _, c := range cl {
		if c.Blocking {
			n++
		}
	}
	return n
}

// blockingClashes says that the blocking clashes of cl, each with its message,
// block what ("seal", "sync"). It is "" when none block.
func blockingClashes(cl []model.DraftClash, what string) string {
	var msgs []string
	for _, c := range cl {
		if c.Blocking {
			msgs = append(msgs, c.Message)
		}
	}
	if len(msgs) == 0 {
		return ""
	}
	return fmt.Sprintf("%d clash(es) block the %s: %s", len(msgs), what, strings.Join(msgs, "; "))
}
