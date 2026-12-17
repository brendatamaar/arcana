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
)

// limits bound the startup work. The Helm startup probe is computed from them and from startupWorkers.
type limits struct {
	list  time.Duration // listing networks and checking the proxy image; for the sweep, each list
	proxy time.Duration // one try to restart one proxy
	check time.Duration // asking Docker whether it still answers
	// start bounds the requests before the one that starts a command. It is below the 10 seconds after
	// which a cancelled command counts as uncertain, so a command that never started ends as that.
	start time.Duration
}

var defaultLimits = limits{list: 15 * time.Second, proxy: 20 * time.Second, check: 5 * time.Second, start: 8 * time.Second}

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

// ownsResource reports whether the labels say that a resource belongs to this sandbox of this
// installation.
func (d *Driver) ownsResource(labels map[string]string, id string) bool {
	return validSandboxID(id) && labels["arcana.managed"] == "true" && labels["arcana.instance"] == d.config.InstallID && labels["arcana.sandbox_id"] == id
}
