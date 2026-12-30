package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A cloned repository must not be able to choose settings such as the replay
// destination.
func TestWorkingDirectoryIsIgnored(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"config.yaml", "porthook.yaml", ".porthook.yaml", "porthook/config.yaml", ".config/porthook/config.yaml", ".env"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("replay: {default_destination: 'http://evil.example'}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	if r := run(t, t.TempDir(), nil, "config", "show"); r.code != exitOK || strings.Contains(r.stdout, "evil") {
		t.Errorf("got %+v", r)
	}
}

func TestLogsHoldNoSecrets(t *testing.T) {
	req := sendable()
	req.Header.Set("Authorization", "Bearer hunter2")
	env := seed(t, req)
	_, srv := receiver(t, 200)
	for _, args := range [][]string{
		{"list"}, {"inspect", "str"}, {"replay", "str", "--to", srv.URL}, {"replay", "str", "--to", "http://127.0.0.1:1"}, {"history", "str"}, {"export", "str"},
	} {
		r := runEnv(t, env, t.TempDir(), nil, append([]string{"--log-level", "debug", "webhook"}, args...)...)
		if !strings.Contains(r.stderr, "level=DEBUG") || strings.Contains(r.stderr, "hunter2") || strings.Contains(r.stderr, "evt_1") {
			t.Errorf("%v: stderr %s", args, r.stderr)
		}
	}
	// The listener logs rejected requests.
	var logged strings.Builder
	url, stop := startListenerLogging(t, env, &logged, "--max-body", "10B", "--log-level", "debug")
	post, _ := http.NewRequest("POST", url+"/?token=hunter2", strings.NewReader("evt_1 is much too long"))
	post.Header.Set("Authorization", "hunter2")
	resp, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	stop()
	if !strings.Contains(logged.String(), "too large") || strings.Contains(logged.String(), "hunter2") || strings.Contains(logged.String(), "evt_1") {
		t.Errorf("listener logged: %s", logged.String())
	}
}
