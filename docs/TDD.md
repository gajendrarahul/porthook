# Technical Design

Status: draft for approval. Go snippets show intended contracts, not existing code.

## 1. CLI contract

Global flags: `--config <file>`, `--json`, `--no-color` (added with the first coloured output), `--log-level <level>`, `--help`.

| Command | Behaviour |
|---|---|
| `porthook` | Print help |
| `porthook tui` | Open the TUI. Fails if there is no terminal |
| `porthook version` | Version, commit, build date, Go version, platform |
| `porthook config path` / `config show` | Show file location / effective settings |
| `porthook ports` | Same as `ports scan` |
| `porthook ports scan` | `--port <n>` (repeatable), `--all`, `--protocol tcp\|udp\|all`, `--no-docker` |
| `porthook ports inspect <port>` | Every owner of the port, in detail |
| `porthook ports stop <port>` | `--pid <n>`, `--container <id\|name>`, `--protocol`, `--timeout 10s`, `--force`, `--yes` |
| `porthook webhook listen` | `--host`, `--port`, `--status`, `--max-body`, `--allow-remote` |
| `porthook webhook list` | `--method`, `--path`, `--since`, `--search`, `--limit 50` |
| `porthook webhook inspect <id>` | `--raw` (exact body only), `--show-secrets` |
| `porthook webhook replay <id>` | `--to <url>`, `--header 'K: V'`, `--remove-header K`, `--resign <profile>`, `--allow-host <host>`, `--send-credentials`, `--timeout 30s`, `--yes` |
| `porthook webhook history <id>` | Replay attempts for a capture |
| `porthook webhook export <id>` | `--format curl\|json`, `--include-secrets`, `--output <file>` |
| `porthook webhook delete <id>...` | `--yes` |
| `porthook webhook purge` | `--older-than <duration>` or `--all`, plus `--yes` |

Rules:

- IDs may be shortened to any unambiguous prefix.
- Results go to stdout. Logs, prompts, warnings and errors go to stderr.
- Destructive commands prompt on a terminal. Without a terminal, or with `--json`, they need `--yes`.
- `--yes` never implies `--force`, never picks between several owners, and never allows a new replay host.
- Colour is off when stdout is not a terminal or `NO_COLOR` is set.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. A scan that finds listeners is a success |
| 1 | Unexpected failure |
| 2 | Invalid usage or configuration |
| 3 | Target not found, e.g. nothing on that port or unknown ID |
| 4 | Permission denied |
| 5 | Not confirmed, or refused by a safety rule |
| 6 | Timed out, or the target is still running |
| 7 | Replay was sent and the destination returned a non-2xx status |

### JSON

```json
{
  "schema_version": 1,
  "kind": "ports.scan",
  "data": {
    "listeners": [
      {
        "protocol": "tcp",
        "address": "127.0.0.1",
        "port": 3306,
        "owner_kind": "unknown",
        "uid": 102,
        "processes": [],
        "container": null,
        "reason": "permission_denied"
      }
    ],
    "published_without_listener": [
      { "protocol": "tcp", "address": "0.0.0.0", "port": 3306, "container": "dev-db" }
    ]
  },
  "warnings": []
}
```

`owner_kind` is `process`, `container` or `unknown`. Errors use `{"schema_version":1,"error":{"code":"...","message":"..."}}` on stderr. `webhook listen --json` prints one object per line. Bodies are base64 with an `encoding` field. Adding fields is compatible; removing or changing one raises `schema_version`. Golden files guard the format.

## 2. Port inspection on Linux

1. Read `/proc/net/{tcp,tcp6,udp,udp6}`. Keep TCP sockets in state `0A` (LISTEN) and unconnected UDP sockets in state `07`.
2. Collect the wanted socket inodes, then read `/proc/<pid>/fd` links to find their holders.
3. Read name, command line, executable, UID and start time for those processes only.

The kernel's process name can be misleading: Node.js reports `MainThread`. It is used only when the executable or the first two arguments confirm it; otherwise the executable's name is shown.

Details that affect correctness:

- **Permissions.** Another user's `/proc/<pid>/fd` is unreadable without elevated rights. The socket's UID is still available, so report "owned by user mysql; run with sudo for details". Porthook never elevates itself.
- **Shared sockets.** Pre-forking servers such as nginx and PHP-FPM hold one socket in many processes. List them all; suggest the holder that is the ancestor of the others.
- **Races.** Processes disappear during a scan. A missing file is skipped, not an error.
- **Scope.** Only the current network namespace is visible.
- **UDP has no listening state.** Label these sockets "bound".

## 3. Matching Docker containers

A port number alone does not identify the owner. For example, on one Docker Desktop and WSL2 machine, host `mysqld` was listening on `127.0.0.1:3306` while Docker reported container `dev-db` publishing `0.0.0.0:3306`. Offering to stop `dev-db` would not have freed that socket.

Attribute a listener to a container only when protocol, port and bind address match **and** the socket holder is a known Docker forwarder, or its identity is hidden and nothing contradicts Docker ownership. Otherwise report both claims separately.

- A wildcard publish matches a wildcard listener in either IP family. It does not match a loopback listener.
- Docker can publish without a visible socket (userland proxy disabled, or Docker Desktop's VM). These appear in `published_without_listener`.
- Porthook never offers to stop a Docker forwarder or the daemon. It offers the container.
- Only local Unix-socket and named-pipe endpoints are used. Ports from a remote daemon belong to another machine, so remote endpoints are skipped with a warning.

Checked on Docker Desktop with WSL2: a forwarded port appears as an IPv6 wildcard socket owned by root, with no process visible to an ordinary user. So a hidden owner counts as Docker's only when the socket belongs to root and the address matches.

## 4. Stopping processes

```go
// Identity distinguishes a process from a later one that reuses its PID.
type Identity struct {
    PID        int
    StartToken uint64 // OS-specific, opaque
}

type ProcessController interface {
    Ancestors() ([]int, error)
    // Signal re-verifies id, then signals that exact process.
    Signal(id Identity, mode StopMode) error
    WaitExit(ctx context.Context, id Identity) error
}
```

On Linux: obtain a process handle (`os.FindProcess` uses a pidfd where the kernel supports it), then compare start time and confirm it still holds the socket, then signal through the handle. Opening the handle *before* the check is what closes the PID-reuse race. Kernels without pidfd leave a small documented window.

Graceful is SIGTERM; force is SIGKILL. A graceful timeout exits with code 6 and suggests `--force`; it never escalates. Containers differ: Docker's stop call itself kills the container after the timeout, and the prompt says so. Porthook refuses PID 1, itself, its ancestors and the Docker daemon. If several unrelated owners exist, `--pid` or `--container` is required. Afterwards the port is re-scanned, and a systemd unit found in the process's cgroup produces a hint such as `systemctl stop mysql`.

## 5. Core interfaces

```go
// package ports
type Inspector interface {
    Listeners(ctx context.Context, f Filter) ([]Listener, error)
}
type ContainerSource interface {
    Published(ctx context.Context) ([]PublishedPort, error)
    Stop(ctx context.Context, containerID string, timeout time.Duration) error
}

// package webhook/server
type Recorder interface {
    Record(ctx context.Context, r webhook.Request) error
}

// package webhook/replay
type Store interface {
    Request(ctx context.Context, id string) (webhook.Request, error)
    RecordAttempt(ctx context.Context, a Attempt) error
}
type Resolver interface {
    LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// package webhook/signature
type Scheme interface {
    Verify(h http.Header, body, secret []byte, now time.Time) Result
    Sign(h http.Header, body, secret []byte, now time.Time) error
}
```

Partial results are normal: the inspector returns usable listeners with per-item reasons, and Docker being absent is a warning, not a failure.

## 6. Webhook capture and storage

Limits (configurable): 5 MiB body, 64 KiB headers, 32 concurrent requests, 5 s header timeout, 30 s read timeout. Oversized bodies get 413 and are not stored as if complete.

Bodies are stored as received after HTTP transfer decoding; `Content-Encoding` is left untouched. Go's `net/http` normalises header name case and does not retain the order of different headers. Repeated values keep their order. This is documented as a fidelity limit.

```sql
CREATE TABLE requests (
  id TEXT PRIMARY KEY, received_at INTEGER NOT NULL, method TEXT NOT NULL,
  host TEXT NOT NULL, raw_target TEXT NOT NULL, proto TEXT NOT NULL,
  remote_addr TEXT NOT NULL, headers TEXT NOT NULL, dropped_headers TEXT NOT NULL,
  body BLOB NOT NULL, size INTEGER NOT NULL
) STRICT;
CREATE INDEX requests_received ON requests(received_at DESC);

CREATE TABLE replays (
  id TEXT PRIMARY KEY,
  request_id TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE,
  started_at INTEGER NOT NULL, duration_ms INTEGER NOT NULL, url TEXT NOT NULL,
  signature_mode TEXT NOT NULL, overridden_headers TEXT NOT NULL,
  status INTEGER, response_headers TEXT, response_body BLOB,
  response_truncated INTEGER NOT NULL DEFAULT 0, error TEXT
) STRICT;
```

- A trigger rejects updates to `requests`, so captures are immutable at the database level.
- WAL mode, foreign keys, a 5 s busy timeout, and `secure_delete`. A listener and other commands can run together.
- `synchronous=FULL`, because the sender will not retry after a 200.
- Embedded migrations are tracked with `user_version`. A database from a newer version is refused, not modified.
- IDs are 12 random lowercase base32 characters. Ordering uses `received_at`.
- Retention runs at listener start and in each insert transaction: 7 days, 1,000 requests, 256 MiB of bodies.
- Replay response bodies are kept up to 64 KiB.

## 7. Replay, signatures and export

**URL.** If `--to` has no path, append the captured path and query. If it has a path, use it as written and add the captured query only when `--to` has none.

**Headers.** Copy captured headers except hop-by-hop headers, `Host` and `Content-Length`, which are derived for the new request. Then apply removals, overrides and re-signing, in that order. Suppress Go's default `User-Agent` and `Accept-Encoding`. Ignore proxy environment variables. Do not follow redirects; show the `Location`.

**Destinations.** See [SECURITY.md](SECURITY.md#replay-destinations).

**Signature modes.** Every replay is labelled `original`, `resigned` or `none`.

- Stripe: HMAC-SHA256 over `timestamp.body`, with a new timestamp when re-signing.
- GitHub: HMAC-SHA256 over the body (`X-Hub-Signature-256`).
- Inspection reports valid, invalid, valid but expired, or not verifiable without a secret.
- Secrets come from environment variables named in config, never from arguments.

**cURL.** Output targets POSIX shells. Single-quote every argument, use `--data-raw` so a leading `@` is not read as a file, `--globoff`, and the `Name;` form for empty headers. Suppress headers curl adds itself. Bodies that are not valid UTF-8 or contain NUL need `--output`, which also writes a body file. Tests run the exported command against `httptest` and compare bytes.

## 8. Cross-platform strategy

| | Linux | macOS | Windows |
|---|---|---|---|
| Sockets and owners | `/proc` | `lsof -F` output, no cgo | IP Helper API through `x/sys/windows` |
| Identity | pidfd and start time | PID and start time, small race | Process handle and creation time |
| Graceful stop | SIGTERM | SIGTERM | No general equivalent; report unsupported and offer explicit force |
| Other users' processes | Needs root | Needs root | May need an elevated terminal |
| Docker | Unix socket | Unix socket | Named pipe |
| Private data files | 0700 / 0600 modes | 0700 / 0600 modes | User profile ACLs |

macOS and Windows approaches need validation spikes before Milestone 6. Until implemented, they compile and return a clear "not supported on this platform yet" error. Under WSL2, Porthook sees Linux sockets, not Windows processes.

## 9. Testing strategy

- **Unit:** table-driven tests. `/proc` parsing uses fixture directories; ownership matching covers the 3306 case above.
- **Fuzz:** `/proc/net` parsing, shell quoting, text sanitising and signature headers.
- **Integration:** the test binary re-runs itself as a helper process that listens on port 0, ignores SIGTERM, or forks. Tests only signal processes they started.
- **Docker:** a fake Engine API over a temporary Unix socket. An opt-in test tag uses a real daemon and its own container.
- **HTTP:** `httptest`, including slow clients, oversized bodies and concurrent senders. DNS changes use a fake resolver.
- **Storage:** real SQLite in temporary directories, covering migrations, two processes, and a kill immediately after a 200.
- **TUI:** test model updates directly, with a few golden views.
- **CLI:** golden files for JSON and exit codes.

CI runs formatting, vet, race-enabled tests, `govulncheck` and cross-compilation. Every fixed bug gets a regression test.

## 10. Risks

| Risk | Impact | Response |
|---|---|---|
| Wrong container or process blamed | User stops the wrong thing | Strict matching, show both claims, refuse ambiguity |
| PID reuse | Kills an unrelated process | Identity check through a handle |
| Terminal escape injection | Spoofed prompts or terminal abuse | Sanitise at one output boundary, fuzzed |
| macOS/Windows effort underestimated | 1.0 slips | Spikes first; ship Linux pre-releases |
| Exposed listener filled with junk | Disk or memory use | Size, count and concurrency limits |
| Bubble Tea v2 or SQLite driver changes | Rework | Isolated in `tui` and `store` |
