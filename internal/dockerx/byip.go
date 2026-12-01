package dockerx

import (
	"context"
	"strings"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
)

// ContainerNameByIP returns the name of the running container that holds ip on any of
// its networks, "" when none does. For the audit trail: a request that reached Maison
// without the gate came from some container on the shared network, and its address
// alone is forgotten as soon as that container is recreated.
func (c *Client) ContainerNameByIP(ctx context.Context, ip string) (string, error) {
	if ip == "" {
		return "", nil
	}
	list, err := c.cli.ContainerList(ctx, container.ListOptions{})
	if err != nil {
		return "", err
	}
	return nameByIP(list, ip), nil
}

func nameByIP(list []types.Container, ip string) string {
	for _, ct := range list {
		if ct.NetworkSettings == nil {
			continue
		}
		for _, n := range ct.NetworkSettings.Networks {
			if n != nil && (n.IPAddress == ip || n.GlobalIPv6Address == ip) {
				if len(ct.Names) > 0 {
					return strings.TrimPrefix(ct.Names[0], "/")
				}
				return ct.ID
			}
		}
	}
	return ""
}
