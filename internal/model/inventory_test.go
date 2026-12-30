package model

import (
	"fmt"
	"testing"
)

// TestLinkUsage pins who uses each image, volume and network, that bind
// mounts are not volumes, and that a builtin network is never unused.
func TestLinkUsage(t *testing.T) {
	inv := HostInventory{
		Containers: []InvContainer{
			{Name: "web", ImageID: "sha256:a", Volumes: []string{"data", "bind:/srv"}, Networks: []string{"shop_default", "bridge"}},
			{Name: "old", ImageID: "sha256:b", Networks: []string{"gone_default"}},
			{Name: "api", ImageID: "sha256:a", Volumes: []string{"data"}, Networks: []string{"shop_default"}},
		},
		Images:   []InvImage{{ID: "sha256:b"}, {ID: "sha256:a"}, {ID: "sha256:c"}},
		Volumes:  []InvVolume{{Name: "spare"}, {Name: "data"}},
		Networks: []InvNetwork{{Name: "bridge", Builtin: true}, {Name: "shop_default"}, {Name: "idle"}},
	}
	inv.LinkUsage()

	var got []string
	for _, c := range inv.Containers {
		got = append(got, c.Name)
	}
	if fmt.Sprint(got) != "[api old web]" {
		t.Errorf("containers sorted = %v, want [api old web]", got)
	}
	got = nil
	for _, i := range inv.Images {
		got = append(got, fmt.Sprintf("%s %v %v", i.ID, i.UsedBy, i.Unused))
	}
	if fmt.Sprint(got) != "[sha256:a [api web] false sha256:b [old] false sha256:c [] true]" {
		t.Errorf("images = %v", got)
	}
	got = nil
	for _, v := range inv.Volumes {
		got = append(got, fmt.Sprintf("%s %v %v", v.Name, v.UsedBy, v.Unused))
	}
	if fmt.Sprint(got) != "[data [api web] false spare [] true]" {
		t.Errorf("volumes = %v", got)
	}
	got = nil
	for _, n := range inv.Networks {
		got = append(got, fmt.Sprintf("%s %v %v", n.Name, n.UsedBy, n.Unused))
	}
	if fmt.Sprint(got) != "[bridge [web] false idle [] true shop_default [api web] false]" {
		t.Errorf("networks = %v", got)
	}
}

// TestBuiltinNetworkNeverUnused: docker keeps bridge, host and none whether
// or not a container attaches to them.
func TestBuiltinNetworkNeverUnused(t *testing.T) {
	inv := HostInventory{Networks: []InvNetwork{{Name: "host", Builtin: true}}}
	inv.LinkUsage()
	if inv.Networks[0].Unused {
		t.Errorf("builtin host network unused with no containers: %+v", inv.Networks[0])
	}
}
