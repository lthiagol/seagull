package scenarios

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/docker"
)

// The conformance suite: identical scenarios against real docker. Skips
// automatically when no daemon is reachable, so machines and CI without
// docker still pass.
func TestScenariosDocker(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping docker conformance suite")
	}
	rt := &docker.Runtime{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rt.ListContainers(ctx, "orc-ping"); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}
	containerFile = dockerContainerFile
	t.Cleanup(func() { containerFile = nil })
	Run(t, rt)
}

// dockerContainerFile cats path inside the service's container.
func dockerContainerFile(t *testing.T, project, service, path string) string {
	t.Helper()
	id, err := exec.Command("docker", "ps", "-q",
		"--filter", "label=com.docker.compose.project="+project,
		"--filter", "label=com.docker.compose.service="+service).Output()
	if err != nil || strings.TrimSpace(string(id)) == "" {
		t.Fatalf("find %s/%s container: %q, %v", project, service, id, err)
	}
	out, err := exec.Command("docker", "exec", strings.Fields(string(id))[0], "cat", path).CombinedOutput()
	if err != nil {
		t.Fatalf("cat %s in %s/%s: %v: %s", path, project, service, err, out)
	}
	return string(out)
}

// sshHostImage runs sshd and a docker daemon for the ssh-host scenario.
const sshHostImage = "docker:28-dind"

// sshHostCompose is the app synced over ssh; it has no bind mounts, which a
// remote endpoint refuses.
const sshHostCompose = `services:
  app:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`

// TestScenariosDockerSSHHost: a docker host behind ssh:// is observed and
// synced through the docker CLI's connection helper. sshd and a docker daemon
// run in a docker:dind container, with a throwaway key; ssh runs with a
// config of its own through a PATH wrapper, never the user's ~/.ssh. Skips
// without a daemon and when the image cannot be pulled.
func TestScenariosDockerSSHHost(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping docker conformance suite")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := (&docker.Runtime{}).ListContainers(ctx, "orc-ping"); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skipf("no ssh client: %v", err)
	}
	pull := exec.Command("docker", "pull", sshHostImage)
	if out, err := pull.CombinedOutput(); err != nil {
		t.Skipf("cannot pull %s: %v: %s", sshHostImage, err, bytes.TrimSpace(out))
	}

	name := fmt.Sprintf("orc-ssh-host-%06d", rand.Intn(1_000_000))
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() }) // container + its volumes
	port := freePort(t)
	dockerRun(t, "run", "-d", "--privileged", "--name", name,
		"-p", fmt.Sprintf("127.0.0.1:%d:22", port), sshHostImage)
	waitInnerDaemon(t, name)
	dir := t.TempDir()
	key := sshKeyPair(t, dir)
	dockerIn(t, pubKey(t, key), name, "sh", "-c",
		"apk add --no-cache openssh >/dev/null && ssh-keygen -A >/dev/null && "+
			"mkdir -p -m 700 /root/.ssh && cat > /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys && "+
			"sed -i 's/^#*PermitRootLogin.*/PermitRootLogin prohibit-password/' /etc/ssh/sshd_config && "+
			"/usr/sbin/sshd")

	// known_hosts is filled in advance from the container's host key.
	hostKey := strings.Fields(dockerOut(t, "exec", name, "cat", "/etc/ssh/ssh_host_ed25519_key.pub"))
	if len(hostKey) < 2 {
		t.Fatalf("host key: %q", hostKey)
	}
	known := filepath.Join(dir, "known_hosts")
	must(t, os.WriteFile(known, []byte(fmt.Sprintf("[127.0.0.1]:%d %s %s\n", port, hostKey[0], hostKey[1])), 0o600))
	conf := filepath.Join(dir, "ssh_config")
	must(t, os.WriteFile(conf, []byte(fmt.Sprintf(`Host 127.0.0.1
  Port %d
  User root
  IdentityFile %s
  IdentitiesOnly yes
  UserKnownHostsFile %s
  StrictHostKeyChecking yes
  BatchMode yes
`, port, key, known)), 0o600))
	bin := filepath.Join(dir, "bin")
	must(t, os.Mkdir(bin, 0o700))
	real, err := exec.LookPath("ssh")
	must(t, err)
	wrapper := fmt.Sprintf("#!/bin/sh\nexec %s -F %s \"$@\"\n", real, conf)
	must(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte(wrapper), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	rt := &docker.Runtime{DockerHost: fmt.Sprintf("ssh://root@127.0.0.1:%d", port)}
	waitRemoteObserve(t, rt)
	t.Run("docker/ssh-host", func(t *testing.T) {
		runScenario(t, rt, scenario{
			name:       "ssh-host",
			compose:    sshHostCompose,
			wantDiff:   items(item("app", model.DiffCreate)),
			wantSync:   model.SyncSynced,
			wantHealth: model.HealthHealthy,
		})
	})
	t.Run("docker/ssh-host/volumes", func(t *testing.T) {
		checkNoScenarioVolumes(t, rt)
	})
}

// freePort is a loopback TCP port that is free now.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// sshKeyPair makes a throwaway ed25519 key in dir and returns its private path.
func sshKeyPair(t *testing.T, dir string) string {
	t.Helper()
	key := filepath.Join(dir, "id_ed25519")
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	return key
}

// pubKey is the public half of the key at path.
func pubKey(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path + ".pub")
	must(t, err)
	return string(b)
}

// waitInnerDaemon waits until the docker daemon inside the container answers.
func waitInnerDaemon(t *testing.T, name string) {
	t.Helper()
	deadline := time.Now().Add(120 * time.Second)
	for {
		if exec.Command("docker", "exec", name, "docker", "info").Run() == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("docker daemon in %s did not start", name)
		}
		time.Sleep(2 * time.Second)
	}
}

// waitRemoteObserve waits until the ssh endpoint answers observes.
func waitRemoteObserve(t *testing.T, rt *docker.Runtime) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := rt.ListContainers(ctx, "orc-ssh-probe")
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ssh endpoint did not answer: %v", err)
		}
		time.Sleep(2 * time.Second)
	}
}

func dockerRun(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, bytes.TrimSpace(out))
	}
}

// dockerIn runs argv in the container with stdin, failing the test on error.
func dockerIn(t *testing.T, stdin string, name string, argv ...string) {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", "-i", name}, argv...)...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker exec %s: %v: %s", name, err, bytes.TrimSpace(out))
	}
}

// dockerOut returns the stdout of a docker command, failing the test on error.
func dockerOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		t.Fatalf("docker %s: %v", args[0], err)
	}
	return string(out)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
