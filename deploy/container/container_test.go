package container

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/manifest"
)

// TestComposeKeepsEverythingInOneSamePathMount: whatever SEAGULL_DIR is, the
// container keeps everything in it (cmd/seagull, containerEnv), and it is one
// bind mount with the same path on both sides.
func TestComposeKeepsEverythingInOneSamePathMount(t *testing.T) {
	data, err := os.ReadFile("compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ set, dir string }{
		{"", "/volume1/docker/seagull"},
		{"/data/gull", "/data/gull"},
	} {
		t.Setenv("SEAGULL_DIR", tc.set)
		proj, err := manifest.ParseComposeWithEnv(data, nil, "seagull")
		if err != nil {
			t.Fatal(err)
		}
		svc, ok := proj.Services["seagull"]
		if !ok || len(proj.Services) != 2 {
			t.Fatalf("services = %v, want seagull and ssh", proj.Services)
		}
		want := []string{"/var/run/docker.sock:/var/run/docker.sock", tc.dir + ":" + tc.dir, "run:/run/seagull"}
		got := slices.Clone(svc.Volumes)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("volumes = %q, want %q", got, want)
		}
		if got := svc.Env["SEAGULL_DIR"]; got != tc.dir || len(svc.Env) != 1 {
			t.Errorf("environment = %v, want only SEAGULL_DIR=%s", svc.Env, tc.dir)
		}
		if len(svc.Command) != 0 || svc.ContainerName != "seagull" {
			t.Errorf("command %q, container %q: want the image's own serve, and the documented attach target's name", svc.Command, svc.ContainerName)
		}
		if len(svc.Ports) != 0 {
			t.Errorf("ports = %v, want none: the API is local only", svc.Ports)
		}
	}
}

// TestComposeFixedSettings: a changing hostname would show as drift in apps
// that use ${HOSTNAME}, and a name without a registry would pull a stranger's "seagull" from Docker Hub.
func TestComposeFixedSettings(t *testing.T) {
	data, err := os.ReadFile("compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hostname: ${SEAGULL_HOSTNAME:-nas}", "image: ${SEAGULL_IMAGE:-ghcr.io/lthiagol/seagull:", "init: true", "stop_grace_period: 30s", "restart: unless-stopped"} {
		if !strings.Contains(string(data), "\n    "+want) {
			t.Errorf("compose.yaml lacks %q", want)
		}
	}
}

// TestImageMarksItself: the marker is what turns the startup path check on,
// and the base image's entrypoint must not run.
func TestImageMarksItself(t *testing.T) {
	data, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nENV SEAGULL_CONTAINER=1\n", "\nENTRYPOINT [\"seagull\"]\n"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("Dockerfile lacks %q", strings.TrimSpace(want))
		}
	}
}

// TestSSHServiceReachesOnlyTheSocket: the ssh container is on the network, so
// it gets seagull's socket and its own host key, and never docker's socket.
func TestSSHServiceReachesOnlyTheSocket(t *testing.T) {
	data, err := os.ReadFile("compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	proj, err := manifest.ParseComposeWithEnv(data, nil, "seagull")
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Clone(proj.Services["ssh"].Volumes)
	slices.Sort(got)
	if want := []string{"run:/run/seagull:ro", "ssh-keys:/keys"}; !slices.Equal(got, want) {
		t.Errorf("volumes = %q, want %q", got, want)
	}
	if !strings.Contains(string(data), "cap_drop: [ALL]") {
		t.Error("compose.yaml: the ssh service must drop all capabilities")
	}
}

// TestSSHDAllowsOnlyTheRelay: a key gets the relay to seagull's socket and
// nothing else: no shell, no terminal, no forwarding, no password.
func TestSSHDAllowsOnlyTheRelay(t *testing.T) {
	data, err := os.ReadFile("ssh/sshd_config")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	for _, want := range []string{
		"Port 2222", "ForceCommand /usr/local/bin/relay", "AllowUsers seagull", "PermitRootLogin no",
		"AuthenticationMethods publickey", "PasswordAuthentication no", "KbdInteractiveAuthentication no",
		"DisableForwarding yes", "PermitTTY no", "PermitUserRC no", "PermitUserEnvironment no",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("sshd_config lacks %q", want)
		}
	}
	if strings.Contains(string(data), "Subsystem") || strings.Contains(string(data), "Match") {
		t.Error("sshd_config: no subsystem and no exceptions")
	}
}

// TestImageBuildIsLean: the image ships a stripped binary, and the local
// builds in dist are not sent to the builder.
func TestImageBuildIsLean(t *testing.T) {
	df, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(df), `-ldflags "-s -w -X main.version=$VERSION"`) {
		t.Error("the Dockerfile's go build does not strip the binary (-s -w)")
	}
	ignore, err := os.ReadFile("Dockerfile.dockerignore")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(string(ignore), "\n"), "dist") {
		t.Error("Dockerfile.dockerignore does not list dist")
	}
}
