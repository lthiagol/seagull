package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// relaySays is what a login to the ssh image ends in when no seagull runs.
const relaySays = "no socket at /run/seagull/seagull.sock: is the seagull container running?"

// fakeDocker puts a docker in a PATH of its own that logs its arguments and
// answers as the images do, and a sleep that takes no time.
func fakeDocker(t *testing.T, version, login string) (env []string, log func() string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"docker": `echo "$*" >>"$DOCKER_LOG"
case "$*" in
*" -version") echo "$FAKE_VERSION" ;;
*" cat /tmp/key.pub") echo "ssh-ed25519 AAAA made-here" ;;
*" ssh -n "*) echo "$FAKE_LOGIN" >&2; exit 1 ;;
*" socat -V") [ -z "$FAKE_NO_SOCAT" ] ;;
esac`,
		"sleep": "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "log")
	// A make above this test passes its variables on in MAKEFLAGS.
	env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DOCKER_LOG="+file, "MAKEFLAGS=", "MFLAGS=",
		"FAKE_VERSION="+version, "FAKE_LOGIN="+login, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	return env, func() string {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
}

func imageCheck(t *testing.T, version, login string) (out, log string, err error) {
	t.Helper()
	env, read := fakeDocker(t, version, login)
	c := exec.Command("sh", "image-check.sh", "gull:v1.2.3", "gull-ssh:latest", "v1.2.3")
	c.Env = env
	data, err := c.CombinedOutput()
	return string(data), read(), err
}

// TestImageCheckStartsBoth: seagull, git and compose run in one image, the
// login goes to the other with the key made there, and both containers go.
func TestImageCheckStartsBoth(t *testing.T) {
	out, log, err := imageCheck(t, "seagull v1.2.3", relaySays)
	if err != nil || !strings.HasSuffix(out, "ssh login: ok\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{
		"run --rm gull:v1.2.3 -version\n",
		"run --rm --entrypoint git gull:v1.2.3 --version\n",
		"run --rm --entrypoint docker gull:v1.2.3 compose version\n",
		"SSH_PUBLIC_KEY=ssh-ed25519 AAAA made-here ",
		"-ssh socat -V\n",
		" gull-ssh:latest\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("docker was not run with %q:\n%s", want, log)
		}
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "rm -f -v ") || !strings.Contains(last, "-ssh ") || !strings.HasSuffix(last, "-client") {
		t.Errorf("last docker command %q, want the removal of both containers", last)
	}
}

// TestImageCheckRunsSocat: a login never gets as far as the relay's socat.
func TestImageCheckRunsSocat(t *testing.T) {
	t.Setenv("FAKE_NO_SOCAT", "1")
	out, _, err := imageCheck(t, "seagull v1.2.3", relaySays)
	if err == nil || !strings.HasSuffix(out, "image-check: socat does not run in gull-ssh:latest\n") {
		t.Errorf("%v, want a failure that names socat:\n%s", err, out)
	}
}

func TestImageCheckFails(t *testing.T) {
	for name, tc := range map[string]struct{ version, login, want string }{
		"another version": {"seagull dev", relaySays, "image-check: gull:v1.2.3 is not version v1.2.3\n"},
		"login refused":   {"seagull v1.2.3", "Permission denied (publickey).", "Permission denied (publickey).\nimage-check: no ssh login to gull-ssh:latest\n"},
	} {
		t.Run(name, func(t *testing.T) {
			out, _, err := imageCheck(t, tc.version, tc.login)
			if err == nil || !strings.HasSuffix(out, tc.want) {
				t.Errorf("%v, want a failure that ends in %q:\n%s", err, tc.want, out)
			}
		})
	}
}

// TestLatestIsTheHighestStable: only the highest stable version moves :latest,
// and a build that does not publish asks origin nothing.
func TestLatestIsTheHighestStable(t *testing.T) {
	for _, bin := range []string{"git", "make"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(err)
		}
	}
	makefile, err := filepath.Abs("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	env, _ := fakeDocker(t, "", "")
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir, c.Env = dir, env
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("-c", "user.name=Dev", "-c", "user.email=dev@example.com", "commit", "-q", "--allow-empty", "-m", "one")
	for _, tag := range []string{"v0.9.0", "v0.16.1", "v0.17.0", "v0.18.0-rc1"} {
		run("-c", "user.name=Dev", "-c", "user.email=dev@example.com", "tag", "-a", tag, "-m", tag)
	}
	build := func(vars ...string) (string, error) {
		env, log := fakeDocker(t, "", "")
		c := exec.Command("make", append([]string{"-f", makefile, "image-multi", "IMAGE=reg/gull"}, vars...)...)
		c.Dir, c.Env = dir, env
		if out, err := c.CombinedOutput(); err != nil {
			return string(out), err
		}
		return log(), nil
	}

	if log, err := build("VERSION=v0.17.0"); err != nil || strings.Contains(log, "--push") {
		t.Errorf("a build with no origin and no PUSH: %v\n%s", err, log)
	}
	if out, err := build("VERSION=v0.17.0", "PUSH=1"); err == nil {
		t.Errorf("published without knowing the other versions:\n%s", out)
	}
	run("remote", "add", "origin", dir)
	for version, latest := range map[string]bool{"v0.17.0": true, "v0.16.1": false, "v0.9.0": false, "v0.18.0-rc1": false} {
		log, err := build("VERSION="+version, "PUSH=1")
		if err != nil {
			t.Fatalf("%s: %v\n%s", version, err, log)
		}
		for _, image := range []string{"reg/gull", "reg/gull-ssh"} {
			if !strings.Contains(log, "-t "+image+":"+version+" ") {
				t.Errorf("%s: %s not tagged with it:\n%s", version, image, log)
			}
			if got := strings.Contains(log, "-t "+image+":latest "); got != latest {
				t.Errorf("%s: %s:latest moved = %v, want %v:\n%s", version, image, got, latest, log)
			}
		}
		if strings.Count(log, "--push") != 2 {
			t.Errorf("%s: want both images pushed:\n%s", version, log)
		}
	}
}

// TestReleaseWaitsForTheChecks: both release workflows start the images in the job that every
// job that publishes waits for. The private one runs the quick tests there too, and the long
// ones when it is started by hand.
func TestReleaseWaitsForTheChecks(t *testing.T) {
	for _, path := range []string{"../.gitea/workflows/release.yml", "../.github/workflows/release.yml"} {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) && strings.Contains(path, ".gitea") {
			continue // not in the public repo
		}
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Jobs map[string]struct {
				Needs string
				Steps []struct{ If, Run string }
			}
		}
		if err := yaml.Unmarshal(data, &wf); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		// step is the place of the first step of job that runs cmd under the condition, -1 for none.
		step := func(job, cmd, cond string) int {
			return slices.IndexFunc(wf.Jobs[job].Steps, func(s struct{ If, Run string }) bool {
				return s.If == cond && strings.HasPrefix(s.Run, cmd+" ")
			})
		}
		checks := map[string]string{"make image-check": ""}
		if strings.Contains(path, ".gitea") {
			checks["make ci"] = ""
			checks["make test-race"] = "github.event_name == 'workflow_dispatch'"
			checks["make docker-suite"] = "github.event_name == 'workflow_dispatch'"
		}
		for cmd, cond := range checks {
			if step("tests", cmd, cond) < 0 {
				t.Errorf("%s: the tests job does not run %s (if: %q)", path, cmd, cond)
			}
		}
		for _, job := range []string{"image", "binaries"} {
			if wf.Jobs[job].Needs != "tests" {
				t.Errorf("%s: %s does not wait for the tests", path, job)
			}
		}
	}
}
