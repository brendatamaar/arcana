package docker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/brendatamaar/arcana/internal/netpolicy"
	"github.com/brendatamaar/arcana/internal/runtime"
)

// NetworkConfig supplies operator-controlled networking and decision event sinks.
type NetworkConfig struct {
	SubnetPool   string
	SubnetPrefix int
	ProxyImage   string
	ProxyDNS     []string
	DataDir      string
	OnDecision   func(netpolicy.Decision)
	OnDropped    func(uint64)
}

type networkState struct {
	id     string
	subnet netip.Prefix
	token  string
}

func (d *Driver) createNetwork(ctx context.Context, spec runtime.Spec) (*networkState, error) {
	if d.config.Network == nil {
		return nil, runtime.Invalid{Field: "allowlist networking is not configured"}
	}
	networks, err := d.client.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, err
	}
	if len(networks.Items) > 10000 {
		return nil, errors.New("too many Docker networks")
	}
	used := make([]netip.Prefix, 0, len(networks.Items))
	for _, item := range networks.Items {
		for _, ipam := range item.IPAM.Config {
			if prefix, err := netip.ParsePrefix(ipam.Subnet.String()); err == nil {
				used = append(used, prefix)
			}
		}
	}
	pool, err := netip.ParsePrefix(d.config.Network.SubnetPool)
	if err != nil {
		return nil, err
	}
	subnet, err := netpolicy.Allocate(pool, d.config.Network.SubnetPrefix, used)
	if err != nil {
		return nil, err
	}
	labels := d.labels(spec)
	allow, _ := json.Marshal(spec.NetworkAllow)
	labels["arcana.allow"] = string(allow)
	labels["arcana.subnet"] = subnet.String()
	result, err := d.client.NetworkCreate(ctx, sandboxName(spec.SandboxID)+"-net", client.NetworkCreateOptions{Driver: "bridge", Internal: true, IPAM: &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet}}}, Labels: labels})
	if err != nil {
		return nil, err
	}
	state, err := d.startProxy(ctx, spec.SandboxID, subnet, spec.NetworkAllow)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		return nil, errors.Join(err, d.removeProxy(cleanup, spec.SandboxID, nil), func() error {
			_, e := d.client.NetworkRemove(cleanup, result.ID, client.NetworkRemoveOptions{})
			return e
		}())
	}
	return state, nil
}

func address(subnet netip.Prefix, offset int) string {
	ip := subnet.Addr()
	for range offset {
		ip = ip.Next()
	}
	return ip.String()
}

func (d *Driver) startProxy(ctx context.Context, id string, subnet netip.Prefix, allow []string) (*networkState, error) {
	if err := d.removeProxy(ctx, id, nil); err != nil {
		return nil, err
	}
	cfg := d.config.Network
	if cfg == nil {
		return nil, errors.New("proxy configuration required to restore allowlist sandbox")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(secret)
	hash := sha256.Sum256([]byte(token))
	spec := runtime.Spec{SandboxID: id}
	labels := d.labels(spec)
	labels["arcana.proxy"] = "true"
	pids := int64(64)
	initProcess := true
	options := client.ContainerCreateOptions{Name: sandboxName(id) + "-proxy", Config: &container.Config{Image: cfg.ProxyImage, User: "1000:1000", Entrypoint: []string{"/arcana"}, Cmd: []string{"proxy"}, Env: []string{"ARCANA_PROXY_TOKEN_HASH=" + hex.EncodeToString(hash[:]), "ARCANA_PROXY_DNS=" + strings.Join(cfg.ProxyDNS, ",")}, Labels: labels}, HostConfig: &container.HostConfig{Runtime: d.config.OCIRuntime, ReadonlyRootfs: true, CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"}, Init: &initProcess, NetworkMode: "bridge", Tmpfs: map[string]string{"/tmp": "size=16m,nosuid,nodev", "/run/control": "size=4m,nosuid,nodev,uid=1000,gid=1000,mode=0700"}, Resources: container.Resources{Memory: 256 * megabyte, MemorySwap: 256 * megabyte, NanoCPUs: 500000000, PidsLimit: &pids}, LogConfig: container.LogConfig{Type: "none"}}}
	// The stable MAC and IP must be set at creation: Docker 28 ignores the MAC on
	// NetworkConnect, which left sandbox neighbour caches pointing at a dead MAC
	// after a proxy was recreated. EndpointsConfig replaces the implicit NetworkMode
	// attachment, so the outbound bridge is listed explicitly.
	networkName := sandboxName(id) + "-net"
	options.NetworkingConfig = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{"bridge": {}, networkName: {MacAddress: proxyMAC(subnet), IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr(address(subnet, 3))}}}}
	created, err := d.client.ContainerCreate(ctx, options)
	if err != nil {
		return nil, err
	}
	if _, err = d.client.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return nil, err
	}
	if err = d.verifyProxyEndpoint(ctx, created.ID, networkName, subnet); err != nil {
		return nil, errors.Join(err, d.removeProxy(ctx, id, nil))
	}
	state := &networkState{id: id, subnet: subnet, token: token}
	policy := netpolicy.Policy{SandboxID: id, Source: address(subnet, 2), Allow: allow}
	data, _ := json.Marshal(policy)
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		if err = d.control(ready, state, "PUT", "/policy", data, nil); err == nil {
			break
		}
		select {
		case <-ready.Done():
			return nil, fmt.Errorf("proxy readiness: %w", ready.Err())
		case <-d.config.Clock.After(50 * time.Millisecond):
		}
	}
	d.networkMu.Lock()
	d.networks[id] = state
	d.networkMu.Unlock()
	return state, nil
}

func (d *Driver) control(ctx context.Context, state *networkState, method, path string, body []byte, out any) error {
	return netpolicy.Control(ctx, func(c context.Context, req runtime.ExecRequest) (runtime.ExecSession, error) {
		return d.Exec(c, sandboxName(state.id)+"-proxy", req)
	}, state.token, method, path, body, out)
}

// DrainDecisions transfers bounded proxy decision batches to the injected sink.
func (d *Driver) DrainDecisions(ctx context.Context) error {
	d.networkMu.Lock()
	states := make([]*networkState, 0, len(d.networks))
	for _, state := range d.networks {
		states = append(states, state)
	}
	d.networkMu.Unlock()
	for _, state := range states {
		var batch struct {
			Events  []netpolicy.Decision `json:"events"`
			Dropped uint64               `json:"dropped"`
		}
		if err := d.control(ctx, state, "GET", "/decisions", nil, &batch); err != nil {
			return err
		}
		if len(batch.Events) > 1024 {
			return errors.New("proxy event batch exceeds cap")
		}
		if d.config.Network.OnDecision != nil {
			for _, event := range batch.Events {
				d.config.Network.OnDecision(event)
			}
		}
		if batch.Dropped > 0 && d.config.Network.OnDropped != nil {
			d.config.Network.OnDropped(batch.Dropped)
		}
	}
	return nil
}

func (d *Driver) removeProxy(ctx context.Context, id string, allow permission) error {
	name := sandboxName(id) + "-proxy"
	found, err := d.client.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	labels := found.Container.Config.Labels
	if !d.ownsResource(labels, id) || labels["arcana.proxy"] != "true" {
		return errors.New("proxy ownership mismatch")
	}
	if err = allow.ask(ctx, labels); err != nil {
		return fmt.Errorf("proxy not removed: %w", err)
	}
	_, err = d.client.ContainerRemove(ctx, found.Container.ID, client.ContainerRemoveOptions{Force: true})
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// errInUse means a container of the sandbox still exists, so its network must stay.
var errInUse = errors.New("a container of this sandbox still exists")

// unused confirms that no container of the sandbox exists, whatever its state, apart from its proxy.
// Docker itself protects a network only while a container on it is running: it deletes the network
// of a stopped or created one, which then cannot start. Any error means that nothing may be deleted.
func (d *Driver) unused(ctx context.Context, id string) error {
	result, err := d.client.ContainerList(ctx, client.ContainerListOptions{All: true, Limit: maxManaged + 1, Filters: make(client.Filters).Add("label", "arcana.managed=true", "arcana.instance="+d.config.InstallID, "arcana.sandbox_id="+id)})
	if err != nil {
		return fmt.Errorf("checking for containers of the sandbox: %w", err)
	}
	for _, item := range result.Items {
		if d.ownsResource(item.Labels, id) && item.Labels["arcana.proxy"] != "true" {
			return errInUse
		}
	}
	return nil
}

// removeNetwork removes the proxy and the network of a sandbox and reports whether it deleted a
// network. With check it removes neither while a container of the sandbox exists, and looks again
// immediately before the network goes.
func (d *Driver) removeNetwork(ctx context.Context, id string, check bool, allow permission) (bool, error) {
	name := sandboxName(id) + "-net"
	found, err := d.client.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	exists := err == nil
	if err != nil && !errdefs.IsNotFound(err) {
		return false, err
	}
	labels := found.Network.Labels
	if exists && !d.ownsResource(labels, id) {
		return false, errors.New("network ownership mismatch")
	}
	if exists && check {
		if err = d.unused(ctx, id); err != nil {
			return false, err
		}
	}
	// Asked here too, because forgetting the proxy below would end its event stream.
	if err = allow.ask(ctx, labels); err != nil {
		return false, fmt.Errorf("network not removed: %w", err)
	}
	d.networkMu.Lock()
	state := d.networks[id]
	delete(d.networks, id)
	d.networkMu.Unlock()
	if state != nil {
		if err = d.drainOne(ctx, state); err != nil {
			return false, err
		}
	}
	if err = d.removeProxy(ctx, id, allow); err != nil || !exists {
		return false, err
	}
	if check {
		if err = d.unused(ctx, id); err != nil {
			return false, err
		}
	}
	if err = allow.ask(ctx, labels); err != nil {
		return false, fmt.Errorf("network not removed: %w", err)
	}
	_, err = d.client.NetworkRemove(ctx, found.Network.ID, client.NetworkRemoveOptions{})
	if errdefs.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// drainOne flushes a final batch before destroying a healthy proxy.
func (d *Driver) drainOne(ctx context.Context, state *networkState) error {
	var batch struct {
		Events  []netpolicy.Decision `json:"events"`
		Dropped uint64               `json:"dropped"`
	}
	if err := d.control(ctx, state, "GET", "/decisions", nil, &batch); err != nil {
		return nil
	} // A stopped proxy must not block fail-closed destruction.
	if len(batch.Events) > 1024 {
		return errors.New("proxy event batch exceeds cap")
	}
	if batch.Dropped > 0 && d.config.Network != nil && d.config.Network.OnDropped != nil {
		d.config.Network.OnDropped(batch.Dropped)
	}
	if d.config.Network != nil && d.config.Network.OnDecision != nil {
		for _, event := range batch.Events {
			d.config.Network.OnDecision(event)
		}
	}
	return nil
}

func proxyMAC(subnet netip.Prefix) network.HardwareAddr {
	ip := netip.MustParseAddr(address(subnet, 3)).As4()
	return network.HardwareAddr{2, 66, ip[0], ip[1], ip[2], ip[3]}
}

// verifyProxyEndpoint fails closed unless Docker applied the stable MAC and IP.
func (d *Driver) verifyProxyEndpoint(ctx context.Context, containerID, networkName string, subnet netip.Prefix) error {
	found, err := d.client.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	endpoint := found.Container.NetworkSettings.Networks[networkName]
	if endpoint == nil || !bytes.Equal(endpoint.MacAddress, proxyMAC(subnet)) || endpoint.IPAddress.String() != address(subnet, 3) {
		return errors.New("docker did not apply the stable proxy MAC and IP")
	}
	return nil
}
