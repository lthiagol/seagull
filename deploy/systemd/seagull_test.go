package systemd

import (
	"os"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

// unit is seagull.service parsed as a plain ini file: section -> key -> values
// (keys may repeat, e.g. Environment=).
type unit map[string]map[string][]string

func parseUnit(t *testing.T, path string) unit {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	u := unit{}
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			if u[section] == nil {
				u[section] = map[string][]string{}
			}
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok || section == "" {
			t.Fatalf("unit line outside a section or without '=': %q", line)
		}
		u[section][key] = append(u[section][key], val)
	}
	return u
}

// one returns the single value of key in section, failing the test if the key
// is missing or repeated.
func (u unit) one(t *testing.T, section, key string) string {
	t.Helper()
	vals := u[section][key]
	if len(vals) != 1 {
		t.Fatalf("[%s] %s: want one value, got %q", section, key, vals)
	}
	return vals[0]
}

func TestSeagullUnit(t *testing.T) {
	u := parseUnit(t, "seagull.service")

	svc := "Service"
	for key, want := range map[string]string{
		"User":                 "seagull",
		"Group":                "seagull",
		"SupplementaryGroups":  "docker",
		"RuntimeDirectory":     "seagull",
		"RuntimeDirectoryMode": "0750",
		"StateDirectory":       "seagull",
		"StateDirectoryMode":   "0700",
		"Restart":              "on-failure",
		"RestartSec":           "5",
		"KillSignal":           "SIGTERM",
		"NoNewPrivileges":      "yes",
		"ProtectSystem":        "strict",
		"ProtectHome":          "yes",
		"PrivateTmp":           "yes",
		"UMask":                "0022",
	} {
		if got := u.one(t, svc, key); got != want {
			t.Errorf("[Service] %s=%q, want %q", key, got, want)
		}
	}

	// The drafts dir is optional; /etc/seagull is writable so app add/rm can
	// rewrite config.yaml.
	for _, want := range []string{"-/srv/seagull/drafts", "/etc/seagull"} {
		if !contains(u[svc]["ReadWritePaths"], want) {
			t.Errorf("[Service] ReadWritePaths=%q, want %s", u[svc]["ReadWritePaths"], want)
		}
	}

	// HOME must point at the state dir: git and ssh:// hosts use ~/.ssh there.
	if !contains(u[svc]["Environment"], "HOME=/var/lib/seagull") {
		t.Errorf("[Service] Environment=%q, want HOME=/var/lib/seagull", u[svc]["Environment"])
	}

	// The unit must run serve, with the config from /etc, and no TCP listener.
	exec := u.one(t, svc, "ExecStart")
	fields := strings.Fields(exec)
	if len(fields) < 2 || fields[0] != "/usr/local/bin/seagull" || fields[1] != "serve" {
		t.Errorf("ExecStart=%q, want /usr/local/bin/seagull serve ...", exec)
	}
	if !strings.Contains(exec, "-config /etc/seagull/config.yaml") {
		t.Errorf("ExecStart=%q, want -config /etc/seagull/config.yaml", exec)
	}
	// The socket is in the runtime dir, 0660: the seagull group can attach.
	if !strings.Contains(exec, "-socket /run/seagull/seagull.sock -socket-mode 0660") {
		t.Errorf("ExecStart=%q, want -socket /run/seagull/seagull.sock -socket-mode 0660", exec)
	}
	// The CLI's fallback (config.SystemSocketPath) must be where the unit serves.
	if !strings.Contains(exec, "-socket "+config.SystemSocketPath+" ") {
		t.Errorf("ExecStart=%q does not serve on config.SystemSocketPath %s", exec, config.SystemSocketPath)
	}
	// SIGHUP is the reload signal: systemctl reload must send it.
	if got := u.one(t, svc, "ExecReload"); got != "/bin/kill -HUP $MAINPID" {
		t.Errorf("[Service] ExecReload=%q, want /bin/kill -HUP $MAINPID", got)
	}
	for _, bad := range []string{"tcp", "-listen", "-addr", "-port", "-http"} {
		if strings.Contains(exec, bad) {
			t.Errorf("ExecStart=%q contains %q; serve must stay on the unix socket", exec, bad)
		}
	}

	// A stop must have room to drain: a positive timeout, not the default
	// 90 s kill delay.
	if got := u.one(t, svc, "TimeoutStopSec"); got == "" || got == "infinity" {
		t.Errorf("[Service] TimeoutStopSec=%q, want a bounded value", got)
	}

	unitSec := "Unit"
	for _, want := range []string{"network-online.target", "docker.service"} {
		if !contains(strings.Fields(u.one(t, unitSec, "After")), want) {
			t.Errorf("[Unit] After=%q, want %s", u.one(t, unitSec, "After"), want)
		}
	}
	if got := u.one(t, unitSec, "Wants"); got != "network-online.target" {
		t.Errorf("[Unit] Wants=%q, want network-online.target", got)
	}

	if got := u.one(t, "Install", "WantedBy"); got != "multi-user.target" {
		t.Errorf("[Install] WantedBy=%q, want multi-user.target", got)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
