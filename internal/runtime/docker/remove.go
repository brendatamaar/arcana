package docker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/brendatamaar/arcana/internal/runtime"
)

// maxListed bounds how much of each list the sweep handles. Objects beyond it wait for a later pass.
// Docker cannot limit networks and volumes, so it still sends those lists whole.
const maxListed = 10000

// knownLabels are all labels of this version. A resource with another arcana.* label belongs to
// something this version does not know, so nothing may remove it as a leftover.
var knownLabels = []string{"arcana.managed", "arcana.instance", "arcana.sandbox_id", "arcana.pool", "arcana.proxy", "arcana.allow", "arcana.subnet"}

func unknownLabel(labels map[string]string) bool {
	for label := range labels {
		if strings.HasPrefix(label, "arcana.") && !slices.Contains(knownLabels, label) {
			return true
		}
	}
	return false
}

// permission is asked immediately before each delete. nil is a caller that owns the sandbox.
type permission func(context.Context) error

func (p permission) ask(ctx context.Context, labels map[string]string) error {
	if p == nil {
		return nil
	}
	if unknownLabel(labels) {
		return errors.New("it has a label that this version does not know")
	}
	return p(ctx)
}

// Reclaim removes what is left of a sandbox that nothing owns and returns the kinds it removed. It
// asks allow immediately before each delete. The first refusal or error ends it.
func (d *Driver) Reclaim(ctx context.Context, sandboxID string, allow func(context.Context) error) ([]string, error) {
	if !validSandboxID(sandboxID) {
		return nil, runtime.Invalid{Field: "sandbox_id"}
	}
	if allow == nil {
		return nil, errors.New("an ownership check is required")
	}
	return d.remove(ctx, sandboxID, allow)
}

// remove deletes the container, proxy, network and volume of one sandbox, in this order. It stops at
// the first error, so nothing goes from under a container that exists. Containers and networks are
// deleted by their immutable ID. Volumes have none, so they are never deleted with force: Docker then
// refuses while any container uses them. What is missing counts as removed before.
func (d *Driver) remove(ctx context.Context, sandboxID string, allow permission) (removed []string, err error) {
	name := sandboxName(sandboxID)
	inspected, err := d.inspect(ctx, name)
	var missing runtime.NotFound
	if err != nil && (inspected.Config != nil || !errors.As(err, &missing)) {
		return nil, err
	}
	if err == nil {
		labels := inspected.Config.Labels
		if labels["arcana.sandbox_id"] != sandboxID || labels["arcana.proxy"] != "" {
			return nil, runtime.NotFound{ID: name}
		}
		if err = allow.ask(ctx, labels); err != nil {
			return nil, fmt.Errorf("container not removed: %w", err)
		}
		if _, err = d.client.ContainerRemove(ctx, inspected.ID, client.ContainerRemoveOptions{Force: true}); err == nil {
			removed = append(removed, "container")
		} else if !errdefs.IsNotFound(err) {
			return nil, fmt.Errorf("destroying sandbox container: %w", err)
		}
	}
	d.cancelSessions(name)
	if d.config.Network != nil || allow != nil {
		gone, err := d.removeNetwork(ctx, sandboxID, true, allow)
		if err != nil {
			return removed, err
		}
		if gone {
			removed = append(removed, "network")
		}
	}
	workspace := name + "-ws"
	volume, err := d.client.VolumeInspect(ctx, workspace, client.VolumeInspectOptions{})
	if errdefs.IsNotFound(err) {
		return removed, nil
	}
	if err != nil {
		return removed, fmt.Errorf("inspecting workspace volume: %w", err)
	}
	if !d.ownsResource(volume.Volume.Labels, sandboxID) {
		return removed, runtime.NotFound{ID: name}
	}
	if err = allow.ask(ctx, volume.Volume.Labels); err != nil {
		return removed, fmt.Errorf("workspace not removed: %w", err)
	}
	if _, err = d.client.VolumeRemove(ctx, workspace, client.VolumeRemoveOptions{}); err == nil {
		removed = append(removed, "volume")
	} else if !errdefs.IsNotFound(err) {
		return removed, fmt.Errorf("removing workspace volume: %w", err)
	}
	return removed, nil
}

// ListManaged returns every sandbox ID that has a resource of this installation. If one resource of
// a sandbox is unclear, the sandbox is left out completely.
func (d *Driver) ListManaged(ctx context.Context) (runtime.Managed, error) {
	var result runtime.Managed
	sandboxes, unclear := make(map[string]bool), make(map[string]bool)
	add := func(kind string, labels map[string]string, names ...string) {
		if labels["arcana.instance"] != d.config.InstallID {
			return
		}
		id := labels["arcana.sandbox_id"]
		if d.determined(kind, labels, names) {
			sandboxes[id] = true
			return
		}
		unclear[id] = true
		result.Undetermined = append(result.Undetermined, kind+" "+strings.Join(names, ","))
	}
	ours := make(client.Filters).Add("label", "arcana.instance="+d.config.InstallID)

	containers, err := bounded(ctx, d, func(ctx context.Context) (client.ContainerListResult, error) {
		return d.client.ContainerList(ctx, client.ContainerListOptions{All: true, Limit: maxListed + 1, Filters: ours})
	})
	if err != nil {
		return runtime.Managed{}, fmt.Errorf("listing containers: %w", err)
	}
	networks, err := bounded(ctx, d, func(ctx context.Context) (client.NetworkListResult, error) {
		return d.client.NetworkList(ctx, client.NetworkListOptions{Filters: ours})
	})
	if err != nil {
		return runtime.Managed{}, fmt.Errorf("listing networks: %w", err)
	}
	volumes, err := bounded(ctx, d, func(ctx context.Context) (client.VolumeListResult, error) {
		return d.client.VolumeList(ctx, client.VolumeListOptions{Filters: ours})
	})
	if err != nil {
		return runtime.Managed{}, fmt.Errorf("listing volumes: %w", err)
	}
	result.Truncated = len(containers.Items) > maxListed || len(networks.Items) > maxListed || len(volumes.Items) > maxListed
	for _, item := range containers.Items[:min(len(containers.Items), maxListed)] {
		add("container", item.Labels, containerNames(item.Names)...)
	}
	for _, item := range networks.Items[:min(len(networks.Items), maxListed)] {
		add("network", item.Labels, item.Name)
	}
	for _, item := range volumes.Items[:min(len(volumes.Items), maxListed)] {
		add("volume", item.Labels, item.Name)
	}
	for id := range sandboxes {
		if !unclear[id] {
			result.SandboxIDs = append(result.SandboxIDs, id)
		}
	}
	slices.Sort(result.SandboxIDs)
	slices.Sort(result.Undetermined)
	return result, nil
}

// bounded gives one list its own time limit.
func bounded[T any](ctx context.Context, d *Driver, list func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, d.limits.list)
	defer cancel()
	return list(ctx)
}

func containerNames(names []string) []string {
	result := make([]string, len(names))
	for i, name := range names {
		result[i] = strings.TrimPrefix(name, "/")
	}
	return result
}

// determined reports whether the labels and the name of a resource agree on the sandbox it is for.
func (d *Driver) determined(kind string, labels map[string]string, names []string) bool {
	id := labels["arcana.sandbox_id"]
	want := sandboxName(id)
	switch proxy, isProxy := labels["arcana.proxy"]; {
	case isProxy && (proxy != "true" || kind != "container"):
		return false
	case isProxy:
		want += "-proxy"
	case kind == "network":
		want += "-net"
	case kind == "volume":
		want += "-ws"
	}
	return d.ownsResource(labels, id) && !unknownLabel(labels) && slices.Contains(names, want)
}
