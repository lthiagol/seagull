package manifest

import (
	"encoding/json"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
)

// volumesUnlikeCompose are the cases seagull knowingly reads unlike compose.
// true: it refuses what compose takes. false: it reads what only compose
// refuses, which compose then reports when it applies.
var volumesUnlikeCompose = map[string]bool{
	"bind colon": true, // the short form cannot hold it
	"npipe":      true, // windows
	"cluster":    true, // swarm

	"vol undeclared": false,
	"s bare rel":     false,
	"s empty":        false,
	"s num":          false,
	"unknown key":    false,
}

// TestComposeVolumesGolden holds what `docker compose config` (v5.8.1) made of
// each way to write a volume. $P is the project dir and /home/u the home.
func TestComposeVolumesGolden(t *testing.T) {
	data, err := os.ReadFile("testdata/compose_volumes.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]struct {
		Yaml    string `json:"yaml"`
		Error   bool   `json:"error"`
		Volumes []struct {
			Type     string `json:"type"`
			Source   string `json:"source"`
			Target   string `json:"target"`
			ReadOnly bool   `json:"read_only"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 58 {
		t.Fatalf("golden has %d cases, want 58", len(cases))
	}
	clearEnv(t)
	env := map[string]string{"RO": "true", "ONE": "1", "EMPTY": "", "CAPS": "TRUE", "DIR": "/dd"}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		c := cases[name]
		p, err := ParseComposeWithEnv([]byte(c.Yaml), env, "p")
		wantErr := c.Error
		stricter, listed := volumesUnlikeCompose[name]
		if listed {
			if stricter == c.Error {
				t.Errorf("%s: listed as unlike compose, but it cannot be", name)
			}
			wantErr = stricter
		}
		if (err != nil) != wantErr {
			t.Errorf("%s: error %v, want one: %v\n%s", name, err, wantErr, c.Yaml)
		}
		if err != nil || listed {
			continue
		}
		var got, want []string
		for _, v := range p.Services["a"].Volumes {
			src, rest, ok := strings.Cut(v, ":")
			switch {
			case !ok:
				got = append(got, v)
				continue
			case strings.HasPrefix(src, "."):
				src = path.Join("/p", src)
			case strings.HasPrefix(src, "~"):
				src = path.Join("/home/u", src[1:])
			}
			target, mode, _ := strings.Cut(rest, ":")
			if slices.Contains(strings.Split(mode, ","), "ro") {
				target += ":ro"
			}
			got = append(got, src+":"+target)
		}
		for _, v := range c.Volumes {
			w := v.Target
			if v.Source != "" {
				w = strings.Replace(v.Source, "$P", "/p", 1) + ":" + v.Target
				if strings.HasPrefix(v.Source, "$P") {
					w = path.Join("/p", strings.TrimPrefix(v.Source, "$P")) + ":" + v.Target
				}
			}
			if v.ReadOnly {
				w += ":ro"
			}
			if v.Type != "tmpfs" && v.Type != "image" { // no source to compare
				want = append(want, w)
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: read as %q, compose %q\n%s", name, got, want, c.Yaml)
		}
	}
}

// TestVolumeErrorHidesPath: a path is interpolated and may hold a secret.
func TestVolumeErrorHidesPath(t *testing.T) {
	for _, entry := range []string{
		`{type: bind, source: "a:${PW}", target: /x}`, `{type: volume, source: "./${PW}", target: /x}`,
		`{type: bind, source: "${PW}"}`, `{type: bind, source: /a, target: /b, read_only: "${PW}"}`,
		`{type: "${PW}", source: /a, target: /b}`,
	} {
		_, err := ParseComposeWithEnv([]byte("services:\n  a:\n    image: x\n    volumes:\n      - "+entry+"\n"),
			map[string]string{"PW": "hunter2"}, "p")
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "line 5") {
			t.Errorf("%s: error %v, want one with the line and without the value", entry, err)
		}
	}
}
