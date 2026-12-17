package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"

	"github.com/brendatamaar/arcana/internal/runtime"
)

// limits bound the startup work. The Helm startup probe is computed from them and from startupWorkers.
type limits struct {
	list     time.Duration // listing networks and checking the proxy image
	proxy    time.Duration // one try to restart one proxy
	check    time.Duration // asking Docker whether it still answers
	pruneAll time.Duration // the whole cleanup
	pruneOne time.Duration // the leftovers of one sandbox
}

var defaultLimits = limits{list: 15 * time.Second, proxy: 20 * time.Second, check: 5 * time.Second, pruneAll: 20 * time.Second, pruneOne: 10 * time.Second}

const startupWorkers = 4

func (d *Driver) managedFilter(labels ...string) client.Filters {
	return make(client.Filters).Add("label", append([]string{"arcana.managed=true", "arcana.instance=" + d.config.InstallID}, labels...)...)
}

// RestoreProxies replaces the egress proxy of every kept sandbox with an allowlist network: the
// control tokens ended with the previous process. It checks what all proxies share before it removes
// the first one. The proxies restart in two rounds, and the second one, for those that failed, starts
// only after the whole first one. After a round with a failure Docker must still answer: otherwise the
// cause is shared, and the error means that no sandbox may end because of it. Proxies may be missing
// then; the next start restores them.
func (d *Driver) RestoreProxies(ctx context.Context, keep map[string]bool) (int, map[string]error, error) {
	listCtx, cancel := context.WithTimeout(ctx, d.limits.list)
	defer cancel()
	networks, err := d.client.NetworkList(listCtx, client.NetworkListOptions{Filters: d.managedFilter()})
	if err != nil {
		return 0, nil, fmt.Errorf("listing sandbox networks: %w", err)
	}
	if len(networks.Items) > maxManaged {
		return 0, nil, errors.New("managed network limit exceeded")
	}
	labels := make(map[string]map[string]string)
	for _, network := range networks.Items {
		id := network.Labels["arcana.sandbox_id"]
		if keep[id] && d.ownsResource(network.Labels, id) && network.Name == sandboxName(id)+"-net" {
			labels[id] = network.Labels
		}
	}
	if len(labels) == 0 {
		return 0, nil, nil
	}
	if d.config.Network == nil {
		return 0, nil, errors.New("proxy configuration required to restore allowlist sandboxes")
	}
	image := d.config.Network.ProxyImage
	if _, err = d.client.ImageInspect(listCtx, image); errdefs.IsNotFound(err) {
		return 0, nil, fmt.Errorf("proxy image %s (network.proxy_image) is not in Docker; pull or build it and start again. No sandbox was changed", image)
	} else if err != nil {
		return 0, nil, fmt.Errorf("checking proxy image %s: %w", image, err)
	}
	failed := d.restoreRound(ctx, labels, slices.Collect(maps.Keys(labels)))
	if len(failed) > 0 {
		if err = d.stillAnswers(ctx, failed); err != nil {
			return 0, nil, err
		}
		if failed = d.restoreRound(ctx, labels, slices.Collect(maps.Keys(failed))); len(failed) > 0 {
			if err = d.stillAnswers(ctx, failed); err != nil {
				return 0, nil, err
			}
		}
	}
	return len(labels), failed, nil
}

// restoreRound tries each of these proxies once and returns after the last one.
func (d *Driver) restoreRound(ctx context.Context, labels map[string]map[string]string, ids []string) map[string]error {
	var mu sync.Mutex
	failed := make(map[string]error)
	var group errgroup.Group
	group.SetLimit(startupWorkers)
	for _, id := range ids {
		group.Go(func() error {
			if err := d.restoreProxy(ctx, id, labels[id]); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed[id] = err
			}
			return nil
		})
	}
	_ = group.Wait()
	return failed
}

// stillAnswers tells a broken proxy from a Docker that does not work. It lists containers, because the
// daemon may still answer a plain ping when it can do nothing else. Any error counts as no answer.
func (d *Driver) stillAnswers(ctx context.Context, failed map[string]error) error {
	checkCtx, cancel := context.WithTimeout(ctx, d.limits.check)
	defer cancel()
	_, err := d.client.ContainerList(checkCtx, client.ContainerListOptions{All: true, Limit: 1, Filters: d.managedFilter()})
	if ctx.Err() != nil {
		return ctx.Err() // the server is stopping
	}
	if err != nil {
		return fmt.Errorf("%d not ready and Docker stopped answering, so no sandbox was ended: %w", len(failed), err)
	}
	return nil
}

func (d *Driver) restoreProxy(ctx context.Context, id string, labels map[string]string) error {
	subnet, err := netip.ParsePrefix(labels["arcana.subnet"])
	if err != nil {
		return err
	}
	var allow []string
	if err = json.Unmarshal([]byte(labels["arcana.allow"]), &allow); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, d.limits.proxy)
	defer cancel()
	return d.restartProxy(ctx, id, subnet, allow)
}

// leftover is what exists of one sandbox that nothing owns.
type leftover struct{ volume, network, proxy bool }

// PruneOrphans removes only this installation's unreferenced labelled resources. It runs before
// request admission, so the keep set cannot race with creation. It skips a busy sandbox completely:
// its destroy is still running or will be retried. What cannot be removed is reported as
// runtime.Leftovers and does not stop the rest.
func (d *Driver) PruneOrphans(ctx context.Context, keep, busy map[string]bool) error {
	ctx, cancel := context.WithTimeout(ctx, d.limits.pruneAll)
	defer cancel()
	found, err := d.listLeftovers(ctx)
	if err != nil {
		return runtime.Leftovers{Err: err}
	}
	var mu sync.Mutex
	var errs []error
	var group errgroup.Group
	group.SetLimit(startupWorkers)
	for _, id := range slices.Sorted(maps.Keys(found)) {
		if keep[id] || busy[id] {
			continue
		}
		group.Go(func() error {
			one, done := context.WithTimeout(ctx, d.limits.pruneOne)
			defer done()
			if err := d.pruneSandbox(one, id, *found[id]); err != nil {
				mu.Lock()
				defer mu.Unlock()
				errs = append(errs, fmt.Errorf("sandbox %s: %w", id, err))
			}
			return nil
		})
	}
	_ = group.Wait()
	if len(errs) > 0 {
		return runtime.Leftovers{Err: errors.Join(errs...)}
	}
	return nil
}

// listLeftovers finds every volume, network and proxy of this installation by sandbox ID.
func (d *Driver) listLeftovers(ctx context.Context) (map[string]*leftover, error) {
	found := make(map[string]*leftover)
	at := func(id string) *leftover {
		if found[id] == nil {
			found[id] = &leftover{}
		}
		return found[id]
	}
	volumes, err := d.client.VolumeList(ctx, client.VolumeListOptions{Filters: d.managedFilter()})
	if err != nil {
		return nil, fmt.Errorf("listing volumes: %w", err)
	}
	if len(volumes.Items) > maxManaged {
		return nil, errors.New("managed volume limit exceeded")
	}
	for _, volume := range volumes.Items {
		id := volume.Labels["arcana.sandbox_id"]
		if d.ownsResource(volume.Labels, id) && volume.Name == sandboxName(id)+"-ws" {
			at(id).volume = true
		}
	}
	networks, err := d.client.NetworkList(ctx, client.NetworkListOptions{Filters: d.managedFilter()})
	if err != nil {
		return nil, fmt.Errorf("listing networks: %w", err)
	}
	if len(networks.Items) > maxManaged {
		return nil, errors.New("managed network limit exceeded")
	}
	for _, network := range networks.Items {
		id := network.Labels["arcana.sandbox_id"]
		if d.ownsResource(network.Labels, id) && network.Name == sandboxName(id)+"-net" {
			at(id).network = true
		}
	}
	if d.config.Network == nil {
		return found, nil
	}
	proxies, err := d.client.ContainerList(ctx, client.ContainerListOptions{All: true, Limit: maxManaged + 1, Filters: d.managedFilter("arcana.proxy=true")})
	if err != nil {
		return nil, fmt.Errorf("listing proxies: %w", err)
	}
	if len(proxies.Items) > maxManaged {
		return nil, errors.New("proxy count exceeds cap")
	}
	for _, proxy := range proxies.Items {
		id := proxy.Labels["arcana.sandbox_id"]
		if proxy.Labels["arcana.proxy"] == "true" && d.ownsResource(proxy.Labels, id) {
			at(id).proxy = true
		}
	}
	return found, nil
}

// pruneSandbox stops at the first error, so nothing is removed from under a container that exists.
func (d *Driver) pruneSandbox(ctx context.Context, id string, found leftover) error {
	if found.network || found.proxy {
		if _, err := d.removeNetwork(ctx, id, true, nil); err != nil {
			return fmt.Errorf("removing its network: %w", err)
		}
		if found.network && d.config.OnOrphan != nil {
			d.config.OnOrphan("network")
		}
	}
	if !found.volume {
		return nil
	}
	if _, err := d.client.VolumeRemove(ctx, sandboxName(id)+"-ws", client.VolumeRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("removing its workspace: %w", err)
	}
	if d.config.OnOrphan != nil {
		d.config.OnOrphan("volume")
	}
	return nil
}

// ownsResource reports whether the labels say that a resource belongs to this sandbox of this
// installation.
func (d *Driver) ownsResource(labels map[string]string, id string) bool {
	return validSandboxID(id) && labels["arcana.managed"] == "true" && labels["arcana.instance"] == d.config.InstallID && labels["arcana.sandbox_id"] == id
}
