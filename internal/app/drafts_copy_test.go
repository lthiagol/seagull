package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
)

const shopCompose = "name: shop\nservices:\n  web:\n    image: nginx:1.27\n    ports: [\"8080:80\"]\n"

// shopController is a controller with the app web in apps/web of a git repo,
// loaded once (its revision is known) on the mock host.
func shopController(t *testing.T, files map[string]string) (*Controller, context.Context) {
	t.Helper()
	return shopControllerSecret(t, files, "")
}

// shopControllerSecret is shopController with the app's secretEnv file.
func shopControllerSecret(t *testing.T, files map[string]string, secret string) (*Controller, context.Context) {
	t.Helper()
	repo := gitRepoTree(t, files)
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(t.TempDir(), "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps: []config.App{{Name: "web", Repo: repo, Ref: "main", Path: "apps/web/docker-compose.yml", Host: "mock",
			SecretEnv: secret}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "web", true); st == nil || st.Error != "" {
		t.Fatalf("first sync of web: %+v", st)
	}
	return c, ctx
}

// gitRepoTree is gitRepoFiles for paths with folders (name is slash-separated).
func gitRepoTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "."},
		{"add", "-A", "-f"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return "file://" + dir
}

// TestDraftFromAppCopiesFolder: the draft takes the app's folder at its
// revision (never .env, never files outside the folder), renames the
// project, records the revision, and lists the clash with the app it copies.
func TestDraftFromAppCopiesFolder(t *testing.T) {
	c, ctx := shopController(t, map[string]string{
		"apps/web/docker-compose.yml": shopCompose,
		"apps/web/.env":               "SECRET=1\n",
		"apps/web/nginx.conf":         "server {}\n",
		"apps/web/sub/extra.txt":      "more\n",
		"apps/other.txt":              "outside\n",
	})
	info, err := c.CreateDraft(ctx, model.DraftSpec{From: "web"})
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if info.Name != "web-draft" || info.Host != "mock" || info.Path != "docker-compose.yml" {
		t.Errorf("info = %+v", info)
	}
	if info.From == nil || info.From.App != "web" || info.From.Revision == "" {
		t.Errorf("from = %+v, want app web at its revision", info.From)
	}
	folder := c.draftFolder("web-draft")
	files, err := folder.List()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		if !f.Dir {
			got = append(got, f.Path)
		}
	}
	if strings.Join(got, ",") != "docker-compose.yml,nginx.conf,sub/extra.txt" {
		t.Errorf("files = %v", got)
	}
	f, err := c.DraftRead("web-draft", "docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.Content, "name: web-draft\n") {
		t.Errorf("compose name not rewritten: %q", f.Content)
	}
	if len(info.Clashes) != 1 || info.Clashes[0].Kind != "port" || !info.Clashes[0].Blocking {
		t.Errorf("clashes = %+v, want one blocking port clash with web", info.Clashes)
	}
	if e, _ := c.drafts.Get("web-draft"); e.SecretEnv != "" {
		t.Errorf("secretEnv = %q, want none by default", e.SecretEnv)
	}

	// The seal is blocked while the port is the app's; a new port seals.
	pv, err := c.SealPreview(ctx, "web-draft")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Token != "" || !strings.Contains(pv.Error, "clash") {
		t.Errorf("preview = %+v, want the seal blocked by the clash", pv)
	}
	writeDraft(t, c, "web-draft", "docker-compose.yml", strings.Replace(f.Content, "8080:80", "8081:80", 1))
	sealDraft(t, c, "web-draft", "port 8081")
	if _, ok := c.drafts.Get("web-draft"); !ok {
		t.Fatal("draft gone after seal")
	}
	if _, err := os.Stat(filepath.Join(folder.Root, ".env")); !os.IsNotExist(err) {
		t.Errorf(".env copied into the draft: %v", err)
	}
}

// TestDraftFromAppSecretIsReferenced: the app's secretEnv is referenced, never
// copied, and only when asked for.
func TestDraftFromAppSecretIsReferenced(t *testing.T) {
	c, ctx := shopController(t, map[string]string{"apps/web/docker-compose.yml": shopCompose})
	if _, err := c.CreateDraft(ctx, model.DraftSpec{From: "web", Name: "shop-b", Host: "mock", UseAppSecret: true}); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if e, ok := c.drafts.Get("shop-b"); !ok || e.SecretEnv != "" {
		t.Errorf("entry = %+v: the app has no secretEnv to reference", e)
	}
}

// TestDraftFromAppRefusals: an app never loaded has no revision to copy; a
// draft is not an app to copy; a starter does not go with from.
func TestDraftFromAppRefusals(t *testing.T) {
	c, ctx := shopController(t, map[string]string{"apps/web/docker-compose.yml": shopCompose})
	if _, err := c.CreateDraft(ctx, model.DraftSpec{From: "nope"}); !errors.Is(err, draft.ErrInvalid) {
		t.Errorf("unknown app: %v, want an input refusal", err)
	}
	if _, err := c.CreateDraft(ctx, model.DraftSpec{From: "web", Starter: "minimal"}); !errors.Is(err, draft.ErrInvalid) {
		t.Errorf("starter with from: %v, want an input refusal", err)
	}
	createDraft(t, c, "scratch")
	if _, err := c.CreateDraft(ctx, model.DraftSpec{From: "scratch"}); !errors.Is(err, draft.ErrInvalid) {
		t.Errorf("copy of a draft: %v, want an input refusal", err)
	}
	if _, ok := c.drafts.Get("web-draft"); ok {
		t.Error("a refused copy left a registry entry")
	}
}

// TestDraftFromAppRefusesUnrewritableName: a compose name in a form the copy
// cannot rewrite refuses the copy, and leaves no draft behind.
func TestDraftFromAppRefusesUnrewritableName(t *testing.T) {
	c, ctx := shopController(t, map[string]string{
		"apps/web/docker-compose.yml": "name: a#b\nservices:\n  web:\n    image: nginx:1.27\n",
	})
	_, err := c.CreateDraft(ctx, model.DraftSpec{From: "web"})
	if !errors.Is(err, draft.ErrInvalid) || !strings.Contains(err.Error(), "set name: web-draft by hand") {
		t.Fatalf("CreateDraft: %v, want an input refusal naming the fix", err)
	}
	if _, ok := c.drafts.Get("web-draft"); ok {
		t.Error("a refused copy left a registry entry")
	}
	if _, err := os.Stat(c.draftFolder("web-draft").Root); !os.IsNotExist(err) {
		t.Errorf("a refused copy left its folder: %v", err)
	}
}

// TestDraftFromAppRefusesNameKeyForms: a top-level name the copy cannot
// rewrite (a quoted key, name :, a byte order mark) refuses the copy, and
// leaves no draft behind.
func TestDraftFromAppRefusesNameKeyForms(t *testing.T) {
	body := "services:\n  web:\n    image: nginx:1.27\n"
	for form, head := range map[string]string{
		"quoted key":         "\"name\": shop\n",
		"space before colon": "name : shop\n",
		"byte order mark":    "\uFEFFname: shop\n",
	} {
		c, ctx := shopController(t, map[string]string{"apps/web/docker-compose.yml": head + body})
		_, err := c.CreateDraft(ctx, model.DraftSpec{From: "web"})
		if !errors.Is(err, draft.ErrInvalid) {
			t.Errorf("%s: CreateDraft: %v, want an input refusal", form, err)
		}
		if _, ok := c.drafts.Get("web-draft"); ok {
			t.Errorf("%s: a refused copy left a registry entry", form)
		}
		if _, err := os.Stat(c.draftFolder("web-draft").Root); !os.IsNotExist(err) {
			t.Errorf("%s: a refused copy left its folder: %v", form, err)
		}
	}
}

// TestDraftFromAppClashCheckNotRun: a copy whose clash check cannot run (its
// compose needs a variable the app's secret gives, and the copy is made
// without it) is kept, and the result says the check did not run instead of
// listing no clashes. With the app's secret the check runs.
func TestDraftFromAppClashCheckNotRun(t *testing.T) {
	env := filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(env, []byte("PORT=8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	compose := "name: shop\nservices:\n  web:\n    image: nginx:1.27\n    ports: [\"${PORT:?}:80\"]\n"
	c, ctx := shopControllerSecret(t, map[string]string{"apps/web/docker-compose.yml": compose}, env)

	info, err := c.CreateDraft(ctx, model.DraftSpec{From: "web", Name: "web-b", Host: "mock"})
	if err != nil {
		t.Fatalf("CreateDraft without the secret: %v", err)
	}
	if !strings.HasPrefix(info.ClashNote, "clash check not run: ") || len(info.Clashes) != 0 {
		t.Errorf("info = %+v, want the clash check reported as not run", info)
	}
	if _, ok := c.drafts.Get("web-b"); !ok {
		t.Error("the draft is not kept when its clash check did not run")
	}

	info, err = c.CreateDraft(ctx, model.DraftSpec{From: "web", Name: "web-c", Host: "mock", UseAppSecret: true})
	if err != nil {
		t.Fatalf("CreateDraft with the secret: %v", err)
	}
	if info.ClashNote != "" {
		t.Errorf("ClashNote = %q with the app's secret, want none", info.ClashNote)
	}
}

// TestDraftErrorsMaskSecretEnv: a secretEnv value that a compose error quotes
// is masked whole in the seal preview, also when another value is the start of it.
func TestDraftErrorsMaskSecretEnv(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("A=hunter2xyz\nP=hunter2xyzlonger\nQ='hunter2\"xyz'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ compose, want string }{
		"name": {"name: ${P}\nservices:\n  web:\n    image: nginx:1.27\n",
			`compose name "***": a draft deploys as its own project "web"; remove the name: key or set it to "web"`},
		"port":              {"services:\n  web:\n    image: nginx:1.27\n    ports: [\"${P}\"]\n", "***"},
		"port with a quote": {"services:\n  web:\n    image: nginx:1.27\n    ports: [\"${Q}\"]\n", `"***"`},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := draftController(t)
			ctx := context.Background()
			if _, err := c.CreateDraft(ctx, model.DraftSpec{Name: "web", Host: "mock", SecretEnv: secret}); err != nil {
				t.Fatal(err)
			}
			writeDraft(t, c, "web", "compose.yaml", tc.compose)
			// The old mask went in map order: one run could pass by chance.
			for range 20 {
				pv, err := c.SealPreview(ctx, "web")
				if err != nil || pv.Token != "" || !strings.Contains(pv.Error, tc.want) ||
					strings.Contains(pv.Error, "hunter2") || strings.Contains(pv.Error, "longer") {
					t.Fatalf("preview error = %q, %v; want %q in it and no secret", pv.Error, err, tc.want)
				}
			}
		})
	}
}

// TestDraftCreateNoteMasksSecretEnv: the note of a create whose compose file
// does not check masks the app's secretEnv values.
func TestDraftCreateNoteMasksSecretEnv(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("PORT=8080:80\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, ctx := shopControllerSecret(t, map[string]string{
		"apps/web/docker-compose.yml": "services:\n  web:\n    image: nginx:1.27\n    ports: [\"${PORT}\"]\n",
	}, secret)
	if err := os.WriteFile(secret, []byte("PORT=hunter2xyz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := c.CreateDraft(ctx, model.DraftSpec{From: "web", Name: "web-b", Host: "mock", UseAppSecret: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.ClashNote, "clash check not run: ") || !strings.Contains(info.ClashNote, "***") || strings.Contains(info.ClashNote, "hunter2") {
		t.Errorf("clash note = %q, want the value masked", info.ClashNote)
	}
}
