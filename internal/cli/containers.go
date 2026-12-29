package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/gajendrarahul/porthook/internal/docker"
	"github.com/gajendrarahul/porthook/internal/ports"
)

const composeProjectLabel = "com.docker.compose.project"

// containerSource presents a Docker client as a ports.ContainerSource.
type containerSource struct{ client *docker.Client }

// NewContainerSource connects the ports service to Docker.
func NewContainerSource(c *docker.Client) ports.ContainerSource { return containerSource{c} }

func (s containerSource) Published(ctx context.Context) ([]ports.PublishedPort, error) {
	containers, err := s.client.Containers(ctx)
	if errors.Is(err, docker.ErrNotFound) {
		return nil, fmt.Errorf("%w: %w", ports.ErrNoDocker, err)
	}
	if err != nil {
		return nil, err
	}
	return publishedPorts(containers), nil
}

func (s containerSource) Stop(ctx context.Context, id string, timeout time.Duration) error {
	return s.client.Stop(ctx, id, timeout)
}

func publishedPorts(containers []docker.Container) []ports.PublishedPort {
	var out []ports.PublishedPort
	for _, c := range containers {
		info := ports.Container{ID: c.ID, Name: c.ID[:min(12, len(c.ID))], Image: c.Image, Project: c.Labels[composeProjectLabel]}
		if len(c.Names) > 0 {
			info.Name = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, p := range c.Ports {
			protocol := ports.Protocol(p.Type)
			if p.PublicPort == 0 || protocol != ports.TCP && protocol != ports.UDP {
				continue
			}
			addr, err := netip.ParseAddr(p.IP)
			if err != nil {
				addr = netip.IPv4Unspecified() // an empty address means all
			}
			out = append(out, ports.PublishedPort{
				Container: info, Protocol: protocol, Address: addr.Unmap(), Port: p.PublicPort, ContainerPort: p.PrivatePort,
			})
		}
	}
	return out
}
