//go:build dockertest

package cli

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/gajendrarahul/porthook/internal/docker"
	"github.com/gajendrarahul/porthook/internal/ports/osproc"
)

// TestRealContainer needs a local Docker daemon and the alpine image. It stops
// only the container that it creates. Run it with "make test-docker".
func TestRealContainer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()

	name := "porthook-test-" + port
	out, err := exec.Command("docker", "run", "-d", "--rm", "--pull=never", "--name", name,
		"-p", port+":80", "alpine", "sleep", "120").CombinedOutput()
	if err != nil {
		t.Skipf("cannot start a container: %v: %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })

	env := Env{System: osproc.New(), Containers: NewContainerSource(docker.New(os.LookupEnv, os.UserHomeDir))}
	scan := runEnv(t, env, t.TempDir(), nil, "ports", "--port", port)
	if !strings.Contains(scan.stdout, "container "+name) {
		t.Fatalf("container not found: %+v", scan)
	}
	// "sleep" ignores SIGTERM as a container's first process, so Docker has
	// to end it when the timeout passes.
	got := runEnv(t, env, t.TempDir(), nil, "ports", "stop", port, "--container", name, "--timeout", "1s", "--yes")
	if got.code != exitOK || !strings.Contains(got.stdout, "Port "+port+" is free") {
		t.Errorf("got %+v", got)
	}
}
