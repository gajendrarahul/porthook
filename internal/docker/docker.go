// Package docker is a small client for the parts of the Docker Engine API that
// Porthook uses: ping, list containers and stop a container.
package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

// Reasons why Docker cannot be used.
var (
	ErrNotFound   = errors.New("docker is not installed or not running")
	ErrNotRunning = errors.New("docker is not running")
	ErrPermission = errors.New("no permission to use docker (is your user in the docker group?)")
	ErrEndpoint   = errors.New("only local Docker sockets are supported")
)

// windowsRefused is WSAECONNREFUSED, which package syscall does not translate.
const windowsRefused = syscall.Errno(10061)

const (
	maxResponseSize = 16 << 20
	// stopGrace is how long to wait for Docker's answer beyond the time it
	// gives the container.
	stopGrace = 15 * time.Second
)

var versionPattern = regexp.MustCompile(`^\d{1,3}\.\d{1,3}$`)

// Container is a running container.
type Container struct {
	ID     string
	Names  []string
	Image  string
	Labels map[string]string
	Ports  []Port
}

// Port is a container port. PublicPort is 0 if it is not published.
type Port struct {
	IP          string
	PrivatePort uint16
	PublicPort  uint16
	Type        string
}

// Client talks to the local Docker daemon. The zero value is not usable.
type Client struct {
	lookupEnv func(string) (string, bool)
	home      func() (string, error)
}

// New returns a client that finds the daemon as Docker's own CLI does. It does
// not connect until it is used.
func New(lookupEnv func(string) (string, bool), home func() (string, error)) *Client {
	return &Client{lookupEnv, home}
}

// Containers lists running containers.
func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.close()
	var out []Container
	if err := conn.do(ctx, http.MethodGet, "/containers/json", &out); err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	return out, nil
}

// Stop asks a container to exit. Docker ends it by force once timeout has
// passed. Stopping a container that has already stopped is not an error.
func (c *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	seconds := int64((timeout + time.Second - 1) / time.Second)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second+stopGrace)
	defer cancel()
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.close()
	path := "/containers/" + url.PathEscape(id) + "/stop?t=" + strconv.FormatInt(seconds, 10)
	if err := conn.do(ctx, http.MethodPost, path, nil); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	return nil
}

type connection struct {
	http    *http.Client
	version string
}

func (c *Client) connect(ctx context.Context) (*connection, error) {
	socket, explicit, err := c.socket()
	if err != nil {
		return nil, err
	}
	conn := &connection{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx, socket)
		},
	}}}
	resp, err := conn.send(ctx, http.MethodGet, "/_ping")
	if err != nil {
		conn.close()
		switch {
		case errors.Is(err, fs.ErrNotExist) && explicit:
			return nil, fmt.Errorf("%w: %s does not exist", ErrNotRunning, socket)
		case errors.Is(err, fs.ErrNotExist):
			return nil, ErrNotFound
		case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, windowsRefused):
			return nil, ErrNotRunning
		case errors.Is(err, fs.ErrPermission):
			return nil, ErrPermission
		}
		return nil, fmt.Errorf("connect to docker: %w", err)
	}
	drain(resp)
	conn.version = resp.Header.Get("Api-Version")
	if resp.StatusCode != http.StatusOK || !versionPattern.MatchString(conn.version) {
		conn.close()
		return nil, fmt.Errorf("unexpected answer from %s (%s)", socket, resp.Status)
	}
	return conn, nil
}

// do uses the daemon's own API version. The few fields read here have been
// stable across versions.
func (c *connection) do(ctx context.Context, method, path string, out any) error {
	resp, err := c.send(ctx, method, "/v"+c.version+path)
	if err != nil {
		return err
	}
	defer drain(resp)
	body := io.LimitReader(resp.Body, maxResponseSize)
	if resp.StatusCode >= 400 {
		var e struct{ Message string }
		if json.NewDecoder(body).Decode(&e) != nil || e.Message == "" {
			e.Message = resp.Status
		}
		return fmt.Errorf("docker: %s", e.Message)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(body).Decode(out)
}

func (c *connection) send(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	return c.http.Do(req)
}

func (c *connection) close() { c.http.CloseIdleConnections() }

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseSize))
	_ = resp.Body.Close()
}

// socket finds the daemon: DOCKER_HOST, then the chosen context, then the
// default. explicit reports whether the user configured it.
func (c *Client) socket() (path string, explicit bool, err error) {
	if host, _ := c.lookupEnv("DOCKER_HOST"); host != "" {
		path, err = endpointPath(host)
		return path, true, err
	}
	dir, _ := c.lookupEnv("DOCKER_CONFIG")
	if dir == "" {
		home, err := c.home()
		if err != nil {
			return defaultSocket, false, nil // no home means no contexts
		}
		dir = filepath.Join(home, ".docker")
	}
	name, _ := c.lookupEnv("DOCKER_CONTEXT")
	if name == "" {
		var cfg struct{ CurrentContext string }
		if err := readJSON(filepath.Join(dir, "config.json"), &cfg); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", false, fmt.Errorf("read docker configuration: %w", err)
		}
		name = cfg.CurrentContext
	}
	if name == "" || name == "default" {
		return defaultSocket, false, nil
	}

	sum := sha256.Sum256([]byte(name))
	var meta struct {
		Endpoints map[string]struct{ Host string }
	}
	if err := readJSON(filepath.Join(dir, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json"), &meta); err != nil {
		return "", true, fmt.Errorf("read docker context %q: %w", name, err)
	}
	path, err = endpointPath(meta.Endpoints["docker"].Host)
	return path, true, err
}

func endpointPath(host string) (string, error) {
	path, ok := localPath(host)
	if !ok {
		// The address may contain a password, so it is not repeated.
		return "", ErrEndpoint
	}
	return path, nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
