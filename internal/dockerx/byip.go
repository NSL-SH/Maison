package dockerx

import (
	"context"
	"net"
	"strings"

	"github.com/docker/docker/api/types/network"
)

// ContainerNameByIP returns the name of the container that holds ip on one of the
// networks whose subnet contains it, "" when none does. For the audit trail: a request
// that reached Maison without the gate came from some container on the shared network,
// and its address alone is forgotten as soon as that container is recreated.
//
// By network rather than by container list: a box runs dozens of containers and
// listing them all took over two seconds on holyhorse, while a settings write waits on
// this. The networks are listed (cheap: no containers in the answer) and only the one
// or two whose subnet holds ip are inspected.
func (c *Client) ContainerNameByIP(ctx context.Context, ip string) (string, error) {
	addr := net.ParseIP(ip)
	if addr == nil {
		return "", nil
	}
	nets, err := c.cli.NetworkList(ctx, network.ListOptions{})
	if err != nil {
		return "", err
	}
	for _, n := range nets {
		if !subnetHolds(n.IPAM, addr) {
			continue
		}
		full, err := c.cli.NetworkInspect(ctx, n.ID, network.InspectOptions{})
		if err != nil {
			return "", err
		}
		if name := endpointByIP(full.Containers, ip); name != "" {
			return name, nil
		}
	}
	return "", nil
}

func subnetHolds(ipam network.IPAM, addr net.IP) bool {
	for _, c := range ipam.Config {
		if _, sub, err := net.ParseCIDR(c.Subnet); err == nil && sub.Contains(addr) {
			return true
		}
	}
	return false
}

// endpointByIP finds the endpoint whose address (CIDR form, "172.19.0.16/16") is ip.
func endpointByIP(eps map[string]network.EndpointResource, ip string) string {
	for _, ep := range eps {
		for _, a := range []string{ep.IPv4Address, ep.IPv6Address} {
			if a != "" && strings.SplitN(a, "/", 2)[0] == ip {
				return ep.Name
			}
		}
	}
	return ""
}
