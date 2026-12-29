package osproc

import "testing"

func TestDisplayName(t *testing.T) {
	tests := []struct {
		comm, exe string
		args      []string
		want      string
	}{
		{"mysqld", "", nil, "mysqld"},
		{"nginx", "/usr/sbin/nginx", []string{"nginx: master process"}, "nginx"},
		{"MainThread", "/usr/bin/node", []string{"node", "server.js"}, "node"},
		{"gunicorn", "/usr/bin/python3.12", []string{"/usr/bin/python3", "/usr/bin/gunicorn"}, "gunicorn"},
		{"a-very-long-nam", "/opt/a-very-long-name-server", nil, "a-very-long-name-server"},
		{"MainThread", "/usr/bin/node (deleted)", nil, "node"},
	}
	for _, tt := range tests {
		if got := displayName(tt.comm, tt.exe, tt.args); got != tt.want {
			t.Errorf("displayName(%q, %q, %q) = %q, want %q", tt.comm, tt.exe, tt.args, got, tt.want)
		}
	}
}
