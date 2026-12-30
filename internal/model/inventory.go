package model

import (
	"errors"
	"slices"
	"sort"
	"time"
)

// Owner says whose a container on a host is.
type Owner string

const (
	OwnerApp        Owner = "app"        // a config app of the host
	OwnerDraft      Owner = "draft"      // a draft seagull owns
	OwnerPreview    Owner = "preview"    // a branch preview
	OwnerCompose    Owner = "compose"    // another compose project
	OwnerStandalone Owner = "standalone" // no compose project at all
)

// ErrInventoryUnsupported is returned for a host whose runtime cannot list
// its containers, images, volumes and networks.
var ErrInventoryUnsupported = errors.New("host inventory not available for this runtime")

// ErrNoHost is returned for a host the controller does not know.
var ErrNoHost = errors.New("no such host")

// HostInventory is everything on one host: every container in any state, and
// the images, volumes and networks, with who uses each. It never carries an
// env value or a label (user labels can hold anything), and bind mounts show
// only their destination: their sources are host paths.
type HostInventory struct {
	Host       string         `json:"host"`
	At         time.Time      `json:"at"`
	Containers []InvContainer `json:"containers"`
	Images     []InvImage     `json:"images"`
	Volumes    []InvVolume    `json:"volumes"`
	Networks   []InvNetwork   `json:"networks"`
}

// InvContainer is one container. Project and Service are its compose labels
// ("" for a standalone one). OwnerName is the app, draft or preview name, or
// the compose project. Volumes lists named volumes by name and binds as
// "bind:<destination>".
type InvContainer struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Image     string    `json:"image"`
	ImageID   string    `json:"imageId"`
	State     string    `json:"state"`
	Health    string    `json:"health"`
	Project   string    `json:"project"`
	Service   string    `json:"service"`
	Owner     Owner     `json:"owner"`
	OwnerName string    `json:"ownerName"`
	Ports     []Port    `json:"ports"`
	StartedAt time.Time `json:"startedAt"`
	Networks  []string  `json:"networks"`
	Volumes   []string  `json:"volumes"`
}

// InvImage is one image. UsedBy lists the containers (any state) running it.
// Update is set when the controller's last update check found a newer version
// of one of its tags. Size is in bytes.
type InvImage struct {
	ID      string    `json:"id"`
	Tags    []string  `json:"tags"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created"`
	UsedBy  []string  `json:"usedBy,omitempty"`
	Unused  bool      `json:"unused"`
	Update  bool      `json:"update"`
}

// InvVolume is one volume. Size is in bytes, -1 when the daemon gives none.
// Created is zero when docker does not tell it, and from an older daemon.
type InvVolume struct {
	Name    string    `json:"name"`
	Driver  string    `json:"driver"`
	Project string    `json:"project"`
	Size    int64     `json:"size"`
	Created time.Time `json:"created,omitzero"`
	UsedBy  []string  `json:"usedBy,omitempty"`
	Unused  bool      `json:"unused"`
}

// InvNetwork is one network. A builtin one (bridge, host, none) is never
// unused: docker keeps it whether or not anything attaches. Created is as in
// InvVolume.
type InvNetwork struct {
	Name    string    `json:"name"`
	Driver  string    `json:"driver"`
	Project string    `json:"project"`
	Builtin bool      `json:"builtin"`
	Created time.Time `json:"created,omitzero"`
	UsedBy  []string  `json:"usedBy,omitempty"`
	Unused  bool      `json:"unused"`
}

// LinkUsage sorts the lists and fills UsedBy and Unused of the images,
// volumes and networks from the containers. Runtimes call it after they list
// their objects, so every runtime computes usage the same way.
func (h *HostInventory) LinkUsage() {
	sort.Slice(h.Containers, func(i, j int) bool { return h.Containers[i].Name < h.Containers[j].Name })
	sort.Slice(h.Images, func(i, j int) bool { return h.Images[i].ID < h.Images[j].ID })
	sort.Slice(h.Volumes, func(i, j int) bool { return h.Volumes[i].Name < h.Volumes[j].Name })
	sort.Slice(h.Networks, func(i, j int) bool { return h.Networks[i].Name < h.Networks[j].Name })

	for i := range h.Images {
		img := &h.Images[i]
		img.UsedBy = nil
		for _, c := range h.Containers {
			if c.ImageID == img.ID {
				img.UsedBy = append(img.UsedBy, c.Name)
			}
		}
		img.Unused = len(img.UsedBy) == 0
	}
	for i := range h.Volumes {
		v := &h.Volumes[i]
		v.UsedBy = nil
		for _, c := range h.Containers {
			if containsString(c.Volumes, v.Name) {
				v.UsedBy = append(v.UsedBy, c.Name)
			}
		}
		v.Unused = len(v.UsedBy) == 0
	}
	for i := range h.Networks {
		n := &h.Networks[i]
		n.UsedBy = nil
		for _, c := range h.Containers {
			if containsString(c.Networks, n.Name) {
				n.UsedBy = append(n.UsedBy, c.Name)
			}
		}
		n.Unused = len(n.UsedBy) == 0 && !n.Builtin
	}
}

// Clone copies the inventory, lists included, so a caller may change its copy
// without changing another reader's.
func (h HostInventory) Clone() HostInventory {
	out := h
	out.Containers = slices.Clone(h.Containers)
	for i := range out.Containers {
		c := &out.Containers[i]
		c.Ports = slices.Clone(c.Ports)
		c.Networks = slices.Clone(c.Networks)
		c.Volumes = slices.Clone(c.Volumes)
	}
	out.Images = slices.Clone(h.Images)
	for i := range out.Images {
		img := &out.Images[i]
		img.Tags = slices.Clone(img.Tags)
		img.UsedBy = slices.Clone(img.UsedBy)
	}
	out.Volumes = slices.Clone(h.Volumes)
	for i := range out.Volumes {
		out.Volumes[i].UsedBy = slices.Clone(out.Volumes[i].UsedBy)
	}
	out.Networks = slices.Clone(h.Networks)
	for i := range out.Networks {
		out.Networks[i].UsedBy = slices.Clone(out.Networks[i].UsedBy)
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
