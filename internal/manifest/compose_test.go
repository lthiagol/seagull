package manifest

import (
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestParseComposeForms(t *testing.T) {
	data := `
name: myproj
services:
  web:
    image: nginx:1.27-alpine
    command: nginx -g "daemon off;"
    entrypoint: ["/docker-entrypoint.sh"]
    environment:
      FOO: bar
      BAZ:
    ports:
      - "8080:80"
      - "127.0.0.1:9090:90/udp"
      - "443"
    volumes:
      - ./data:/var/lib/data
      - cache:/cache
    networks:
      - front
      - back
    depends_on:
      db: {condition: service_started}
      cache: {condition: service_healthy}
    restart: unless-stopped
    labels:
      - team=platform
      - com.example.flag=on
    container_name: web-fixed
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`
	proj, err := ParseCompose([]byte(data), "fallback")
	if err != nil {
		t.Fatalf("ParseCompose: %v", err)
	}
	if proj.Name != "myproj" {
		t.Errorf("project name = %q, want myproj", proj.Name)
	}
	web := proj.Services["web"]
	if web.Image != "nginx:1.27-alpine" {
		t.Errorf("image = %q", web.Image)
	}
	if len(web.Command) != 3 || web.Command[0] != "nginx" || web.Command[2] != "daemon off;" {
		t.Errorf("command (string form, shlex-split) = %v", web.Command)
	}
	if len(web.Entrypoint) != 1 || web.Entrypoint[0] != "/docker-entrypoint.sh" {
		t.Errorf("entrypoint (list form) = %v", web.Entrypoint)
	}
	// A null mapping value takes the variable from the environment and is
	// left out when unset, like the list form `- BAZ` (compose).
	if _, bazOK := web.Env["BAZ"]; web.Env["FOO"] != "bar" || bazOK {
		t.Errorf("env (map form, null value) = %v", web.Env)
	}
	if web.Labels["team"] != "platform" || web.Labels["com.example.flag"] != "on" {
		t.Errorf("labels (list form) = %v", web.Labels)
	}
	// Ports are sorted for deterministic diffing.
	wantPorts := []model.Port{
		{Ctl: 443, Proto: "tcp"},
		{Host: 8080, Ctl: 80, Proto: "tcp"},
		{HostIP: "127.0.0.1", Host: 9090, Ctl: 90, Proto: "udp"},
	}
	if len(web.Ports) != 3 {
		t.Fatalf("ports = %+v, want 3 entries", web.Ports)
	}
	for i, wp := range wantPorts {
		if web.Ports[i] != wp {
			t.Errorf("ports[%d] = %+v, want %+v", i, web.Ports[i], wp)
		}
	}
	if len(web.Networks) != 2 || web.Networks[0] != "back" || web.Networks[1] != "front" {
		t.Errorf("networks (list+map forms, sorted) = %v", web.Networks)
	}
	if len(web.DependsOn) != 2 {
		t.Errorf("depends_on (list+map forms) = %v", web.DependsOn)
	}
	if web.ContainerName != "web-fixed" || web.Restart != "unless-stopped" {
		t.Errorf("container_name/restart = %q/%q", web.ContainerName, web.Restart)
	}
}

func TestParseComposeErrors(t *testing.T) {
	for name, data := range map[string]string{
		"no services": "services: {}",
		"bad port":    "services:\n  a:\n    image: x\n    ports:\n      - \"http:80\"\n",
		"not yaml":    "\tbroken: [",
		"range size":  "services:\n  a:\n    image: x\n    ports:\n      - \"8000-8001:80-82\"\n",
	} {
		if _, err := ParseCompose([]byte(data), "p"); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}

func TestParsePortExpansion(t *testing.T) {
	data := `services:
  a:
    image: x
    ports:
      - "8000-8001:9000-9001/udp"
      - "7000-7001"
      - target: 80
        published: "8080"
        host_ip: 127.0.0.1
      - target: 53
        published: 5300
        protocol: UDP
      - target: 22
      - "0:81"
      - "6000-6010:82"
      - target: 83
        published: "6100-6110"
`
	proj, err := ParseCompose([]byte(data), "p")
	if err != nil {
		t.Fatal(err)
	}
	want := []model.Port{
		{Ctl: 22, Proto: "tcp"},
		{Ctl: 81, Proto: "tcp"},
		{Ctl: 7000, Proto: "tcp"},
		{Ctl: 7001, Proto: "tcp"},
		{Host: 5300, Ctl: 53, Proto: "udp"},
		{Host: 6000, HostHi: 6010, Ctl: 82, Proto: "tcp"},
		{Host: 6100, HostHi: 6110, Ctl: 83, Proto: "tcp"},
		{Host: 8000, Ctl: 9000, Proto: "udp"},
		{Host: 8001, Ctl: 9001, Proto: "udp"},
		{Host: 8080, HostIP: "127.0.0.1", Ctl: 80, Proto: "tcp"},
	}
	got := proj.Services["a"].Ports
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("port %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
