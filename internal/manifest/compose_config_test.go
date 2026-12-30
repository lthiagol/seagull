package manifest

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// composeCase is one input of testdata/compose_config.json and what
// `docker compose config` (v5.8.1) made of its service a. Error means compose
// refuses the file.
type composeCase struct {
	Yaml    string `json:"yaml"`
	Env     string `json:"env"`
	Error   bool   `json:"error"`
	Service struct {
		Command       []string           `json:"command"`
		Entrypoint    []string           `json:"entrypoint"`
		Environment   map[string]*string `json:"environment"`
		Labels        map[string]string  `json:"labels"`
		Restart       string             `json:"restart"`
		ContainerName string             `json:"container_name"`
		DependsOn     []string           `json:"depends_on"`
		Networks      []string           `json:"networks"`
		Ports         []struct {
			HostIP    string `json:"host_ip"`
			Published string `json:"published"`
			Target    int    `json:"target"`
			Protocol  string `json:"protocol"`
		} `json:"ports"`
	} `json:"service"`
}

const (
	acceptIPv6   = "IPv6 host literals are a stated limit, with a clear error"
	acceptDotEnv = "ParseDotEnv is tolerant; compose reports the .env file when it applies"
	acceptSchema = "only compose's schema check refuses it; compose reports it when it applies"
)

// acceptedDifferences are the cases seagull knowingly reads unlike compose. A
// case that starts to match must leave the list.
var acceptedDifferences = map[string]string{
	"port08": acceptIPv6,
	"port09": acceptIPv6,

	"dot17": acceptDotEnv,
	"dox00": acceptDotEnv,
	"dox01": acceptDotEnv,
	"dox03": acceptDotEnv,
	"dox05": acceptDotEnv,
	"dox07": acceptDotEnv,
	"dox08": acceptDotEnv,
	"dox09": acceptDotEnv,
	"dox10": acceptDotEnv,
	"dox11": acceptDotEnv,

	"cmdlistnum": acceptSchema, // numbers in a command list
	"cmdnum":     acceptSchema, // command: 5
	"dupdep":     acceptSchema, // a network listed twice
	"env23":      acceptSchema, // .inf
	"lab23":      acceptSchema,
}

// TestComposeConfigGolden parses every golden input and compares the fields
// seagull reads with what compose printed.
func TestComposeConfigGolden(t *testing.T) {
	clearEnv(t)
	data, err := os.ReadFile("testdata/compose_config.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]composeCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 268 {
		t.Fatalf("golden has %d cases, want 268", len(cases))
	}
	for name := range acceptedDifferences {
		if _, ok := cases[name]; !ok {
			t.Errorf("accepted difference %q is not a golden case", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		diff := cases[name].differences()
		reason, accepted := acceptedDifferences[name]
		switch {
		case accepted && len(diff) == 0:
			t.Errorf("%s now matches compose: remove it from acceptedDifferences", name)
		case !accepted && len(diff) > 0:
			t.Errorf("%s differs from compose:\n  %s\n.env: %q\n%s", name, strings.Join(diff, "\n  "), cases[name].Env, cases[name].Yaml)
		case reason == acceptIPv6:
			if _, err := cases[name].parse(); err == nil || !strings.Contains(err.Error(), "IPv6 host literals not supported") {
				t.Errorf("%s: error %v, want the one about IPv6", name, err)
			}
		case accepted: // compose refuses these files, seagull reads them
			if _, err := cases[name].parse(); err != nil {
				t.Errorf("%s: no longer read: %v", name, err)
			}
		}
	}
}

// clearEnv empties the process environment for one test.
func clearEnv(t *testing.T) {
	t.Helper()
	old := os.Environ()
	os.Clearenv()
	t.Cleanup(func() {
		for _, kv := range old {
			if k, v, ok := strings.Cut(kv, "="); ok {
				os.Setenv(k, v)
			}
		}
	})
}

func (c composeCase) parse() (*model.ComposeProject, error) {
	return ParseComposeWithEnv([]byte(c.Yaml), ParseDotEnv([]byte(c.Env)), "p")
}

// differences parses the case and lists the fields that are not compose's.
func (c composeCase) differences() []string {
	p, err := c.parse()
	if err != nil || c.Error {
		if (err != nil) != c.Error {
			return []string{fmt.Sprintf("error = %v, compose refuses the file: %v", err, c.Error)}
		}
		return nil
	}
	got, want := p.Services["a"], c.Service
	var out []string
	check := func(field string, g, w any) {
		if gv, wv := reflect.ValueOf(g), reflect.ValueOf(w); gv.Kind() != reflect.String && gv.Len() == 0 && wv.Len() == 0 {
			return // nil and empty are the same here
		}
		if !reflect.DeepEqual(g, w) {
			out = append(out, fmt.Sprintf("%s = %q, compose %q", field, g, w))
		}
	}
	env := map[string]string{}
	for k, v := range want.Environment {
		if v != nil {
			env[k] = *v
		}
	}
	var ports []string
	for _, p := range want.Ports {
		if p.Published == "0" {
			p.Published = "" // both mean any free port
		}
		// Seagull lower-cases the protocol, as docker does.
		ports = append(ports, fmt.Sprintf("%s|%s|%d|%s", p.HostIP, p.Published, p.Target, strings.ToLower(p.Protocol)))
	}
	slices.Sort(ports)
	check("command", got.Command, want.Command)
	check("entrypoint", got.Entrypoint, want.Entrypoint)
	check("environment", got.Env, env)
	check("labels", got.Labels, want.Labels)
	check("restart", got.Restart, want.Restart)
	check("container_name", got.ContainerName, want.ContainerName)
	check("depends_on", got.DependsOn, want.DependsOn)
	check("networks", got.Networks, want.Networks)
	check("ports", portStrings(got.Ports), ports)
	return out
}

func portStrings(ps []model.Port) []string {
	var out []string
	for _, p := range ps {
		host := ""
		if p.Host > 0 {
			host = fmt.Sprint(p.Host)
		}
		if p.HostHi > 0 {
			host += fmt.Sprintf("-%d", p.HostHi)
		}
		out = append(out, fmt.Sprintf("%s|%s|%d|%s", p.HostIP, host, p.Ctl, p.Proto))
	}
	slices.Sort(out)
	return out
}
