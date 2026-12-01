package dockerx

import (
	"net"
	"testing"

	"github.com/docker/docker/api/types/network"
)

func TestSubnetHoldsAndEndpointByIP(t *testing.T) {
	pcs := network.IPAM{Config: []network.IPAMConfig{{Subnet: "172.19.0.0/16"}}}
	if !subnetHolds(pcs, net.ParseIP("172.19.0.16")) || subnetHolds(pcs, net.ParseIP("192.168.208.3")) {
		t.Error("subnetHolds")
	}
	eps := map[string]network.EndpointResource{
		"a": {Name: "maison-app", IPv4Address: "172.19.0.9/16"},
		"b": {Name: "maison", IPv4Address: "172.19.0.16/16"},
	}
	if got := endpointByIP(eps, "172.19.0.16"); got != "maison" {
		t.Errorf("endpointByIP = %q", got)
	}
	// A prefix of another address is not that address.
	if got := endpointByIP(eps, "172.19.0.1"); got != "" {
		t.Errorf("endpointByIP(prefix) = %q", got)
	}
}
