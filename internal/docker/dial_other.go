//go:build !windows

package docker

import (
	"context"
	"net"
	"strings"
)

const defaultSocket = "/var/run/docker.sock"

// localPath accepts only addresses on this machine.
func localPath(host string) (string, bool) {
	path, ok := strings.CutPrefix(host, "unix://")
	return path, ok && path != ""
}

func dial(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}
