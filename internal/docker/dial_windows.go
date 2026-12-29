package docker

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	pipePrefix    = `\\.\pipe\` // the dot means this machine
	defaultSocket = pipePrefix + "docker_engine"
	pipeRetry     = 10 * time.Millisecond
)

// localPath accepts only addresses on this machine.
func localPath(host string) (string, bool) {
	if path, ok := strings.CutPrefix(host, "unix://"); ok {
		return path, path != ""
	}
	path, ok := strings.CutPrefix(host, "npipe://")
	path = strings.ReplaceAll(path, "/", `\`)
	return path, ok && len(path) > len(pipePrefix) && strings.HasPrefix(path, pipePrefix)
}

func dial(ctx context.Context, path string) (net.Conn, error) {
	if !strings.HasPrefix(path, pipePrefix) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	for {
		// The last flags stop the server from acting as this user.
		h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_ANONYMOUS, 0)
		if err == nil {
			return pipe{os.NewFile(uintptr(h), path)}, nil
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, &os.PathError{Op: "open", Path: path, Err: err}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pipeRetry):
		}
	}
}

// pipe makes a named pipe usable as a connection. Since Go 1.25, os.File
// supports deadlines and simultaneous reads and writes on such handles.
type pipe struct{ *os.File }

func (p pipe) LocalAddr() net.Addr  { return pipeAddr(p.Name()) }
func (p pipe) RemoteAddr() net.Addr { return pipeAddr(p.Name()) }

type pipeAddr string

func (pipeAddr) Network() string  { return "pipe" }
func (a pipeAddr) String() string { return string(a) }
