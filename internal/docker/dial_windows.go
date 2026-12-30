package docker

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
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
			return &pipe{handle: h, path: path}, nil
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

// pipe is a connection over a named pipe. An os.File would do, but it has a
// data race when it is read and written at the same time, as HTTP does.
type pipe struct {
	handle windows.Handle
	path   string

	mu     sync.Mutex // guards closed, and starting an operation against Close
	closed bool
	active sync.WaitGroup
}

func (p *pipe) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	n, err := p.do(b, windows.ReadFile)
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || err == nil && n == 0 {
		return n, io.EOF
	}
	return n, err
}

func (p *pipe) Write(b []byte) (int, error) {
	total := 0
	for total < len(b) {
		n, err := p.do(b[total:], windows.WriteFile)
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

// do starts an operation and waits until it finishes or Close cancels it.
func (p *pipe) do(b []byte, start func(windows.Handle, []byte, *uint32, *windows.Overlapped) error) (int, error) {
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = windows.CloseHandle(event) }()
	o := &windows.Overlapped{HEvent: event}
	// Windows uses both until the operation is over.
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(o)
	pin.Pin(&b[0])

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, net.ErrClosed
	}
	p.active.Add(1)
	defer p.active.Done()
	var n uint32 // must not be nil: the race detector reads it
	err = start(p.handle, b, &n, o)
	p.mu.Unlock()

	if err == nil || errors.Is(err, windows.ERROR_IO_PENDING) {
		err = windows.GetOverlappedResult(p.handle, o, &n, true)
	}
	if errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
		err = net.ErrClosed
	}
	return int(n), err
}

func (p *pipe) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return net.ErrClosed
	}
	p.closed = true
	_ = windows.CancelIoEx(p.handle, nil) // fails if nothing is in progress
	p.mu.Unlock()
	p.active.Wait()
	return windows.CloseHandle(p.handle)
}

func (p *pipe) LocalAddr() net.Addr  { return pipeAddr(p.path) }
func (p *pipe) RemoteAddr() net.Addr { return pipeAddr(p.path) }

// Deadlines are not needed: the HTTP client closes the connection instead.
func (p *pipe) SetDeadline(time.Time) error      { return os.ErrNoDeadline }
func (p *pipe) SetReadDeadline(time.Time) error  { return os.ErrNoDeadline }
func (p *pipe) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }

type pipeAddr string

func (pipeAddr) Network() string  { return "pipe" }
func (a pipeAddr) String() string { return string(a) }
