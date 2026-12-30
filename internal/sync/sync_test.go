package sync

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestEqualPortsPairing(t *testing.T) {
	mk := func(host int, ctl int, ip string) model.Port {
		return model.Port{Host: host, Ctl: ctl, Proto: "tcp", HostIP: ip}
	}
	span := func(lo, hi int, ip string) model.Port {
		return model.Port{Host: lo, HostHi: hi, Ctl: 80, Proto: "tcp", HostIP: ip}
	}
	cases := []struct {
		name string
		a, b []model.Port
		want bool
	}{
		{
			// container-only ports: live host ports are ephemeral and may
			// pair in any order — match by (Ctl, Proto)
			name: "container-only ports pair across ephemeral host ports",
			a:    []model.Port{mk(0, 80, ""), mk(0, 443, "")},
			b:    []model.Port{mk(33111, 443, ""), mk(33112, 80, "")},
			want: true,
		},
		{
			// published ports must match exactly
			name: "published port mismatch is drift",
			a:    []model.Port{mk(8080, 80, "")},
			b:    []model.Port{mk(9090, 80, "")},
			want: false,
		},
		{
			// loopback binding: live all-interfaces binding is drift
			name: "desired loopback vs live wildcard is drift",
			a:    []model.Port{mk(8080, 80, "127.0.0.1")},
			b:    []model.Port{mk(8080, 80, "")},
			want: false,
		},
		{
			name: "no host IP matches v4+v6 wildcard pair",
			a:    []model.Port{mk(18080, 80, "")},
			b:    NormalizeLivePorts([]model.Port{mk(18080, 80, "0.0.0.0"), mk(18080, 80, "::")}),
			want: true,
		},
		{
			name: "no host IP matches lone v4 wildcard",
			a:    []model.Port{mk(18080, 80, "")},
			b:    NormalizeLivePorts([]model.Port{mk(18080, 80, "0.0.0.0")}),
			want: true,
		},
		{
			name: "no host IP matches lone [::]",
			a:    []model.Port{mk(18080, 80, "")},
			b:    NormalizeLivePorts([]model.Port{mk(18080, 80, "[::]")}),
			want: true,
		},
		{
			name: "no host IP vs live loopback is drift",
			a:    []model.Port{mk(18080, 80, "")},
			b:    NormalizeLivePorts([]model.Port{mk(18080, 80, "127.0.0.1")}),
			want: false,
		},
		{
			name: "explicit 0.0.0.0 vs live v4+v6 is drift",
			a:    []model.Port{mk(18080, 80, "0.0.0.0")},
			b:    NormalizeLivePorts([]model.Port{mk(18080, 80, "0.0.0.0"), mk(18080, 80, "::")}),
			want: false,
		},
		{
			name: "explicit ::1 matches exactly",
			a:    []model.Port{mk(18080, 80, "::1")},
			b:    NormalizeLivePorts([]model.Port{mk(18080, 80, "::1")}),
			want: true,
		},
		{
			name: "ephemeral port pair collapses",
			a:    []model.Port{mk(0, 80, "")},
			b:    NormalizeLivePorts([]model.Port{mk(32768, 80, "0.0.0.0"), mk(32768, 80, "::")}),
			want: true,
		},
		{
			name: "ephemeral port does not steal a pinned binding",
			a:    []model.Port{mk(0, 80, ""), mk(21030, 80, "")},
			b:    []model.Port{mk(21030, 80, ""), mk(32768, 80, "")},
			want: true,
		},
		{
			name: "host range accepts a live port inside it",
			a:    []model.Port{{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}},
			b:    NormalizeLivePorts([]model.Port{mk(8004, 80, "0.0.0.0"), mk(8004, 80, "::")}),
			want: true,
		},
		{
			name: "host range rejects a live port outside it",
			a:    []model.Port{{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}},
			b:    []model.Port{mk(8011, 80, "")},
			want: false,
		},
		{
			name: "explicit wildcard pairs before empty host IP",
			a:    []model.Port{mk(0, 80, ""), mk(0, 80, "0.0.0.0")},
			b:    NormalizeLivePorts([]model.Port{mk(32768, 80, "0.0.0.0"), mk(32768, 80, "::"), mk(32769, 80, "0.0.0.0")}),
			want: true,
		},
		{
			name: "range does not take the pinned port inside it",
			a:    []model.Port{{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}, mk(8000, 80, "")},
			b:    []model.Port{mk(8000, 80, ""), mk(8001, 80, "")},
			want: true,
		},
		{
			name: "range bound above a pinned port in its span",
			a:    []model.Port{{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}, mk(8005, 80, "")},
			b:    []model.Port{mk(8005, 80, ""), mk(8006, 80, "")},
			want: true,
		},
		{
			name: "overlapping ranges, the wider one on the port the narrow one needs",
			a:    []model.Port{span(8000, 8005, ""), span(8001, 8002, "")},
			b:    []model.Port{mk(8001, 80, ""), mk(8003, 80, "")},
			want: true,
		},
		{
			name: "overlapping ranges, one binding outside both",
			a:    []model.Port{span(8000, 8005, ""), span(8001, 8002, "")},
			b:    []model.Port{mk(8001, 80, ""), mk(8006, 80, "")},
			want: false,
		},
		{
			name: "range without host IP leaves 0.0.0.0 to the ephemeral port",
			a:    []model.Port{span(8000, 8005, ""), mk(0, 80, "0.0.0.0")},
			b:    []model.Port{mk(8001, 80, "0.0.0.0"), mk(8002, 80, "")},
			want: true,
		},
		// The 0.0.0.0 and :: listings below are what docker 29 reports.
		{
			name: "both families on one port",
			a:    []model.Port{mk(28481, 80, "0.0.0.0"), mk(28481, 80, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(28481, 80, "0.0.0.0"), mk(28481, 80, "::")}),
			want: true,
		},
		{
			name: "both families on one port, :: in brackets and first",
			a:    []model.Port{mk(28481, 80, "[::]"), mk(28481, 80, "0.0.0.0")},
			b:    NormalizeLivePorts([]model.Port{mk(28481, 80, "0.0.0.0"), mk(28481, 80, "::")}),
			want: true,
		},
		{
			name: "both families on one range",
			a:    []model.Port{span(28510, 28512, "0.0.0.0"), span(28510, 28512, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(28510, 80, "0.0.0.0"), mk(28510, 80, "::")}),
			want: true,
		},
		{
			name: "both families on one ephemeral port",
			a:    []model.Port{mk(0, 80, "0.0.0.0"), mk(0, 80, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(32768, 80, "0.0.0.0"), mk(32768, 80, "::")}),
			want: true,
		},
		{
			name: "both families on an ephemeral port each",
			a:    []model.Port{mk(0, 80, "0.0.0.0"), mk(0, 80, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(32768, 80, "0.0.0.0"), mk(32769, 80, "::")}),
			want: true,
		},
		{
			name: "both families wanted, only 0.0.0.0 there is drift",
			a:    []model.Port{mk(28590, 80, "0.0.0.0"), mk(28590, 80, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(28590, 80, "0.0.0.0")}),
			want: false,
		},
		{
			name: "both families wanted, only :: there is drift",
			a:    []model.Port{mk(28591, 80, "0.0.0.0"), mk(28591, 80, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(28591, 80, "::")}),
			want: false,
		},
		{
			name: "both families plus a third binding is drift",
			a:    []model.Port{mk(28481, 80, "0.0.0.0"), mk(28481, 80, "::")},
			b: NormalizeLivePorts([]model.Port{mk(28481, 80, "0.0.0.0"), mk(28481, 80, "::"),
				mk(28482, 80, "0.0.0.0")}),
			want: false,
		},
		{
			name: "both families on two ports, one of them on another host port",
			a:    []model.Port{mk(28481, 80, "0.0.0.0"), mk(28481, 80, "::")},
			b:    NormalizeLivePorts([]model.Port{mk(28481, 80, "0.0.0.0"), mk(28482, 80, "::")}),
			want: false,
		},
		{
			name: "count mismatch is drift",
			a:    []model.Port{mk(0, 80, "")},
			b:    []model.Port{mk(0, 80, ""), mk(0, 443, "")},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := equalPorts(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: equalPorts = %v, want %v", tc.name, got, tc.want)
		}
		// Pairing must not depend on the daemon's ordering.
		rev := make([]model.Port, len(tc.b))
		for i, p := range tc.b {
			rev[len(tc.b)-1-i] = p
		}
		if got := equalPorts(tc.a, rev); got != tc.want {
			t.Errorf("%s (live reversed): equalPorts = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestReportedPortsRangeStable runs the mem path: desired ports rendered as
// the daemon reports them must compare equal, in either live order.
func TestReportedPortsRangeStable(t *testing.T) {
	for _, desired := range [][]model.Port{
		{{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}, {Host: 8000, Ctl: 80, Proto: "tcp"}},
		{{Host: 8000, Ctl: 80, Proto: "tcp"}, {Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}},
		{{Host: 8000, HostHi: 8010, Ctl: 80, Proto: "tcp"}, {Host: 8005, Ctl: 80, Proto: "tcp"}, {Ctl: 80, Proto: "tcp"}},
	} {
		n := 32767
		live := ReportedPorts(desired, func() int { n++; return n })
		rev := make([]model.Port, len(live))
		for i, p := range live {
			rev[len(live)-1-i] = p
		}
		for _, l := range [][]model.Port{live, rev} {
			if !equalPorts(desired, NormalizeLivePorts(l)) {
				t.Errorf("desired %+v vs reported %+v: drift", desired, l)
			}
		}
	}
}

// TestReportedPortsBothFamilies pins what docker 29 reports for an explicit
// 0.0.0.0 and :: pair: one host port for both entries.
func TestReportedPortsBothFamilies(t *testing.T) {
	port := func(host, hi int, ip string) model.Port {
		return model.Port{Host: host, HostHi: hi, HostIP: ip, Ctl: 80, Proto: "tcp"}
	}
	for _, tc := range []struct {
		name          string
		desired, want []model.Port
	}{
		{"exact", []model.Port{port(28481, 0, "0.0.0.0"), port(28481, 0, "[::]")},
			[]model.Port{port(28481, 0, "0.0.0.0"), port(28481, 0, "::")}},
		{"range", []model.Port{port(28510, 28512, "0.0.0.0"), port(28510, 28512, "[::]")},
			[]model.Port{port(28510, 0, "0.0.0.0"), port(28510, 0, "::")}},
		{"range beside a pinned port", []model.Port{port(28510, 28512, "::"), port(28510, 28512, "0.0.0.0"), port(28510, 0, "")},
			[]model.Port{port(28510, 0, "0.0.0.0"), port(28510, 0, "::"), port(28511, 0, "::"), port(28511, 0, "0.0.0.0")}},
		{"exact and range", []model.Port{port(28601, 0, "0.0.0.0"), port(28601, 28602, "::")},
			[]model.Port{port(28601, 0, "0.0.0.0"), port(28601, 0, "::")}},
		{"ranges of two lengths", []model.Port{port(28621, 28622, "0.0.0.0"), port(28621, 28624, "::")},
			[]model.Port{port(28621, 0, "0.0.0.0"), port(28621, 0, "::")}},
		{"loopback and :: range", []model.Port{port(28631, 0, "127.0.0.1"), port(28631, 28632, "::")},
			[]model.Port{port(28631, 0, "127.0.0.1"), port(28631, 0, "::")}},
		{"no host IP and a loopback range", []model.Port{port(28641, 0, ""), port(28641, 28642, "127.0.0.1")},
			[]model.Port{port(28641, 0, "0.0.0.0"), port(28641, 0, "::"), port(28642, 0, "127.0.0.1")}},
		{"exact inside a :: range", []model.Port{port(28652, 0, "0.0.0.0"), port(28651, 28653, "::")},
			[]model.Port{port(28652, 0, "0.0.0.0"), port(28651, 0, "::")}},
		{"ephemeral", []model.Port{port(0, 0, "0.0.0.0"), port(0, 0, "::"), port(0, 0, "0.0.0.0")},
			[]model.Port{port(32768, 0, "0.0.0.0"), port(32768, 0, "::"), port(32769, 0, "0.0.0.0")}},
		{"0.0.0.0 alone", []model.Port{port(28590, 0, "0.0.0.0")}, []model.Port{port(28590, 0, "0.0.0.0")}},
		{":: alone", []model.Port{port(28591, 0, "[::]")}, []model.Port{port(28591, 0, "::")}},
		{"overlapping ranges", []model.Port{port(18100, 18105, ""), port(18101, 18102, "")},
			[]model.Port{port(18100, 0, "0.0.0.0"), port(18100, 0, "::"), port(18101, 0, "0.0.0.0"), port(18101, 0, "::")}},
	} {
		n := 32767
		got := ReportedPorts(tc.desired, func() int { n++; return n })
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: reported %+v, want %+v", tc.name, got, tc.want)
		}
		if !equalPorts(tc.desired, NormalizeLivePorts(tc.want)) {
			t.Errorf("%s: drift against what docker reports", tc.name)
		}
	}
}

// TestEqualPortsManyPairs: many 0.0.0.0 and :: pairs stay quick, also when one
// is wrong; pairs on one container port compare up to maxSplitPorts; and a count
// of bindings no one publishes must not hang the diff.
func TestEqualPortsManyPairs(t *testing.T) {
	var want, live, odd, oddLive []model.Port
	for i := range 200 {
		for _, ip := range []string{"0.0.0.0", "::"} {
			want = append(want, model.Port{Host: 9000 + i, Ctl: 80 + i, Proto: "tcp", HostIP: ip})
			if ip == "0.0.0.0" || i%2 == 0 {
				odd = append(odd, model.Port{Ctl: 80, Proto: "tcp", HostIP: ip})
			}
		}
		live = append(live, model.Port{Host: 9000 + i, Ctl: 80 + i, Proto: "tcp"})
		oddLive = append(oddLive, model.Port{Host: 9000 + i, Ctl: 80, Proto: "tcp"})
	}
	if !equalPorts(want, live) {
		t.Error("200 pairs: drift")
	}
	same := make([]model.Port, 0, 2*maxSplitPorts)
	for i := range maxSplitPorts {
		for _, ip := range []string{"0.0.0.0", "::"} {
			same = append(same, model.Port{Host: 9000 + i, Ctl: 80, Proto: "tcp", HostIP: ip})
		}
	}
	if !equalPorts(same, oddLive[:maxSplitPorts]) {
		t.Errorf("%d pairs on one container port: drift", maxSplitPorts)
	}
	want[399].Host = 5
	if equalPorts(want, live) {
		t.Error("200 pairs, one on another port: no drift")
	}
	if equalPorts(odd, oddLive) {
		t.Error("200 ephemeral 0.0.0.0 ports with half the :: ones: no drift")
	}
}

// TestPortChangeShowsPortsAsWritten: the live binding is split to compare, not to show.
func TestPortChangeShowsPortsAsWritten(t *testing.T) {
	svc := model.Service{Ports: []model.Port{
		{Host: 8080, HostIP: "0.0.0.0", Ctl: 80, Proto: "tcp"}, {Host: 8080, HostIP: "::", Ctl: 80, Proto: "tcp"}}}
	c := model.Container{Ports: []model.Port{{Host: 8080, HostIP: "0.0.0.0", Ctl: 80, Proto: "tcp"}}}
	want := []model.FieldChange{{Field: "ports", Old: "0.0.0.0:8080->80/tcp", New: "0.0.0.0:8080->80/tcp, :::8080->80/tcp"}}
	if got := ConfigChanges(&svc, &c); !reflect.DeepEqual(got, want) {
		t.Errorf("changes %+v, want %+v", got, want)
	}
}

func TestNormalizeVolumeModes(t *testing.T) {
	proj := &model.ComposeProject{Name: "p", Volumes: map[string]model.VolumeSpec{
		"data":   {},
		"extvol": {External: true},
		"custom": {RealName: "literal-name"},
	}}
	got := NormalizeVolumes("p", "/srv/app", proj, []string{
		"./conf:/etc/x:ro",
		"data:/var/lib/data",
		"extvol:/var/lib/ext",
		"custom:/var/lib/custom",
		"/slash//x/:/s",  // docker reports a clean source
		"/abs:/abs:ro,z", // relabel flag collapses to the RW bit
		"./sh:/x:z",      // SELinux relabel on RW volume → no ro → rw
		"/data",          // anonymous form: dropped (no desired entry)
	})
	want := []string{
		"/abs:/abs:ro",
		"/slash/x:/s",
		"/srv/app/conf:/etc/x:ro",
		"/srv/app/sh:/x",
		"extvol:/var/lib/ext",
		"literal-name:/var/lib/custom",
		"p_data:/var/lib/data",
	}
	if len(got) != len(want) {
		t.Fatalf("normalized = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("normalized[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestNormalizeNetworkAliases(t *testing.T) {
	proj := &model.ComposeProject{
		Name: "p",
		Networks: map[string]model.NetworkSpec{
			"ingress": {External: true, RealName: "traefik_network"},
			"plain":   {External: true},
			"front":   {RealName: "custom_front"},
		},
	}
	svc := model.Service{Networks: []string{"ingress", "plain", "front", "internal"}}
	got := NormalizeNetworks("p", proj, svc)
	// ingress → external alias traefik_network; plain → external literal;
	// front → explicit name override custom_front; internal → project prefix.
	want := []string{"custom_front", "p_internal", "plain", "traefik_network"}
	if len(got) != len(want) {
		t.Fatalf("normalized = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("normalized[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestFileBindStateRoundTripAndCorruption(t *testing.T) {
	dir := t.TempDir()
	st := FileBindState{Dir: dir}

	if m, err := st.LoadBindHashes("app"); m != nil || err != nil {
		t.Fatalf("missing state: (%v, %v), want nil,nil", m, err)
	}
	want := map[string]string{"./a.conf": "abc123"}
	if err := st.SaveBindHashes("app", want); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := st.LoadBindHashes("app")
	if err != nil || got["./a.conf"] != "abc123" {
		t.Fatalf("round trip: (%v, %v)", got, err)
	}

	// Corrupt state must surface as an error, never as silent re-baseline.
	path := st.file("bad")
	if err := os.WriteFile(path, []byte("{truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadBindHashes("bad"); err == nil {
		t.Error("corrupt state: expected error, got nil")
	}
	_ = json.Marshal // keep import if helpers change
}

// Compose's bind rule: ".", ".." and "~/" sources are host paths, not named
// volumes (C5).
func TestNormalizeVolumeDotAndHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got := NormalizeVolumes("p", "/srv/co/app", nil, []string{".:/app", "..:/up:ro", "~/d:/d", "~:/h"})
	want := []string{"/srv/co/app:/app", "/srv/co:/up:ro", home + "/d:/d", home + ":/h"}
	if len(got) != len(want) {
		t.Fatalf("normalized = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("normalized[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	// ~ sources are absolute once expanded: not tracked as checkout files.
	files := relativeBindFiles(model.Service{Volumes: []string{"~/d/x.conf:/x", ".:/app", "..:/up", ".htpasswd:/h", "data:/v", "./a.conf:/a"}})
	if !slices.Equal(files, []string{"./a.conf", ".htpasswd"}) {
		t.Errorf("relativeBindFiles = %v, want [./a.conf .htpasswd]", files)
	}
	files = relativeBindFiles(model.Service{Volumes: []string{"./a.conf:/a"},
		Files: []string{"a.conf", "app.env", "../up.env", "/srv/x.env", "~/y.env"}})
	if !slices.Equal(files, []string{"../up.env", "./a.conf", "./app.env"}) {
		t.Errorf("files = %v, want the relative ones once each", files)
	}
}

// docker reports on-failure:N with N > 0, plain on-failure for 0 (C3).
func TestNormalizeRestart(t *testing.T) {
	for in, want := range map[string]string{
		"":               "",
		"always":         "always",
		"unless-stopped": "unless-stopped",
		"on-failure":     "on-failure",
		"on-failure:0":   "on-failure",
		"on-failure:3":   "on-failure:3",
		"on-failure:03":  "on-failure:3",
	} {
		if got := NormalizeRestart(in); got != want {
			t.Errorf("NormalizeRestart(%q) = %q, want %q", in, got, want)
		}
	}
}

// NormalizeService applies the restart canonicalization (D3).
func TestNormalizeServiceRestart(t *testing.T) {
	if got := NormalizeService("p", "/d", nil, model.Service{Restart: "on-failure:0"}).Restart; got != "on-failure" {
		t.Errorf("Restart = %q, want on-failure", got)
	}
}
