package sync

import (
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// EachSeed runs fn once per seed, 0 to n-1, so a run is the same every time.
// SEAGULL_RAND_SEED runs that one seed only, and then EachSeed answers false:
// the caller's coverage counters mean nothing for a single seed. Exported for
// the sync_test half of the randomised drift tests.
func EachSeed(t *testing.T, n int, fn func(r *rand.Rand, seed uint64)) bool {
	t.Helper()
	if s := os.Getenv("SEAGULL_RAND_SEED"); s != "" {
		seed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatalf("SEAGULL_RAND_SEED %q: %v", s, err)
		}
		fn(rand.New(rand.NewPCG(seed, 1)), seed)
		return false
	}
	for seed := range uint64(n) {
		fn(rand.New(rand.NewPCG(seed, 1)), seed)
	}
	return true
}

// portAccepts is the per-pair rule, written from the spec and not from the
// production helpers: same container port and protocol; no desired host port
// takes any, a range takes a port inside it, else equal; a desired host IP
// must be the live one, none takes any all-interfaces binding.
func portAccepts(want, live model.Port) bool {
	if want.Ctl != live.Ctl || want.Proto != live.Proto {
		return false
	}
	switch {
	case want.HostHi != 0:
		if live.Host < want.Host || live.Host > want.HostHi {
			return false
		}
	case want.Host != 0:
		if live.Host != want.Host {
			return false
		}
	}
	if want.HostIP != "" {
		return live.HostIP == want.HostIP
	}
	return live.HostIP == "" || live.HostIP == "0.0.0.0" || live.HostIP == "::"
}

// explain tries every way to give each live binding what it was made for: one
// desired port, or, for a binding on all interfaces, a 0.0.0.0 one and a ::
// one. Every desired port must be used once. joint lists the ports that share
// a binding, by their 0.0.0.0 half.
func explain(want, live []model.Port, used []bool) (joint []model.Port, ok bool) {
	left := 0
	for _, u := range used {
		if !u {
			left++
		}
	}
	if len(live) == 0 || left > 2*len(live) || left < len(live) {
		return nil, len(live) == 0 && left == 0
	}
	l, rest := live[0], live[1:]
	for i, w := range want {
		if used[i] {
			continue
		}
		used[i] = true
		if portAccepts(w, l) {
			if joint, ok := explain(want, rest, used); ok {
				used[i] = false
				return joint, true
			}
		}
		v4, v6 := l, l
		v4.HostIP, v6.HostIP = "0.0.0.0", "::"
		if l.HostIP == "" && w.HostIP == "0.0.0.0" && portAccepts(w, v4) {
			for j, x := range want {
				if used[j] || x.HostIP != "::" || !portAccepts(x, v6) {
					continue
				}
				used[j] = true
				joint, ok := explain(want, rest, used)
				used[j] = false
				if ok {
					used[i] = false
					return append(joint, w), true
				}
			}
		}
		used[i] = false
	}
	return nil, false
}

// twinOf is the index of an entry of want that differs from want[i], a 0.0.0.0
// one, only in being on ::, or -1.
func twinOf(want []model.Port, i int) int {
	p := want[i]
	if p.HostIP != "0.0.0.0" {
		return -1
	}
	p.HostIP = "::"
	return slices.Index(want, p)
}

// Few distinct values, so that entries collide and compete for bindings.
const (
	oraclePortLo = 8000
	oraclePorts  = 4
)

func oraclePort(r *rand.Rand) model.Port {
	p := model.Port{Ctl: 80, Proto: "tcp"}
	if r.IntN(4) == 0 {
		p.Ctl = 81
	}
	if r.IntN(6) == 0 {
		p.Proto = "udp"
	}
	p.HostIP = []string{"", "", "", "0.0.0.0", "::", "127.0.0.1"}[r.IntN(6)]
	return p
}

func oracleDesired(r *rand.Rand) model.Port {
	p := oraclePort(r)
	// Half are ranges: overlapping ones are the hard case.
	switch r.IntN(4) {
	case 0:
		p.Host = oraclePortLo + r.IntN(oraclePorts)
	case 1, 2:
		p.Host = oraclePortLo + r.IntN(oraclePorts-1)
		p.HostHi = p.Host + 1 + r.IntN(oraclePortLo+oraclePorts-1-p.Host)
	}
	return p
}

// oracleLiveFor is a binding that satisfies want: what the daemon could report.
func oracleLiveFor(r *rand.Rand, want model.Port) model.Port {
	l := want
	l.HostHi = 0
	switch {
	case want.HostHi != 0:
		l.Host = want.Host + r.IntN(want.HostHi-want.Host+1)
	case want.Host == 0:
		l.Host = oraclePortLo + r.IntN(oraclePorts)
	}
	if want.HostIP == "" {
		l.HostIP = []string{"", "0.0.0.0", "::"}[r.IntN(3)]
	}
	return l
}

// daemonList is how the daemon lists these bindings: one on all interfaces (no
// IP) as a 0.0.0.0 and a :: entry, and no entry twice.
func daemonList(bindings []model.Port) []model.Port {
	var raw []model.Port
	add := func(p model.Port) {
		if !slices.Contains(raw, p) {
			raw = append(raw, p)
		}
	}
	for _, p := range bindings {
		if p.HostIP != "" {
			add(p)
			continue
		}
		for _, ip := range []string{"0.0.0.0", "::"} {
			p.HostIP = ip
			add(p)
		}
	}
	return raw
}

// mergedByRule is that list as the diff must see it: a 0.0.0.0 and :: pair for
// one host port, container port and protocol is one binding on all interfaces,
// everything else stays separate.
func mergedByRule(raw []model.Port) []model.Port {
	var out []model.Port
	for _, p := range raw {
		other := p
		switch p.HostIP {
		case "0.0.0.0":
			other.HostIP = "::"
		case "::":
			other.HostIP = "0.0.0.0"
		}
		switch {
		case other == p || !slices.Contains(raw, other):
			out = append(out, p)
		case p.HostIP == "0.0.0.0":
			p.HostIP = ""
			out = append(out, p)
		}
	}
	return out
}

func portCounts(ports []model.Port) map[model.Port]int {
	n := map[model.Port]int{}
	for _, p := range ports {
		n[p]++
	}
	return n
}

// oracleLivePair is what a daemon could report for a 0.0.0.0 and :: pair: one
// host port on both, or one each when the entry leaves the choice, or, wrongly,
// one family only.
func oracleLivePair(r *rand.Rand, v4, v6 model.Port) []model.Port {
	switch r.IntN(4) {
	case 0:
		return []model.Port{oracleLiveFor(r, v4), oracleLiveFor(r, v6)}
	case 1:
		return []model.Port{oracleLiveFor(r, []model.Port{v4, v6}[r.IntN(2)])}
	}
	l := oracleLiveFor(r, v4)
	l.HostIP = ""
	return []model.Port{l}
}

// oracleCase is a few desired ports and a daemon listing of their bindings.
// Most listings start from ones that satisfy the desired set, or nearly every
// case would be a mismatch.
func oracleCase(r *rand.Rand) (want, raw []model.Port) {
	var live []model.Port
	randomLive := func() model.Port {
		p := oraclePort(r)
		p.Host = oraclePortLo + r.IntN(oraclePorts)
		return p
	}
	var fits []model.Port
	for range r.IntN(6) {
		p := oracleDesired(r)
		if r.IntN(5) != 0 {
			want = append(want, p)
			fits = append(fits, oracleLiveFor(r, p))
			continue
		}
		v4, v6 := p, p
		if r.IntN(3) == 0 { // the two halves need not be written alike
			v6 = oracleDesired(r)
			v6.Ctl, v6.Proto = v4.Ctl, v4.Proto
		}
		v4.HostIP, v6.HostIP = "0.0.0.0", "::"
		want = append(want, v4, v6)
		fits = append(fits, oracleLivePair(r, v4, v6)...)
	}
	r.Shuffle(len(want), func(i, j int) { want[i], want[j] = want[j], want[i] })
	if r.IntN(4) == 0 {
		for range r.IntN(6) {
			live = append(live, randomLive())
		}
	} else {
		live = fits
		if len(live) > 0 && r.IntN(3) == 0 {
			live[r.IntN(len(live))] = randomLive()
		}
	}
	raw = daemonList(live)
	r.Shuffle(len(raw), func(i, j int) { raw[i], raw[j] = raw[j], raw[i] })
	return want, raw
}

// overlappingRanges reports two different ranges that compete for a binding:
// taking the first fit for one can leave the other without.
func overlappingRanges(want []model.Port) bool {
	for i, a := range want {
		for _, b := range want[i+1:] {
			if a.HostHi != 0 && b.HostHi != 0 && a.Ctl == b.Ctl && a.Proto == b.Proto && a.HostIP == b.HostIP &&
				a.Host <= b.HostHi && b.Host <= a.HostHi && a != b {
				return true
			}
		}
	}
	return false
}

func TestRandEqualPortsOracle(t *testing.T) {
	var yes, no, noSameLen, overlapYes, rangeYes, ephemeralYes, ipYes int
	var mergedPairs, bothProtos, twoIPs int
	var bothExact, bothRange, bothEphemeral, bothApart, oneFamily int
	full := EachSeed(t, 3000, func(r *rand.Rand, seed uint64) {
		want, raw := oracleCase(r)
		merged := mergedByRule(raw)
		live := NormalizeLivePorts(raw)
		if !maps.Equal(portCounts(live), portCounts(merged)) {
			t.Fatalf("seed %d: NormalizeLivePorts = %+v, want %+v\nraw: %+v", seed, live, merged, raw)
		}
		if len(merged) < len(raw) {
			mergedPairs++
		}
		for i, a := range merged {
			for _, b := range merged[i+1:] {
				switch {
				case a.Host != b.Host || a.Ctl != b.Ctl:
				case a.Proto != b.Proto:
					bothProtos++
				case a.HostIP != b.HostIP:
					twoIPs++
				}
			}
		}
		joint, exists := explain(want, merged, make([]bool, len(want)))
		wantBefore, liveBefore := slices.Clone(want), slices.Clone(live)
		if got := equalPorts(want, live); got != exists {
			t.Fatalf("seed %d: equalPorts = %v, exhaustive search = %v\ndesired: %+v\nlive:    %+v",
				seed, got, exists, want, live)
		}
		if !slices.Equal(want, wantBefore) || !slices.Equal(live, liveBefore) {
			t.Fatalf("seed %d: equalPorts changed its input\ndesired: %+v, was %+v\nlive: %+v, was %+v",
				seed, want, wantBefore, live, liveBefore)
		}
		if !exists {
			no++
			if len(want) == len(live) {
				noSameLen++
			}
			// Only the missing family is wrong: without that entry it fits.
			for i := range want {
				if j := twinOf(want, i); j >= 0 {
					less := slices.Delete(slices.Clone(want), j, j+1)
					if _, ok := explain(less, merged, make([]bool, len(less))); ok {
						oneFamily++
						break
					}
				}
			}
			return
		}
		yes++
		if overlappingRanges(want) {
			overlapYes++
		}
		if len(joint) == 0 {
			for i := range want {
				if twinOf(want, i) >= 0 {
					bothApart++
					break
				}
			}
		}
		for _, p := range joint {
			switch {
			case p.HostHi != 0:
				bothRange++
			case p.Host == 0:
				bothEphemeral++
			default:
				bothExact++
			}
		}
		for _, p := range want {
			switch {
			case p.HostHi != 0:
				rangeYes++
			case p.Host == 0:
				ephemeralYes++
			}
			if p.HostIP != "" {
				ipYes++
			}
		}
	})
	if !full {
		return
	}
	for name, n := range map[string]int{"pairable": yes, "not pairable": no, "not pairable, same length": noSameLen,
		"pairable with overlapping ranges": overlapYes, "pairable range": rangeYes,
		"pairable ephemeral": ephemeralYes, "pairable host IP": ipYes, "live 0.0.0.0 and :: pair": mergedPairs,
		"live port on tcp and udp": bothProtos, "live port on two host IPs": twoIPs,
		"0.0.0.0 and :: on one exact port": bothExact, "0.0.0.0 and :: on one range port": bothRange,
		"0.0.0.0 and :: on one ephemeral port": bothEphemeral, "0.0.0.0 and :: on two ports": bothApart,
		"0.0.0.0 and :: wanted, one there": oneFamily} {
		if n < 20 {
			t.Errorf("generator: %s: %d cases, want at least 20", name, n)
		}
	}
}
